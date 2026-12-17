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

package mcp

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"path"
	"sort"
	"strings"
	"sync"
	"time"

	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/rest"

	"github.com/railgrid/railgrid/pkg/addons/ai/skills"
)

// The workspace's skills, as the caller: one catalog (skills.Resolve) of the
// platform's SharedSkills, the workspace's own Skills and the skills the
// bound add-ons bundle, as the workspace's SkillSettings has them on. A
// client finds what it needs with two tools, skills_search and skills_read,
// whatever it is doing; no skill is listed to it up front. The console reads
// the same catalog as JSON beside the endpoint.
//
// The add-ons' skill files are fetched as the caller from each add-on's
// railgrid+skill:// resources and remembered for a short while; the
// workspace's objects, its SkillSettings among them, are read from kcp on
// every call, so turning a skill off takes effect at once.

const (
	// SkillsEndpoint is the last segment of a workspace's skill catalog,
	// /services/mcp/clusters/<cluster>/skills.
	SkillsEndpoint = "skills"

	maxAddonSkillMDBytes        = skills.DefaultMaxSkillBytes
	maxAddonSkillFileBytes      = skills.DefaultMaxResourceBytes
	maxAddonSkillAggregateBytes = 4 << 20
	maxAddonSkillReaders        = 6
)

// skillFile is one file of a skill an add-on bundles: its path below the
// add-on ("<package>/SKILL.md", "<package>/<path>") and the resource the
// add-on serves it as.
type skillFile struct {
	rel string
	uri string
}

// workspaceReader reads the caller's cluster as the caller: the skill kinds,
// for skills.Resolve.
func (c *caller) workspaceReader() (dynamic.Interface, error) {
	return dynamic.NewForConfigAndClient(
		&rest.Config{Host: c.h.kcp.String() + "/clusters/" + c.cluster},
		&http.Client{
			Transport:     bearerTransport{token: c.token, base: c.h.transport},
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		},
	)
}

// addonSkillSources is the skills the workspace's add-ons bundle, as the
// caller reads them, one source per add-on. A complete read is remembered
// per caller and workspace for twice the discovery TTL: an add-on's skills
// change when it is upgraded. A read an add-on failed part of is not
// remembered, so the next call asks it again.
func (h *Handler) addonSkillSources(ctx context.Context, c *caller, fed *federation) []skills.Source {
	sum := sha256.Sum256([]byte(c.token + "\x00" + c.cluster))
	key := hex.EncodeToString(sum[:])
	if h.ttl > 0 {
		if cached, ok := h.skills.get(key); ok {
			return cached
		}
	}
	sources := make([]skills.Source, len(fed.addons))
	sizes := make([]int, len(fed.addons))
	failed := make([]bool, len(fed.addons))
	sem := make(chan struct{}, maxAddonSkillReaders)
	var wg sync.WaitGroup
	for i, a := range fed.addons {
		if a.Endpoint == "" || len(a.skillFiles) == 0 {
			continue
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			select {
			case sem <- struct{}{}:
			case <-ctx.Done():
				failed[i] = true
				return
			}
			defer func() { <-sem }()
			ctx, cancel := context.WithTimeout(ctx, discoveryTimeout)
			defer cancel()
			files, warnings := c.readSkillFiles(ctx, a)
			for _, file := range files {
				sizes[i] += len(file)
			}
			for _, warning := range warnings {
				if warning.Code == "addon_skill_unavailable" || warning.Code == "addon_skill_read_failed" {
					failed[i] = true
				}
			}
			if len(files) > 0 || len(warnings) > 0 {
				sources[i] = skills.NewAddonSource(a.Name, files, warnings)
			}
		}()
	}
	wg.Wait()
	out := make([]skills.Source, 0, len(sources))
	size, complete := 0, true
	for i, source := range sources {
		size += sizes[i]
		complete = complete && !failed[i]
		if source != nil {
			out = append(out, source)
		}
	}
	if h.ttl > 0 && ctx.Err() == nil && complete {
		h.skills.add(key, out, size, h.ttl*2)
	}
	return out
}

// maxSkillCacheBytes bounds the skill files the hub remembers for all
// callers together. Entries are per caller's token, and a workspace may
// bind an add-on of its own serving files up to the per-add-on bound, so
// the count of entries alone bounds nothing.
const maxSkillCacheBytes = 64 << 20

