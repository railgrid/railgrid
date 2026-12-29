/*
Copyright 2026 The Railgrid Authors.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0
*/

package github

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"path"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	gogithub "github.com/google/go-github/v66/github"
	"golang.org/x/sync/errgroup"
	"k8s.io/klog/v2"

	codev1alpha1 "github.com/railgrid/railgrid/pkg/addons/code/apis/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/code/backend"
)

// Default checkout bounds when the caller passes zero values. They mirror the
// App Studio workspace bounds the checked-out tree ultimately lands in.
const (
	defaultCheckoutMaxFiles                = 500
	defaultCheckoutMaxFileBytes            = 2 << 20  // 2 MiB per text file
	defaultCheckoutMaxBinaryFileBytes      = 25 << 20 // 25 MiB per binary file
	defaultCheckoutMaxTotalBytes           = 16 << 20 // 16 MiB per text-only checkout
	defaultCheckoutMaxTotalBytesWithBinary = 48 << 20 // 48 MiB per checkout with binaries

	// checkoutTarballPathThreshold switches from targeted GetTree+GetBlobRaw
	// fetches to single-request tarball streaming when checking out more than
	// this many explicit paths (or the full tree when len(input.Paths) == 0).
	checkoutTarballPathThreshold = 8

	// checkoutBlobConcurrency bounds parallel GetBlobRaw calls on the tree
	// fallback / small-path checkout path.
	checkoutBlobConcurrency = 16

	// minMaxArchiveStreamBytes / maxMaxArchiveStreamBytes cap the decompressed
	// tarball stream to avoid decompressing giant repositories or zip bombs
	// before falling back to GetTree+GetBlobRaw.
	minMaxArchiveStreamBytes = 256 << 20 // 256 MiB
	maxMaxArchiveStreamBytes = 512 << 20 // 512 MiB

	// minMaxArchiveBufferBytes is the floor for the cumulative in-memory
	// payload cap across tar candidates before failing over to GetTree+GetBlobRaw.
	minMaxArchiveBufferBytes = 32 << 20 // 32 MiB

	// rateLimitObserveTimeout bounds how long rate-limit observation waits for
	// the requestCache gate when recording responses independently of req.Context().
	rateLimitObserveTimeout = 2 * time.Second
)

func archiveLimits(maxTotalBytes int64) (maxArchiveBytes, maxBufferBytes int64) {
	maxArchiveBytes = minMaxArchiveStreamBytes
	if maxTotalBytes >= maxMaxArchiveStreamBytes/8 {
		maxArchiveBytes = maxMaxArchiveStreamBytes
	} else if scaled := maxTotalBytes * 8; scaled > maxArchiveBytes {
		maxArchiveBytes = scaled
	}

	maxBufferBytes = minMaxArchiveBufferBytes
	if maxTotalBytes >= maxArchiveBytes/2 {
		maxBufferBytes = maxArchiveBytes
	} else if scaled := maxTotalBytes * 2; scaled > maxBufferBytes {
		maxBufferBytes = scaled
	}
	maxBufferBytes = min(maxArchiveBytes, maxBufferBytes)
	return maxArchiveBytes, maxBufferBytes
}

type checkoutOptions struct {
	maxFiles           int
	maxFileBytes       int64
	maxBinaryFileBytes int64
	maxTotalBytes      int64
	maxAnyFileBytes    int64
	includeBinary      bool
}

