/*
Copyright 2026 The Railgrid Authors.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

package directory

import (
	"container/list"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"golang.org/x/sync/singleflight"
	"k8s.io/client-go/rest"

	"github.com/railgrid/railgrid/pkg/addons/sdk/virtualworkspace"
)

const (
	// DefaultCacheTTL bounds how long a workspace directory snapshot is reused
	// before revalidating with If-None-Match.
	DefaultCacheTTL = 15 * time.Second
	// DefaultCacheMaxEntries caps the number of workspace directories retained
	// in memory by one Cache instance.
	DefaultCacheMaxEntries = 1024
)

// CacheOption configures a Cache created with NewCache.
type CacheOption func(*Cache)

// WithCacheTTL sets the per-cluster directory snapshot TTL. A zero or negative
// TTL disables caching while continuing to reuse the shared HTTP client.
func WithCacheTTL(ttl time.Duration) CacheOption {
	return func(c *Cache) {
		c.ttl = ttl
	}
}

// WithCacheMaxEntries sets the maximum number of workspace entries held in the
// LRU cache. Non-positive values fall back to DefaultCacheMaxEntries.
func WithCacheMaxEntries(n int) CacheOption {
	return func(c *Cache) {
		if n > 0 {
			c.maxEntries = n
		}
	}
}

// WithClock overrides the clock used for TTL checks (intended for tests).
func WithClock(now func() time.Time) CacheOption {
	return func(c *Cache) {
		if now != nil {
			c.now = now
		}
	}
}

type cacheEntry struct {
	cluster   string
	dir       *WorkspaceDirectory
	etag      string
	fetchedAt time.Time
	expiresAt time.Time
}

// Cache is a thread-safe, server-scoped LRU cache for workspace directory
// lookups. It reuses one *http.Client across all workspaces, coalesces
// concurrent refreshes per cluster via singleflight, and revalidates expired
// snapshots with weak ETag / If-None-Match conditional GETs.
type Cache struct {
	httpClient *http.Client
	baseURL    string
	ttl        time.Duration
	maxEntries int
	now        func() time.Time

	mu      sync.Mutex
	entries map[string]*list.Element
	lru     *list.List
	sf      singleflight.Group
}

// NewCache creates a server-scoped directory Cache backed by a single shared
// HTTP client built from baseConfig. baseConfig must address kcp's front-door
// URL (never an /services/apiexport/ shard endpoint).
func NewCache(baseConfig *rest.Config, opts ...CacheOption) (*Cache, error) {
	if baseConfig == nil {
		return nil, errors.New("directory: rest config is required")
	}
	if strings.Contains(baseConfig.Host, "/services/apiexport/") {
		return nil, errors.New("directory: cache requires front-door kcp host, not an apiexport shard URL")
	}
	baseURL, _, err := parseHost(baseConfig.Host)
	if err != nil {
		return nil, fmt.Errorf("directory: %w", err)
	}
	httpClient, err := rest.HTTPClientFor(rest.CopyConfig(baseConfig))
	if err != nil {
		return nil, fmt.Errorf("directory: building HTTP client: %w", err)
	}
	c := &Cache{
		httpClient: httpClient,
		baseURL:    baseURL,
		ttl:        DefaultCacheTTL,
		maxEntries: DefaultCacheMaxEntries,
		now:        time.Now,
		entries:    map[string]*list.Element{},
		lru:        list.New(),
	}
	for _, opt := range opts {
		if opt != nil {
			opt(c)
		}
	}
	return c, nil
}

// ForCluster returns a lightweight, cache-backed Client scoped to cluster,
// reusing the Cache's shared HTTP client without allocating a new transport.
func (c *Cache) ForCluster(cluster string) (*Client, error) {
	if c == nil {
		return nil, errors.New("directory: cache is nil")
	}
	cluster = strings.TrimSpace(cluster)
	if !virtualworkspace.IsClusterID(cluster) {
		return nil, fmt.Errorf("directory: %q is not a kcp logical-cluster ID", cluster)
	}
	endpoint := c.baseURL + TenancyPathPrefix + "/apis/" + APIGroup + "/" + APIVersion + "/workspaces/" + cluster + "/" + DirectorySubresource
	return &Client{
		httpClient: c.httpClient,
		endpoint:   endpoint,
		cache:      c,
		cluster:    cluster,
	}, nil
}

func (c *Cache) get(ctx context.Context, cluster, endpoint string) (*WorkspaceDirectory, error) {
	if c.ttl <= 0 {
		dir, _, statusCode, err := fetchConditional(ctx, c.httpClient, endpoint, "")
		if err != nil {
			return nil, err
		}
		if statusCode == http.StatusNotModified {
			return nil, errors.New("directory: unexpected 304 without cached entry")
		}
		return dir, nil
	}

	now := c.now()
	if dir, ok := c.lookupFresh(cluster, now); ok {
		return dir, nil
	}

	// Coalesce concurrent refreshes per cluster. Use a detached bounded context
	// for the shared upstream fetch so one caller cancelling does not abort
	// peers waiting on the same refresh, while every waiter still honors its
	// own ctx.Done().
	ch := c.sf.DoChan(cluster, func() (any, error) {
		reqNow := c.now()
		if fresh, ok := c.lookupFresh(cluster, reqNow); ok {
			return fresh, nil
		}
		prior := c.peek(cluster)
		priorETag := ""
		if prior != nil {
			priorETag = prior.etag
		}

		fetchCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), DefaultTimeout)
		defer cancel()

		dir, etag, statusCode, err := fetchConditional(fetchCtx, c.httpClient, endpoint, priorETag)
		if err != nil {
			if statusCode == http.StatusUnauthorized || statusCode == http.StatusForbidden || statusCode == http.StatusNotFound {
				c.evict(cluster)
			}
			return nil, err
		}
		if statusCode == http.StatusNotModified {
			if prior == nil {
				// Defensive retry without If-None-Match if the entry was evicted mid-flight.
				dir, etag, statusCode, err = fetchConditional(fetchCtx, c.httpClient, endpoint, "")
				if err != nil {
					return nil, err
				}
				if statusCode != http.StatusOK {
					return nil, fmt.Errorf("directory: HTTP %d", statusCode)
				}
				c.store(cluster, dir, etag, reqNow)
				return dir, nil
			}
			nextETag := etag
			if nextETag == "" {
				nextETag = prior.etag
			}
			refreshed := cloneWorkspaceDirectory(prior.dir)
			c.store(cluster, refreshed, nextETag, reqNow)
			return refreshed, nil
		}
		c.store(cluster, dir, etag, reqNow)
		return dir, nil
	})

	select {
	case <-ctx.Done():
		return nil, fmt.Errorf("directory: %w", ctx.Err())
	case res := <-ch:
		if res.Err != nil {
			return nil, res.Err
		}
		return cloneWorkspaceDirectory(res.Val.(*WorkspaceDirectory)), nil
	}
}

func (c *Cache) lookupFresh(cluster string, now time.Time) (*WorkspaceDirectory, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	elem, ok := c.entries[cluster]
	if !ok {
		return nil, false
	}
	entry := elem.Value.(*cacheEntry)
	if !now.Before(entry.expiresAt) {
		return nil, false
	}
	c.lru.MoveToFront(elem)
	return cloneWorkspaceDirectory(entry.dir), true
}

func (c *Cache) peek(cluster string) *cacheEntry {
	c.mu.Lock()
	defer c.mu.Unlock()
	elem, ok := c.entries[cluster]
	if !ok {
		return nil
	}
	entry := elem.Value.(*cacheEntry)
	return &cacheEntry{
		cluster:   entry.cluster,
		dir:       cloneWorkspaceDirectory(entry.dir),
		etag:      entry.etag,
		fetchedAt: entry.fetchedAt,
		expiresAt: entry.expiresAt,
	}
}

func (c *Cache) store(cluster string, dir *WorkspaceDirectory, etag string, now time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	entry := &cacheEntry{
		cluster:   cluster,
		dir:       cloneWorkspaceDirectory(dir),
		etag:      etag,
		fetchedAt: now,
		expiresAt: now.Add(c.ttl),
	}
	if elem, ok := c.entries[cluster]; ok {
		elem.Value = entry
		c.lru.MoveToFront(elem)
		return
	}
	elem := c.lru.PushFront(entry)
	c.entries[cluster] = elem
	for c.lru.Len() > c.maxEntries {
		oldest := c.lru.Back()
		if oldest == nil {
			break
		}
		c.lru.Remove(oldest)
		delete(c.entries, oldest.Value.(*cacheEntry).cluster)
	}
}

func (c *Cache) evict(cluster string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if elem, ok := c.entries[cluster]; ok {
		c.lru.Remove(elem)
		delete(c.entries, cluster)
	}
}

func cloneWorkspaceDirectory(in *WorkspaceDirectory) *WorkspaceDirectory {
	if in == nil {
		return nil
	}
	out := *in
	if in.Members != nil {
		out.Members = slices.Clone(in.Members)
	} else {
		out.Members = []Member{}
	}
	return &out
}

func fetchConditional(ctx context.Context, httpClient *http.Client, target, ifNoneMatch string) (*WorkspaceDirectory, string, int, error) {
	reqCtx := ctx
	if _, hasDeadline := ctx.Deadline(); !hasDeadline {
		var cancel context.CancelFunc
		reqCtx, cancel = context.WithTimeout(ctx, DefaultTimeout)
		defer cancel()
	}
	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, target, nil)
	if err != nil {
		return nil, "", 0, fmt.Errorf("directory: creating request: %w", err)
	}
	req.Header.Set("Accept", "application/json")
	if ifNoneMatch != "" {
		req.Header.Set("If-None-Match", ifNoneMatch)
	}

	resp, err := httpClient.Do(req)
	if err != nil {
		return nil, "", 0, fmt.Errorf("directory: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode == http.StatusNotModified {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
		return nil, resp.Header.Get("ETag"), http.StatusNotModified, nil
	}

	payload, err := io.ReadAll(io.LimitReader(resp.Body, MaxResponseBytes+1))
	if err != nil {
		return nil, "", resp.StatusCode, fmt.Errorf("directory: reading response: %w", err)
	}
	if len(payload) > MaxResponseBytes {
		return nil, "", resp.StatusCode, fmt.Errorf("directory: response exceeds %d bytes", MaxResponseBytes)
	}
	if resp.StatusCode != http.StatusOK {
		return nil, "", resp.StatusCode, mapStatusError(resp.StatusCode, payload)
	}
	var out WorkspaceDirectory
	if err := json.Unmarshal(payload, &out); err != nil {
		return nil, "", resp.StatusCode, fmt.Errorf("directory: decoding response: %w", err)
	}
	if out.Members == nil {
		out.Members = []Member{}
	}
	return &out, resp.Header.Get("ETag"), http.StatusOK, nil
}