// skillCache remembers callers' add-on skill sources, bounded by the bytes
// of the files held: an entry past its time is dropped when the cache is
// next written, and the oldest entries make room for a new one.
type skillCache struct {
	mu      sync.Mutex
	max     int
	size    int
	entries map[string]skillCacheEntry
	now     func() time.Time
}

type skillCacheEntry struct {
	sources []skills.Source
	size    int
	added   time.Time
	expires time.Time
}

func newSkillCache(maxBytes int) *skillCache {
	return &skillCache{max: maxBytes, entries: map[string]skillCacheEntry{}, now: time.Now}
}

func (c *skillCache) get(key string) ([]skills.Source, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	entry, ok := c.entries[key]
	if !ok {
		return nil, false
	}
	if !c.now().Before(entry.expires) {
		c.drop(key)
		return nil, false
	}
	return entry.sources, true
}

func (c *skillCache) drop(key string) {
	c.size -= c.entries[key].size
	delete(c.entries, key)
}

// add remembers sources for ttl. One larger than the whole cache is not
// remembered.
func (c *skillCache) add(key string, sources []skills.Source, size int, ttl time.Duration) {
	// An entry with no files still takes room: the key and the sources.
	size += 1 << 10
	c.mu.Lock()
	defer c.mu.Unlock()
	now := c.now()
	if _, ok := c.entries[key]; ok {
		c.drop(key)
	}
	for k, entry := range c.entries {
		if !now.Before(entry.expires) {
			c.drop(k)
		}
	}
	if size > c.max {
		return
	}
	for c.size+size > c.max {
		oldest, found := "", false
		for k, entry := range c.entries {
			if !found || entry.added.Before(c.entries[oldest].added) {
				oldest, found = k, true
			}
		}
		if !found {
			break
		}
		c.drop(oldest)
	}
	c.entries[key] = skillCacheEntry{sources: sources, size: size, added: now, expires: now.Add(ttl)}
	c.size += size
}

// readSkillFiles reads the skill files discovery found on one add-on, in one
// session, within the bounds a catalog takes.
func (c *caller) readSkillFiles(ctx context.Context, a *addon) (map[string][]byte, []skills.Warning) {
	warn := func(code, format string, args ...any) skills.Warning {
		return skills.Warning{Scope: skills.ScopeAddon, PackagePath: a.Name, Code: code, Message: fmt.Sprintf(format, args...)}
	}
	ctx, _ = withBodyLimitTracker(ctx)
	session, err := c.session(ctx, a.Endpoint)
	if err != nil {
		return nil, []skills.Warning{warn("addon_skill_unavailable", "bundled skills from %s could not be loaded", a.Name)}
	}
	defer session.Close() //nolint:errcheck
	files := make(map[string][]byte, len(a.skillFiles))
	var warnings []skills.Warning
	total := 0
	for _, file := range a.skillFiles {
		got, err := session.ReadResource(ctx, &mcpsdk.ReadResourceParams{URI: file.uri})
		if err != nil || got == nil || len(got.Contents) == 0 {
			warnings = append(warnings, warn("addon_skill_read_failed", "bundled skill file %q from %s could not be read", file.rel, a.Name))
			continue
		}
		limit := maxAddonSkillFileBytes
		if path.Base(file.rel) == "SKILL.md" {
			limit = maxAddonSkillMDBytes
		}
		var text strings.Builder
		oversized := false
		for _, content := range got.Contents {
			if content == nil || content.Text == "" {
				continue
			}
			if text.Len()+len(content.Text) > limit {
				oversized = true
				break
			}
			text.WriteString(content.Text)
		}
		if oversized {
			warnings = append(warnings, warn("resource_too_large", "bundled skill file %q from %s exceeds its size limit", file.rel, a.Name))
			continue
		}
		if text.Len() == 0 {
			continue
		}
		if total+text.Len() > maxAddonSkillAggregateBytes {
			warnings = append(warnings, warn("addon_skill_aggregate_limit", "bundled skills from %s reached the aggregate size limit", a.Name))
			break
		}
		total += text.Len()
		files[file.rel] = []byte(text.String())
	}
	return files, warnings
}

// catalog is the workspace's skill catalog as the caller, disabled entries
// included. The workspace's objects are read now.
func (h *Handler) catalog(ctx context.Context, c *caller, fed *federation) (skills.Snapshot, error) {
	reader, err := c.workspaceReader()
	if err != nil {
		return skills.Snapshot{}, err
	}
	return skills.Resolve(ctx, skills.ResolveOptions{
		Reader:       skills.DynamicReader(reader),
		AddonSources: h.addonSkillSources(ctx, c, fed),
	})
}