// CheckoutFiles reads the repository's tree at input.Ref without a local
// clone. Full-tree checkouts and larger explicit path filters (>8 paths)
// stream a single repository tarball archive first (which applies
// .gitattributes export-ignore/export-subst per GitHub archive semantics) and
// fall back to GetTree + bounded-concurrency GetBlobRaw if archive retrieval
// fails. Symlinks are returned with their link target as content, matching the
// Git tree API (mode 120000); other non-regular archive entries (FIFOs, hard
// links, devices) are reported in Skipped. Small explicit path filters
// (1..8 paths) go directly to GetTree + concurrent GetBlobRaw.
//
// Text blobs are returned verbatim. Binary blobs (NUL byte / invalid UTF-8)
// are returned as base64 under their own per-file cap when input.IncludeBinary
// is set, and skipped otherwise. Oversized files and anything beyond the caps
// are skipped and reported, never errors — a partial checkout is the contract
// (backend.RepositoryReader).
func (b *Backend) CheckoutFiles(ctx context.Context, conn *codev1alpha1.Connection, cred backend.Credential, repo *codev1alpha1.Repository, input backend.RepositoryCheckoutInput) (backend.RepositoryCheckoutResult, error) {
	c, err := b.client(ctx, cred, conn.Spec.BaseURL)
	if err != nil {
		return backend.RepositoryCheckoutResult{}, err
	}
	org := owner(conn, repo)

	opts := checkoutOptions{
		maxFiles:           input.MaxFiles,
		maxFileBytes:       input.MaxFileBytes,
		maxBinaryFileBytes: input.MaxBinaryFileBytes,
		maxTotalBytes:      input.MaxTotalBytes,
		includeBinary:      input.IncludeBinary,
	}
	if opts.maxFiles <= 0 {
		opts.maxFiles = defaultCheckoutMaxFiles
	}
	if opts.maxFileBytes <= 0 {
		opts.maxFileBytes = defaultCheckoutMaxFileBytes
	}
	if opts.maxBinaryFileBytes <= 0 {
		opts.maxBinaryFileBytes = defaultCheckoutMaxBinaryFileBytes
	}
	if opts.maxTotalBytes <= 0 {
		opts.maxTotalBytes = defaultCheckoutMaxTotalBytes
		if opts.includeBinary {
			opts.maxTotalBytes = defaultCheckoutMaxTotalBytesWithBinary
		}
	}
	// The class is only known after download, so with binaries the
	// pre-download size check uses the larger of the two per-file caps.
	opts.maxAnyFileBytes = opts.maxFileBytes
	if opts.includeBinary {
		opts.maxAnyFileBytes = max(opts.maxFileBytes, opts.maxBinaryFileBytes)
	}

	ref := input.Ref
	if ref == "" {
		ref = repo.Spec.DefaultBranch
	}
	if ref == "" {
		current, resp, err := c.Repositories.Get(ctx, org, repo.Spec.Name)
		if err != nil {
			return backend.RepositoryCheckoutResult{}, classify(resp, err)
		}
		ref = current.GetDefaultBranch()
	}

	sha, resp, err := c.Repositories.GetCommitSHA1(ctx, org, repo.Spec.Name, ref, "")
	if err != nil {
		return backend.RepositoryCheckoutResult{}, classify(resp, fmt.Errorf("resolve ref %q: %w", ref, err))
	}

	var wantPaths map[string]bool
	recursive := true
	if len(input.Paths) > 0 {
		wantPaths = make(map[string]bool, len(input.Paths))
		recursive = false
		for _, p := range input.Paths {
			wantPaths[p] = true
			if strings.Contains(p, "/") {
				recursive = true
			}
		}
	}

	if len(input.Paths) == 0 || len(input.Paths) > checkoutTarballPathThreshold {
		tarResult, tarErr := b.checkoutFromTarball(ctx, c, org, repo.Spec.Name, cred.Token, ref, sha, wantPaths, opts)
		if tarErr == nil {
			return tarResult, nil
		}
		if ctx.Err() != nil {
			return backend.RepositoryCheckoutResult{}, classify(nil, ctx.Err())
		}
		var rateLimited *backend.RateLimitError
		if errors.As(tarErr, &rateLimited) {
			return backend.RepositoryCheckoutResult{}, tarErr
		}
		klog.FromContext(ctx).Info("github: tarball checkout failed, falling back to tree API",
			"owner", org, "repository", repo.Spec.Name, "ref", ref, "sha", sha, "err", sanitizeArchiveError(tarErr))
	}

	return b.checkoutFromTree(ctx, c, conn, cred, org, repo.Spec.Name, ref, sha, recursive, wantPaths, opts)
}

func (b *Backend) checkoutFromTarball(
	ctx context.Context,
	c *gogithub.Client,
	org, repoName, token, ref, sha string,
	wantPaths map[string]bool,
	opts checkoutOptions,
) (backend.RepositoryCheckoutResult, error) {
	// maxRedirects=0 avoids go-github following a 301 redirect with oauth2
	// Authorization headers attached; 302 archive links are returned directly.
	archiveURL, resp, err := c.Repositories.GetArchiveLink(
		ctx, org, repoName, gogithub.Tarball,
		&gogithub.RepositoryContentGetOptions{Ref: sha},
		0,
	)
	if err != nil {
		return backend.RepositoryCheckoutResult{}, classify(resp, fmt.Errorf("get archive link: %w", err))
	}
	if archiveURL == nil || archiveURL.String() == "" || (archiveURL.Scheme != "http" && archiveURL.Scheme != "https") || archiveURL.Host == "" {
		return backend.RepositoryCheckoutResult{}, errors.New("github: invalid archive URL")
	}

	// Plain HTTP client (no oauth2.Transport) so Authorization is sent only to
	// the API origin and stripped unconditionally once any hop leaves it.
	leftOrigin := !sameOrigin(c.BaseURL, archiveURL)
	archiveClient := &http.Client{
		Timeout: githubBlobRequestTimeout,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) >= 10 {
				return errors.New("stopped after 10 redirects")
			}
			if !sameOrigin(c.BaseURL, req.URL) {
				leftOrigin = true
			}
			if leftOrigin {
				req.Header.Del("Authorization")
			}
			return nil
		},
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, archiveURL.String(), nil)
	if err != nil {
		return backend.RepositoryCheckoutResult{}, err
	}
	if token != "" && sameOrigin(c.BaseURL, archiveURL) {
		req.Header.Set("Authorization", "Bearer "+token)
	}

	httpResp, err := archiveClient.Do(req)
	if err != nil {
		return backend.RepositoryCheckoutResult{}, err
	}
	defer func() { _ = httpResp.Body.Close() }()

	if httpResp.StatusCode != http.StatusOK {
		observedAt := b.requestCache().now()
		var errBody []byte
		if httpResp.StatusCode == http.StatusForbidden {
			const maxArchiveErrorBytes = 64 << 10
			errBody, _ = io.ReadAll(io.LimitReader(httpResp.Body, maxArchiveErrorBytes))
		}
		if isRateLimitResponse(httpResp, errBody) {
			retryAt := time.Time{}
			if token != "" && httpResp.Request != nil && sameOrigin(c.BaseURL, httpResp.Request.URL) {
				cache := b.requestCache()
				identity := requestIdentity{
					credential: credentialHash(token),
					host:       httpResp.Request.URL.Scheme + "://" + httpResp.Request.URL.Host,
				}
				obsCtx, cancel := context.WithTimeout(context.Background(), rateLimitObserveTimeout)
				if s, acqErr := cache.acquire(obsCtx, identity); acqErr == nil {
					s.observe(httpResp, errBody, observedAt)
					retryAt = s.until
					cache.release(s)
				}
				cancel()
			}
			if !retryAt.After(observedAt) {
				retryAt = rateLimitRetryAt(httpResp, observedAt, defaultRateLimitRetryAfter)
			}
			return backend.RepositoryCheckoutResult{}, &backend.RateLimitError{
				RetryAt: retryAt,
				Err:     fmt.Errorf("github: download archive: HTTP %d", httpResp.StatusCode),
			}
		}
		return backend.RepositoryCheckoutResult{}, fmt.Errorf("github: download archive: HTTP %d", httpResp.StatusCode)
	}

	maxArchiveBytes, maxBufferBytes := archiveLimits(opts.maxTotalBytes)
	result, err := readTarballArchive(httpResp.Body, ref, sha, wantPaths, opts, maxArchiveBytes, maxBufferBytes)
	if err != nil {
		return backend.RepositoryCheckoutResult{}, err
	}
	return result, nil
}

func sanitizeArchiveError(err error) string {
	var uerr *url.Error
	if errors.As(err, &uerr) {
		cloned := *uerr
		if parsed, parseErr := url.Parse(uerr.URL); parseErr == nil {
			parsed.User = nil
			parsed.RawQuery = ""
			parsed.Fragment = ""
			cloned.URL = parsed.String()
		}
		return cloned.Error()
	}
	return err.Error()
}

type tarCandidate struct {
	path       string
	size       int64
	nonRegular bool
	exceedsAny bool
	tooLarge   bool
	binary     bool
	data       []byte
}