// addSkillTools gives the endpoint's server the two skill tools.
func (fed *federation) addSkillTools(srv *mcpsdk.Server, c *caller) {
	readOnly := &mcpsdk.ToolAnnotations{ReadOnlyHint: true}
	mcpsdk.AddTool(srv, &mcpsdk.Tool{
		Name: skills.SearchToolName, Title: "Search skills", Description: skills.SearchToolDescription, Annotations: readOnly,
	}, func(ctx context.Context, _ *mcpsdk.CallToolRequest, in skills.SearchInput) (*mcpsdk.CallToolResult, skills.SearchOutput, error) {
		snapshot, err := c.h.catalog(ctx, c, fed)
		if err != nil {
			return nil, skills.SearchOutput{}, fmt.Errorf("reading the workspace's skills: %w", err)
		}
		out, err := snapshot.SearchTool(in)
		return nil, out, err
	})
	mcpsdk.AddTool(srv, &mcpsdk.Tool{
		Name: skills.ReadToolName, Title: "Read a skill", Description: skills.ReadToolDescription, Annotations: readOnly,
	}, func(ctx context.Context, _ *mcpsdk.CallToolRequest, in skills.ReadInput) (*mcpsdk.CallToolResult, skills.ReadOutput, error) {
		snapshot, err := c.h.catalog(ctx, c, fed)
		if err != nil {
			return nil, skills.ReadOutput{}, fmt.Errorf("reading the workspace's skills: %w", err)
		}
		out, err := snapshot.ReadTool(ctx, in)
		return nil, out, err
	})
}

// skillView is one skill as the console's skills view reads it.
type skillView struct {
	ID          string   `json:"id"`
	Name        string   `json:"name"`
	Description string   `json:"description"`
	Source      string   `json:"source"`
	Addon       string   `json:"addon,omitempty"`
	Tags        []string `json:"tags"`
	// Attribution is who the skill is by and on what terms, when its
	// frontmatter says: the credit the view shows.
	Attribution    *skills.Attribution `json:"attribution,omitempty"`
	Enabled        bool                `json:"enabled"`
	DefaultEnabled bool                `json:"defaultEnabled"`
	Editable       bool                `json:"editable"`
	Files          []string            `json:"files"`
	// Overrides are the ids of the SkillSettings overrides that name the
	// skill, as written there: what to remove to return it to its default.
	Overrides []string `json:"overrides,omitempty"`
}

type skillResourceView struct {
	Path string `json:"path"`
	Size int64  `json:"size"`
}

type skillDetailView struct {
	skillView
	Content   string              `json:"content"`
	Resources []skillResourceView `json:"resources"`
}

type skillListView struct {
	Skills        []skillView `json:"skills"`
	Warnings      []string    `json:"warnings"`
	CatalogDigest string      `json:"catalogDigest"`
}

func viewOfSkill(entry skills.Entry) skillView {
	view := skillView{
		ID: entry.QualifiedName, Name: entry.Name, Description: entry.Description, Source: entry.Source(),
		Tags: append([]string{}, entry.Tags...), Enabled: entry.Enabled, DefaultEnabled: entry.DefaultEnabled,
		Editable: entry.Scope == skills.ScopeWorkspace && entry.Editable, Files: entry.ResourcePaths(),
		Overrides: append([]string(nil), entry.Overrides...), Attribution: entry.Attribution,
	}
	if entry.Scope == skills.ScopeAddon {
		view.Addon, _, _ = strings.Cut(entry.PackagePath, "/")
	}
	return view
}