type countingReader struct {
	r io.Reader
	n int64
}

func (cr *countingReader) Read(p []byte) (int, error) {
	n, err := cr.r.Read(p)
	cr.n += int64(n)
	return n, err
}

func readTarballArchive(
	body io.Reader,
	ref, sha string,
	wantPaths map[string]bool,
	opts checkoutOptions,
	maxArchiveBytes int64,
	maxBufferBytes int64,
) (backend.RepositoryCheckoutResult, error) {
	gzr, err := gzip.NewReader(body)
	if err != nil {
		return backend.RepositoryCheckoutResult{}, fmt.Errorf("open gzip archive: %w", err)
	}
	defer func() { _ = gzr.Close() }()

	cr := &countingReader{r: io.LimitReader(gzr, maxArchiveBytes+1)}
	tr := tar.NewReader(cr)

	var candidates []tarCandidate
	var bufferedBytes int64
	seen := make(map[string]struct{})
	for {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return backend.RepositoryCheckoutResult{}, fmt.Errorf("read tar archive: %w", err)
		}
		if cr.n > maxArchiveBytes {
			return backend.RepositoryCheckoutResult{}, fmt.Errorf("tar archive exceeded %d decompressed bytes", maxArchiveBytes)
		}
		if hdr.Typeflag == tar.TypeDir || hdr.Typeflag == tar.TypeXGlobalHeader {
			continue
		}
		rel, ok := stripTarTopLevel(hdr.Name)
		if !ok {
			continue
		}
		if _, dup := seen[rel]; dup {
			return backend.RepositoryCheckoutResult{}, fmt.Errorf("tar archive contains duplicate path %q", rel)
		}
		seen[rel] = struct{}{}
		if wantPaths != nil && !wantPaths[rel] {
			continue
		}
		var raw []byte
		switch hdr.Typeflag {
		case tar.TypeReg:
			if hdr.Size > opts.maxAnyFileBytes {
				candidates = append(candidates, tarCandidate{
					path:       rel,
					size:       hdr.Size,
					exceedsAny: true,
				})
				continue
			}
			raw, err = io.ReadAll(io.LimitReader(tr, opts.maxAnyFileBytes+1))
			if err != nil {
				return backend.RepositoryCheckoutResult{}, fmt.Errorf("read tar entry %s: %w", rel, err)
			}
			if cr.n > maxArchiveBytes {
				return backend.RepositoryCheckoutResult{}, fmt.Errorf("tar archive exceeded %d decompressed bytes", maxArchiveBytes)
			}
		case tar.TypeSymlink:
			raw = []byte(hdr.Linkname)
		default:
			candidates = append(candidates, tarCandidate{
				path:       rel,
				nonRegular: true,
			})
			continue
		}
		size := int64(len(raw))
		if size > opts.maxAnyFileBytes {
			candidates = append(candidates, tarCandidate{
				path:       rel,
				size:       size,
				exceedsAny: true,
			})
			continue
		}
		binary := isBinaryContent(raw)
		cand := tarCandidate{
			path:   rel,
			size:   size,
			binary: binary,
		}
		switch {
		case binary && !opts.includeBinary:
			// Discard payload immediately; only path/size/class are needed.
		case (binary && size > opts.maxBinaryFileBytes) || (!binary && size > opts.maxFileBytes):
			cand.tooLarge = true
		default:
			bufferedBytes += size
			if maxBufferBytes > 0 && bufferedBytes > maxBufferBytes {
				return backend.RepositoryCheckoutResult{}, fmt.Errorf("tar archive buffered payloads exceeded %d bytes", maxBufferBytes)
			}
			cand.data = raw
		}
		candidates = append(candidates, cand)
	}
	if cr.n > maxArchiveBytes {
		return backend.RepositoryCheckoutResult{}, fmt.Errorf("tar archive exceeded %d decompressed bytes", maxArchiveBytes)
	}

	sort.Slice(candidates, func(i, j int) bool { return candidates[i].path < candidates[j].path })

	result := backend.RepositoryCheckoutResult{Ref: ref, CommitSHA: sha}
	var total int64
	for i := range candidates {
		cand := &candidates[i]
		data := cand.data
		cand.data = nil
		switch {
		case cand.nonRegular:
			result.Skipped = appendSkip(result.Skipped, cand.path+" (non-regular)")
			continue
		case len(result.Files) >= opts.maxFiles:
			result.Skipped = appendSkip(result.Skipped, cand.path+" (file-count cap)")
			continue
		case cand.exceedsAny:
			result.Skipped = appendSkip(result.Skipped, cand.path+" (file too large)")
			continue
		case total+cand.size > opts.maxTotalBytes:
			result.Skipped = appendSkip(result.Skipped, cand.path+" (total-size cap)")
			continue
		case cand.binary && !opts.includeBinary:
			result.Skipped = appendSkip(result.Skipped, cand.path+" (binary)")
			continue
		case cand.tooLarge:
			result.Skipped = appendSkip(result.Skipped, cand.path+" (file too large)")
			continue
		}
		total += cand.size
		file := backend.RepositoryCommitFile{Path: cand.path}
		if cand.binary {
			file.Content = base64.StdEncoding.EncodeToString(data)
			file.Encoding = backend.EncodingBase64
		} else {
			file.Content = string(data)
		}
		result.Files = append(result.Files, file)
	}
	return result, nil
}

func (b *Backend) checkoutFromTree(
	ctx context.Context,
	c *gogithub.Client,
	conn *codev1alpha1.Connection,
	cred backend.Credential,
	org, repoName, ref, sha string,
	recursive bool,
	wantPaths map[string]bool,
	opts checkoutOptions,
) (backend.RepositoryCheckoutResult, error) {
	tree, resp, err := c.Git.GetTree(ctx, org, repoName, sha, recursive)
	if err != nil {
		return backend.RepositoryCheckoutResult{}, classify(resp, fmt.Errorf("read tree at %s: %w", sha, err))
	}

	result := backend.RepositoryCheckoutResult{Ref: ref, CommitSHA: sha}

	// Deterministic order — the tree API's order is unspecified across pages.
	entries := make([]*gogithub.TreeEntry, 0, len(tree.Entries))
	for _, e := range tree.Entries {
		if e.GetType() != "blob" {
			continue
		}
		if wantPaths != nil && !wantPaths[e.GetPath()] {
			continue
		}
		entries = append(entries, e)
	}
	sort.Slice(entries, func(i, j int) bool { return entries[i].GetPath() < entries[j].GetPath() })

	if tree.GetTruncated() && (wantPaths == nil || len(entries) < len(wantPaths)) {
		result.Skipped = append(result.Skipped, "(tree truncated by the host: repository has more entries than the tree API returns)")
	}

	if len(entries) == 0 {
		return result, nil
	}

	fastClient, closeFast, err := b.concurrentClient(cred, conn.Spec.BaseURL, githubRequestTimeout)
	if err != nil {
		return backend.RepositoryCheckoutResult{}, err
	}
	defer closeFast()

	var largeClient *gogithub.Client
	for _, entry := range entries {
		if int64(entry.GetSize()) > largeBlobBytes && int64(entry.GetSize()) <= opts.maxAnyFileBytes {
			var closeLarge func()
			largeClient, closeLarge, err = b.concurrentClient(cred, conn.Spec.BaseURL, githubBlobRequestTimeout)
			if err != nil {
				return backend.RepositoryCheckoutResult{}, err
			}
			defer closeLarge()
			break
		}
	}

	type waveItem struct {
		entry      *gogithub.TreeEntry
		skipReason string
		fetchIndex int // >= 0 when fetched in the current wave
	}

	var total int64
	cursor := 0
	for cursor < len(entries) {
		var wave []waveItem
		var toFetch []*gogithub.TreeEntry
		var batchCount int
		var batchSize int64

	buildWave:
		for cursor < len(entries) {
			entry := entries[cursor]
			size := int64(entry.GetSize())
			switch {
			case len(result.Files) >= opts.maxFiles:
				wave = append(wave, waveItem{entry: entry, skipReason: "file-count cap", fetchIndex: -1})
				cursor++
				continue
			case size > opts.maxAnyFileBytes:
				wave = append(wave, waveItem{entry: entry, skipReason: "file too large", fetchIndex: -1})
				cursor++
				continue
			case len(toFetch) == 0 && total+size > opts.maxTotalBytes:
				wave = append(wave, waveItem{entry: entry, skipReason: "total-size cap", fetchIndex: -1})
				cursor++
				continue
			case len(result.Files)+batchCount >= opts.maxFiles || total+batchSize+size > opts.maxTotalBytes:
				// Earlier in-flight entries may be skipped (e.g. binary), so settle
				// the current wave before deciding whether this entry fits.
				break buildWave
			}
			idx := len(toFetch)
			toFetch = append(toFetch, entry)
			wave = append(wave, waveItem{entry: entry, fetchIndex: idx})
			batchCount++
			batchSize += size
			cursor++
		}

		var fetched [][]byte
		if len(toFetch) > 0 {
			fetched = make([][]byte, len(toFetch))
			g, gctx := errgroup.WithContext(ctx)
			g.SetLimit(checkoutBlobConcurrency)
			for i, entry := range toFetch {
				bc := fastClient
				if int64(entry.GetSize()) > largeBlobBytes {
					bc = largeClient
				}
				g.Go(func() error {
					raw, resp, err := bc.Git.GetBlobRaw(gctx, org, repoName, entry.GetSHA())
					if err != nil {
						return classify(resp, fmt.Errorf("read blob %s: %w", entry.GetPath(), err))
					}
					fetched[i] = raw
					return nil
				})
			}
			if err := g.Wait(); err != nil {
				return backend.RepositoryCheckoutResult{}, err
			}
		}

		for _, item := range wave {
			p := item.entry.GetPath()
			if item.fetchIndex < 0 {
				reason := item.skipReason
				if len(result.Files) >= opts.maxFiles {
					reason = "file-count cap"
				}
				result.Skipped = appendSkip(result.Skipped, p+" ("+reason+")")
				continue
			}
			raw := fetched[item.fetchIndex]
			size := int64(len(raw))
			binary := isBinaryContent(raw)
			switch {
			case len(result.Files) >= opts.maxFiles:
				result.Skipped = appendSkip(result.Skipped, p+" (file-count cap)")
				continue
			case binary && !opts.includeBinary:
				result.Skipped = appendSkip(result.Skipped, p+" (binary)")
				continue
			case binary && size > opts.maxBinaryFileBytes, !binary && size > opts.maxFileBytes:
				result.Skipped = appendSkip(result.Skipped, p+" (file too large)")
				continue
			case total+size > opts.maxTotalBytes:
				result.Skipped = appendSkip(result.Skipped, p+" (total-size cap)")
				continue
			}
			total += size
			file := backend.RepositoryCommitFile{Path: p, Content: string(raw)}
			if binary {
				file.Content = base64.StdEncoding.EncodeToString(raw)
				file.Encoding = backend.EncodingBase64
			}
			result.Files = append(result.Files, file)
		}
	}
	return result, nil
}