// serveSkills answers GET /services/mcp/clusters/<cluster>/skills: the
// catalog, disabled entries included (?q= and ?tags=a,b filter it as
// skills_search does), or with ?id= one skill with its instructions.
func (h *Handler) serveSkills(w http.ResponseWriter, r *http.Request, cluster string) {
	w.Header().Set("Cache-Control", "no-store")
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		w.Header().Set("Allow", "GET, HEAD")
		writeStatus(w, http.StatusMethodNotAllowed, metav1.StatusReasonMethodNotAllowed, "the skill catalog is read with GET")
		return
	}
	token := requestBearer(r)
	if token == "" {
		w.Header().Set("WWW-Authenticate", `Bearer realm="railgrid"`)
		writeStatus(w, http.StatusUnauthorized, metav1.StatusReasonUnauthorized, "a bearer token is required")
		return
	}
	caller := h.caller(cluster, token)
	fed, err := h.federation(r.Context(), caller)
	if err != nil {
		h.logger.V(2).Info("skill catalog refused", "cluster", cluster, "err", err.Error())
		writeStatusError(w, err)
		return
	}
	snapshot, err := h.catalog(r.Context(), caller, fed)
	if err != nil {
		h.logger.V(2).Info("skill catalog unavailable", "cluster", cluster, "err", err.Error())
		writeStatusError(w, err)
		return
	}
	query := r.URL.Query()
	if id := strings.TrimSpace(query.Get("id")); id != "" {
		entry, err := snapshot.Get(id)
		if err != nil {
			writeStatus(w, http.StatusNotFound, metav1.StatusReasonNotFound, fmt.Sprintf("skill %q not found", id))
			return
		}
		detail := skillDetailView{skillView: viewOfSkill(entry), Content: entry.Content, Resources: []skillResourceView{}}
		for _, resource := range entry.Resources {
			detail.Resources = append(detail.Resources, skillResourceView{Path: resource.Path, Size: resource.Size})
		}
		writeJSON(w, http.StatusOK, detail)
		return
	}
	entries := snapshot.Entries
	q, tags := strings.TrimSpace(query.Get("q")), splitTags(query.Get("tags"))
	if q != "" || len(tags) > 0 {
		// Search ranks enabled entries; the view filters the disabled ones
		// the same way, so they are searched as if on and shown as they are.
		enabled := make(map[string]bool, len(entries))
		all := snapshot
		all.Entries = make([]skills.Entry, len(entries))
		for i, entry := range entries {
			enabled[entry.QualifiedName] = entry.Enabled
			entry.Enabled = true
			all.Entries[i] = entry
		}
		entries = all.Search(q, tags, 0)
		for i := range entries {
			entries[i].Enabled = enabled[entries[i].QualifiedName]
		}
	}
	out := skillListView{Skills: make([]skillView, 0, len(entries)), Warnings: []string{}, CatalogDigest: snapshot.CatalogDigest}
	for _, entry := range entries {
		out.Skills = append(out.Skills, viewOfSkill(entry))
	}
	for _, warning := range snapshot.Warnings {
		message := string(warning.Scope) + ": " + warning.Message
		if warning.PackagePath != "" {
			message = string(warning.Scope) + " " + warning.PackagePath + ": " + warning.Message
		}
		out.Warnings = append(out.Warnings, message)
	}
	sort.Strings(out.Warnings)
	writeJSON(w, http.StatusOK, out)
}

func splitTags(raw string) []string {
	var out []string
	for _, tag := range strings.Split(raw, ",") {
		if tag = strings.TrimSpace(tag); tag != "" {
			out = append(out, tag)
		}
	}
	return out
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

// writeStatus answers with a kube Status, which is what the console reads an
// error from.
func writeStatus(w http.ResponseWriter, code int, reason metav1.StatusReason, message string) {
	writeJSON(w, code, metav1.Status{
		TypeMeta: metav1.TypeMeta{Kind: "Status", APIVersion: "v1"},
		Status:   metav1.StatusFailure, Code: int32(code), Reason: reason, Message: message,
	})
}

// writeStatusError answers a catalog request kcp refused, or that could not
// be served: kcp's refusal is the endpoint's.
func writeStatusError(w http.ResponseWriter, err error) {
	code := http.StatusBadGateway
	var se *statusError
	var api apierrors.APIStatus
	switch {
	case errors.As(err, &se):
		code = se.status
	case errors.As(err, &api):
		code = int(api.Status().Code)
	}
	switch code {
	case http.StatusUnauthorized:
		w.Header().Set("WWW-Authenticate", `Bearer realm="railgrid"`)
		writeStatus(w, code, metav1.StatusReasonUnauthorized, "kcp does not accept this bearer token")
	case http.StatusForbidden:
		writeStatus(w, code, metav1.StatusReasonForbidden, "you have no access to this workspace")
	case http.StatusNotFound:
		writeStatus(w, code, metav1.StatusReasonNotFound, "you have no access to this workspace")
	default:
		writeStatus(w, http.StatusBadGateway, metav1.StatusReasonInternalError, "reading the workspace's skills from kcp failed")
	}
}