func (b *Backend) concurrentClient(cred backend.Credential, baseURL string, timeout time.Duration) (*gogithub.Client, func(), error) {
	baseTransport := http.DefaultTransport.(*http.Transport).Clone()
	baseTransport.MaxIdleConnsPerHost = checkoutBlobConcurrency
	cleanup := baseTransport.CloseIdleConnections
	c, err := b.newClient(context.Background(), cred, baseURL, timeout, baseTransport, func(auth http.RoundTripper, credHash [32]byte) http.RoundTripper {
		return &concurrentThrottleTransport{
			base:       auth,
			cache:      b.requestCache(),
			credential: credHash,
		}
	})
	if err != nil {
		cleanup()
		return nil, nil, err
	}
	return c, cleanup, nil
}

// concurrentThrottleTransport shares rate-limit state with requestCache
// without holding the per-host serialization gate across the HTTP round trip.
type concurrentThrottleTransport struct {
	base       http.RoundTripper
	cache      *requestCache
	credential [32]byte
}

func (t *concurrentThrottleTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	identity := requestIdentity{t.credential, req.URL.Scheme + "://" + req.URL.Host}
	s, err := t.cache.acquire(req.Context(), identity)
	if err != nil {
		return nil, err
	}
	now := t.cache.now()
	throttled := now.Before(s.until)
	retryAt := s.until
	t.cache.release(s)
	if throttled {
		return nil, &backend.RateLimitError{RetryAt: retryAt}
	}

	resp, err := t.base.RoundTrip(req)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode == http.StatusForbidden || resp.Header.Get("X-RateLimit-Remaining") == "0" {
		observedAt := t.cache.now()
		var body []byte
		if resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode == http.StatusForbidden {
			body, err = io.ReadAll(io.LimitReader(resp.Body, maxCachedBytes+1))
			if err != nil {
				_ = resp.Body.Close()
				headerLimited := isRateLimitResponse(resp, nil)
				obsCtx, cancel := context.WithTimeout(context.Background(), rateLimitObserveTimeout)
				defer cancel()
				if s2, acqErr := t.cache.acquire(obsCtx, identity); acqErr == nil {
					if s2.observe(resp, nil, observedAt) {
						headerLimited = true
					}
					until := s2.until
					t.cache.release(s2)
					if headerLimited || observedAt.Before(until) {
						return nil, &backend.RateLimitError{RetryAt: until, Err: err}
					}
				} else if headerLimited {
					return nil, &backend.RateLimitError{RetryAt: rateLimitRetryAt(resp, observedAt, defaultRateLimitRetryAfter), Err: err}
				}
				return nil, err
			}
			resp.Body = &replayBody{Reader: io.MultiReader(bytes.NewReader(body), resp.Body), Closer: resp.Body}
		}
		limited := isRateLimitResponse(resp, body)
		var until time.Time
		obsCtx, cancel := context.WithTimeout(context.Background(), rateLimitObserveTimeout)
		defer cancel()
		if s2, acqErr := t.cache.acquire(obsCtx, identity); acqErr == nil {
			if s2.observe(resp, body, observedAt) {
				limited = true
			}
			until = s2.until
			t.cache.release(s2)
		} else if limited {
			until = rateLimitRetryAt(resp, observedAt, defaultRateLimitRetryAfter)
		}
		if limited {
			_ = resp.Body.Close()
			if !until.After(observedAt) {
				until = rateLimitRetryAt(resp, observedAt, defaultRateLimitRetryAfter)
			}
			return nil, &backend.RateLimitError{RetryAt: until, Err: fmt.Errorf("HTTP %d", resp.StatusCode)}
		}
		return resp, nil
	}
	if resp.StatusCode >= 200 && resp.StatusCode < 300 && s.hasBackoff.Load() {
		observedAt := t.cache.now()
		obsCtx, cancel := context.WithTimeout(context.Background(), rateLimitObserveTimeout)
		defer cancel()
		if s2, acqErr := t.cache.acquire(obsCtx, identity); acqErr == nil {
			s2.observe(resp, nil, observedAt)
			t.cache.release(s2)
		}
	}
	return resp, nil
}

func sameOrigin(a, b *url.URL) bool {
	return a != nil && b != nil &&
		strings.EqualFold(a.Scheme, b.Scheme) &&
		strings.EqualFold(a.Host, b.Host)
}

func stripTarTopLevel(name string) (string, bool) {
	name = strings.TrimPrefix(name, "./")
	slash := strings.IndexByte(name, '/')
	if slash <= 0 || slash == len(name)-1 {
		return "", false
	}
	top := name[:slash]
	if top == "." || top == ".." {
		return "", false
	}
	rel := path.Clean(name[slash+1:])
	if rel == "." || rel == ".." || strings.HasPrefix(rel, "/") || strings.HasPrefix(rel, "../") {
		return "", false
	}
	return rel, true
}

// isBinaryContent applies the standard text heuristic: a NUL byte or invalid
// UTF-8 marks the blob binary. Empty files are text.
func isBinaryContent(raw []byte) bool {
	if len(raw) == 0 {
		return false
	}
	if bytes.IndexByte(raw, 0) >= 0 {
		return true
	}
	return !utf8.Valid(raw)
}

// appendSkip bounds the skip list so a giant binary-heavy repository cannot
// inflate the result (the CR status caps at 100 entries anyway).
func appendSkip(skipped []string, entry string) []string {
	const maxSkipped = 100
	if len(skipped) >= maxSkipped {
		return skipped
	}
	if len(skipped) == maxSkipped-1 {
		return append(skipped, "(more paths skipped)")
	}
	return append(skipped, entry)
}
