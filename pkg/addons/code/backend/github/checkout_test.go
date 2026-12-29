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
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	codev1alpha1 "github.com/railgrid/railgrid/pkg/addons/code/apis/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/code/backend"
)

func TestIsBinaryContent(t *testing.T) {
	for _, tc := range []struct {
		name string
		raw  []byte
		want bool
	}{
		{"empty is text", nil, false},
		{"plain text", []byte("package main\n"), false},
		{"utf8 multibyte", []byte("héllo → wörld"), false},
		{"nul byte", []byte{0x89, 'P', 'N', 'G', 0x00}, true},
		{"invalid utf8", []byte{0xff, 0xfe, 0x41}, true},
	} {
		if got := isBinaryContent(tc.raw); got != tc.want {
			t.Errorf("%s: isBinaryContent = %v, want %v", tc.name, got, tc.want)
		}
	}
}

func TestAppendSkipBounds(t *testing.T) {
	var skipped []string
	for i := range 300 {
		skipped = appendSkip(skipped, strings.Repeat("x", 3)+"-"+string(rune('a'+i%26)))
	}
	if len(skipped) != 100 {
		t.Fatalf("skipped length = %d, want 100 (bounded)", len(skipped))
	}
	if skipped[99] != "(more paths skipped)" {
		t.Errorf("last entry = %q, want the overflow marker", skipped[99])
	}
}

var checkoutTestLogo = []byte{0x89, 'P', 'N', 'G', 0x00, 0x01, 0x02}

type tarTestEntry struct {
	name     string
	typeflag byte
	body     []byte
	linkname string
	pax      map[string]string
}

func buildTestTarGz(t *testing.T, entries []tarTestEntry) []byte {
	t.Helper()
	var buf bytes.Buffer
	gzw := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gzw)
	for _, e := range entries {
		tf := e.typeflag
		if tf == 0 {
			tf = tar.TypeReg
		}
		hdr := &tar.Header{
			Name:       e.name,
			Mode:       0o644,
			Typeflag:   tf,
			Linkname:   e.linkname,
			PAXRecords: e.pax,
		}
		if tf == tar.TypeDir {
			hdr.Mode = 0o755
		}
		if tf == tar.TypeReg {
			hdr.Size = int64(len(e.body))
		}
		if err := tw.WriteHeader(hdr); err != nil {
			t.Fatalf("write tar header %s: %v", e.name, err)
		}
		if tf == tar.TypeReg && len(e.body) > 0 {
			if _, err := tw.Write(e.body); err != nil {
				t.Fatalf("write tar body %s: %v", e.name, err)
			}
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatalf("close tar writer: %v", err)
	}
	if err := gzw.Close(); err != nil {
		t.Fatalf("close gzip writer: %v", err)
	}
	return buf.Bytes()
}

// checkoutTestServer serves one tree whose blobs exercise every cap; the
// returned map records which blobs were downloaded. It returns 404 for the
// tarball endpoint so tests that assert pre-download blob avoidance run the
// GetTree + GetBlobRaw fallback path.
func checkoutTestServer(t *testing.T) (*httptest.Server, map[string][]byte, map[string]bool) {
	t.Helper()
	blobs := map[string][]byte{
		"blob-readme": []byte("hello"),                           // text, 5 bytes
		"blob-logo":   checkoutTestLogo,                          // binary, 7 bytes
		"blob-long":   []byte("0123456789ab"),                    // text over the 8-byte text cap
		"blob-huge":   make([]byte, 20),                          // over both per-file caps
		"blob-late":   make([]byte, 14),                          // binary beyond the total cap
		"blob-wide":   append([]byte{0xff}, make([]byte, 14)...), // binary under its cap, over the text cap
	}
	var mu sync.Mutex
	downloaded := map[string]bool{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/api/v3/repos/acme/widgets/commits/main":
			_, _ = w.Write([]byte("commit-sha"))
		case r.URL.Path == "/api/v3/repos/acme/widgets/tarball/commit-sha":
			http.NotFound(w, r)
		case r.URL.Path == "/api/v3/repos/acme/widgets/git/trees/commit-sha":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"sha":"commit-sha","tree":[
				{"path":"README.md","type":"blob","sha":"blob-readme","size":5},
				{"path":"assets/logo.png","type":"blob","sha":"blob-logo","size":7},
				{"path":"assets/wide.bin","type":"blob","sha":"blob-wide","size":15},
				{"path":"docs/long.txt","type":"blob","sha":"blob-long","size":12},
				{"path":"dist/huge.bin","type":"blob","sha":"blob-huge","size":20},
				{"path":"zz/late.bin","type":"blob","sha":"blob-late","size":14},
				{"path":"src","type":"tree","sha":"tree-src"}
			]}`))
		case strings.HasPrefix(r.URL.Path, "/api/v3/repos/acme/widgets/git/blobs/"):
			sha := strings.TrimPrefix(r.URL.Path, "/api/v3/repos/acme/widgets/git/blobs/")
			raw, ok := blobs[sha]
			if !ok {
				http.NotFound(w, r)
				return
			}
			mu.Lock()
			downloaded[sha] = true
			mu.Unlock()
			_, _ = w.Write(raw)
		default:
			t.Errorf("unexpected GitHub request %s %s", r.Method, r.URL.Path)
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	return srv, blobs, downloaded
}

func runTestCheckout(t *testing.T, srv *httptest.Server, input backend.RepositoryCheckoutInput) backend.RepositoryCheckoutResult {
	t.Helper()
	got, err := New().CheckoutFiles(context.Background(),
		&codev1alpha1.Connection{Spec: codev1alpha1.ConnectionSpec{Owner: "acme", BaseURL: srv.URL}},
		backend.Credential{Token: "token"},
		&codev1alpha1.Repository{Spec: codev1alpha1.RepositorySpec{Name: "widgets", DefaultBranch: "main"}},
		input,
	)
	if err != nil {
		t.Fatalf("CheckoutFiles returned error: %v", err)
	}
	if got.CommitSHA != "commit-sha" || got.Ref != "main" {
		t.Fatalf("ref/sha = %s/%s", got.Ref, got.CommitSHA)
	}
	return got
}

// TestCheckoutFilesReturnsBinariesAsBase64 checks the per-class caps with
// IncludeBinary: text is verbatim under the text cap, binaries come back
// base64 under the binary cap, and everything else is skipped — oversized
// blobs without being downloaded.
func TestCheckoutFilesReturnsBinariesAsBase64(t *testing.T) {
	srv, blobs, downloaded := checkoutTestServer(t)
	got := runTestCheckout(t, srv, backend.RepositoryCheckoutInput{MaxFiles: 10, MaxFileBytes: 8, IncludeBinary: true, MaxBinaryFileBytes: 16, MaxTotalBytes: 40})
	want := []backend.RepositoryCommitFile{
		{Path: "README.md", Content: "hello"},
		{Path: "assets/logo.png", Content: base64.StdEncoding.EncodeToString(checkoutTestLogo), Encoding: backend.EncodingBase64},
		{Path: "assets/wide.bin", Content: base64.StdEncoding.EncodeToString(blobs["blob-wide"]), Encoding: backend.EncodingBase64},
	}
	if fmt.Sprint(got.Files) != fmt.Sprint(want) {
		t.Fatalf("files = %#v\nwant %#v", got.Files, want)
	}
	wantSkipped := []string{"dist/huge.bin (file too large)", "docs/long.txt (file too large)", "zz/late.bin (total-size cap)"}
	if strings.Join(got.Skipped, "|") != strings.Join(wantSkipped, "|") {
		t.Fatalf("skipped = %q, want %q", got.Skipped, wantSkipped)
	}
	// 5+7+15 bytes are in; long.txt (12) is fetched to classify it, but
	// huge.bin (over both caps) and late.bin (27+14 > 40) never are.
	if downloaded["blob-huge"] || downloaded["blob-late"] || !downloaded["blob-long"] {
		t.Fatalf("download set = %v", downloaded)
	}
}

// TestCheckoutFilesWithoutIncludeBinarySkipsBinaries is the pre-binary
// behavior: binaries are skipped, no file carries an encoding, and the
// pre-download check uses the text cap.
func TestCheckoutFilesWithoutIncludeBinarySkipsBinaries(t *testing.T) {
	srv, _, downloaded := checkoutTestServer(t)
	got := runTestCheckout(t, srv, backend.RepositoryCheckoutInput{MaxFiles: 10, MaxFileBytes: 8, MaxBinaryFileBytes: 16, MaxTotalBytes: 40})
	if len(got.Files) != 1 || got.Files[0] != (backend.RepositoryCommitFile{Path: "README.md", Content: "hello"}) {
		t.Fatalf("files = %#v, want only the text file", got.Files)
	}
	wantSkipped := []string{
		"assets/logo.png (binary)",
		"assets/wide.bin (file too large)",
		"dist/huge.bin (file too large)",
		"docs/long.txt (file too large)",
		"zz/late.bin (file too large)",
	}
	if strings.Join(got.Skipped, "|") != strings.Join(wantSkipped, "|") {
		t.Fatalf("skipped = %q, want %q", got.Skipped, wantSkipped)
	}
	for _, sha := range []string{"blob-wide", "blob-long", "blob-huge", "blob-late"} {
		if downloaded[sha] {
			t.Fatalf("%s is over the text cap but was downloaded", sha)
		}
	}
}

func TestBlobClientUsesLongerTimeout(t *testing.T) {
	b := New()
	cred := backend.Credential{Token: "token"}
	def, err := b.client(context.Background(), cred, "")
	if err != nil {
		t.Fatal(err)
	}
	blob, err := b.blobClient(context.Background(), cred, "")
	if err != nil {
		t.Fatal(err)
	}
	if got := def.Client().Timeout; got != githubRequestTimeout {
		t.Fatalf("default client timeout = %s, want %s", got, githubRequestTimeout)
	}
	if got := blob.Client().Timeout; got != githubBlobRequestTimeout || got <= githubRequestTimeout {
		t.Fatalf("blob client timeout = %s, want %s", got, githubBlobRequestTimeout)
	}
}

func TestCheckoutFilesPathFilterUsesMinimalTreeAndBlobs(t *testing.T) {
	var recursiveQueries []string
	var mu sync.Mutex
	downloaded := map[string]bool{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/api/v3/repos/acme/widgets/commits/main":
			_, _ = w.Write([]byte("commit-sha"))
		case r.URL.Path == "/api/v3/repos/acme/widgets/git/trees/commit-sha":
			recursiveQueries = append(recursiveQueries, r.URL.Query().Get("recursive"))
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"sha":"commit-sha","truncated":true,"tree":[
				{"path":"README.md","type":"blob","sha":"blob-readme","size":5},
				{"path":"railgrid-embed.json","type":"blob","sha":"blob-embed","size":14},
				{"path":"sub/a.txt","type":"blob","sha":"blob-sub","size":4}
			]}`))
		case strings.HasPrefix(r.URL.Path, "/api/v3/repos/acme/widgets/git/blobs/"):
			sha := strings.TrimPrefix(r.URL.Path, "/api/v3/repos/acme/widgets/git/blobs/")
			mu.Lock()
			downloaded[sha] = true
			mu.Unlock()
			if sha == "blob-embed" {
				_, _ = w.Write([]byte(`{"version":1}`))
				return
			}
			_, _ = w.Write([]byte("other"))
		default:
			t.Errorf("unexpected GitHub request %s %s", r.Method, r.URL.Path)
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)

	// Root-only path uses non-recursive tree fetch and downloads only that blob.
	got := runTestCheckout(t, srv, backend.RepositoryCheckoutInput{
		MaxFiles: 500, MaxFileBytes: 2 << 20, MaxTotalBytes: 16 << 20,
		Paths: []string{"railgrid-embed.json"},
	})
	if len(got.Files) != 1 || got.Files[0].Path != "railgrid-embed.json" {
		t.Fatalf("unexpected files: %+v", got.Files)
	}
	if len(got.Skipped) != 0 {
		t.Fatalf("expected no skipped entries when requested path was found, got %+v", got.Skipped)
	}
	if recursiveQueries[0] != "" {
		t.Fatalf("expected non-recursive tree query for root path, got recursive=%q", recursiveQueries[0])
	}
	if len(downloaded) != 1 || !downloaded["blob-embed"] {
		t.Fatalf("expected only blob-embed downloaded, got %v", downloaded)
	}

	// Absent root-only path downloads 0 blobs.
	clear(downloaded)
	missing := runTestCheckout(t, srv, backend.RepositoryCheckoutInput{
		MaxFiles: 500, MaxFileBytes: 2 << 20, MaxTotalBytes: 16 << 20,
		Paths: []string{"does-not-exist.json"},
	})
	if len(missing.Files) != 0 || len(downloaded) != 0 {
		t.Fatalf("expected 0 files and 0 blobs downloaded, got files=%+v downloaded=%v", missing.Files, downloaded)
	}
	if len(missing.Skipped) != 1 || !strings.HasPrefix(missing.Skipped[0], "(tree truncated") {
		t.Fatalf("expected truncated marker when requested path not found in truncated tree, got %+v", missing.Skipped)
	}
}

func TestCheckoutFilesTarballStreaming(t *testing.T) {
	wideBin := append([]byte{0xff}, make([]byte, 14)...) // 15 bytes binary
	tarball := buildTestTarGz(t, []tarTestEntry{
		// Deliberately out of alphabetical order + non-regular entries.
		{name: "acme-widgets-commit-sha/", typeflag: tar.TypeDir},
		{name: "acme-widgets-commit-sha/zz/late.bin", body: make([]byte, 14)},
		{name: "acme-widgets-commit-sha/docs/", typeflag: tar.TypeDir},
		{name: "acme-widgets-commit-sha/docs/link", typeflag: tar.TypeSymlink, linkname: "README"},
		{name: "acme-widgets-commit-sha/docs/hard", typeflag: tar.TypeLink, linkname: "acme-widgets-commit-sha/README.md"},
		{name: "acme-widgets-commit-sha/docs/fifo", typeflag: tar.TypeFifo},
		{name: "acme-widgets-commit-sha/docs/long.txt", body: []byte("0123456789ab"), pax: map[string]string{"comment": "pax-metadata"}},
		{name: "acme-widgets-commit-sha/dist/huge.bin", body: make([]byte, 20)},
		{name: "acme-widgets-commit-sha/assets/wide.bin", body: wideBin},
		{name: "acme-widgets-commit-sha/assets/logo.png", body: checkoutTestLogo},
		{name: "acme-widgets-commit-sha/README.md", body: []byte("hello")},
		{name: "acme-widgets-commit-sha/empty.txt", body: nil},
		{name: "acme-widgets-commit-sha/../../etc/passwd", body: []byte("escape")},
		{name: "stray-root-file", body: []byte("ignore")},
	})

	var archiveHits atomic.Int32
	archiveSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		archiveHits.Add(1)
		if got := r.Header.Get("Authorization"); got != "" {
			t.Errorf("cross-host archive server received Authorization header: %q", got)
		}
		w.Header().Set("Content-Type", "application/x-gzip")
		_, _ = w.Write(tarball)
	}))
	t.Cleanup(archiveSrv.Close)

	apiSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v3/repos/acme/widgets/commits/main":
			_, _ = w.Write([]byte("commit-sha"))
		case "/api/v3/repos/acme/widgets/tarball/commit-sha":
			w.Header().Set("Location", archiveSrv.URL+"/acme/widgets/legacy.tar.gz/commit-sha?token=signed")
			w.WriteHeader(http.StatusFound)
		default:
			t.Errorf("unexpected GitHub API request %s %s (tarball path should not call tree/blobs)", r.Method, r.URL.Path)
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(apiSrv.Close)

	t.Run("include binary base64 and deterministic order", func(t *testing.T) {
		got := runTestCheckout(t, apiSrv, backend.RepositoryCheckoutInput{
			MaxFiles: 10, MaxFileBytes: 8, IncludeBinary: true, MaxBinaryFileBytes: 16, MaxTotalBytes: 46,
		})
		want := []backend.RepositoryCommitFile{
			{Path: "README.md", Content: "hello"},
			{Path: "assets/logo.png", Content: base64.StdEncoding.EncodeToString(checkoutTestLogo), Encoding: backend.EncodingBase64},
			{Path: "assets/wide.bin", Content: base64.StdEncoding.EncodeToString(wideBin), Encoding: backend.EncodingBase64},
			{Path: "docs/link", Content: "README"},
			{Path: "empty.txt", Content: ""},
		}
		if fmt.Sprint(got.Files) != fmt.Sprint(want) {
			t.Fatalf("files = %#v\nwant %#v", got.Files, want)
		}
		wantSkipped := []string{
			"dist/huge.bin (file too large)",
			"docs/fifo (non-regular)",
			"docs/hard (non-regular)",
			"docs/long.txt (file too large)",
			"zz/late.bin (total-size cap)",
		}
		if strings.Join(got.Skipped, "|") != strings.Join(wantSkipped, "|") {
			t.Fatalf("skipped = %q, want %q", got.Skipped, wantSkipped)
		}
	})

	t.Run("skip binaries", func(t *testing.T) {
		got := runTestCheckout(t, apiSrv, backend.RepositoryCheckoutInput{
			MaxFiles: 10, MaxFileBytes: 8, MaxBinaryFileBytes: 16, MaxTotalBytes: 40,
		})
		want := []backend.RepositoryCommitFile{
			{Path: "README.md", Content: "hello"},
			{Path: "docs/link", Content: "README"},
			{Path: "empty.txt", Content: ""},
		}
		if fmt.Sprint(got.Files) != fmt.Sprint(want) {
			t.Fatalf("files = %#v\nwant %#v", got.Files, want)
		}
		wantSkipped := []string{
			"assets/logo.png (binary)",
			"assets/wide.bin (file too large)",
			"dist/huge.bin (file too large)",
			"docs/fifo (non-regular)",
			"docs/hard (non-regular)",
			"docs/long.txt (file too large)",
			"zz/late.bin (file too large)",
		}
		if strings.Join(got.Skipped, "|") != strings.Join(wantSkipped, "|") {
			t.Fatalf("skipped = %q, want %q", got.Skipped, wantSkipped)
		}
	})

	t.Run("file-count cap", func(t *testing.T) {
		got := runTestCheckout(t, apiSrv, backend.RepositoryCheckoutInput{
			MaxFiles: 2, MaxFileBytes: 8, IncludeBinary: true, MaxBinaryFileBytes: 16, MaxTotalBytes: 100,
		})
		want := []backend.RepositoryCommitFile{
			{Path: "README.md", Content: "hello"},
			{Path: "assets/logo.png", Content: base64.StdEncoding.EncodeToString(checkoutTestLogo), Encoding: backend.EncodingBase64},
		}
		if fmt.Sprint(got.Files) != fmt.Sprint(want) {
			t.Fatalf("files = %#v\nwant %#v", got.Files, want)
		}
		wantSkipped := []string{
			"assets/wide.bin (file-count cap)",
			"dist/huge.bin (file-count cap)",
			"docs/fifo (non-regular)",
			"docs/hard (non-regular)",
			"docs/link (file-count cap)",
			"docs/long.txt (file-count cap)",
			"empty.txt (file-count cap)",
			"zz/late.bin (file-count cap)",
		}
		if strings.Join(got.Skipped, "|") != strings.Join(wantSkipped, "|") {
			t.Fatalf("skipped = %q, want %q", got.Skipped, wantSkipped)
		}
	})

	if archiveHits.Load() != 3 {
		t.Fatalf("archive server hits = %d, want 3", archiveHits.Load())
	}
}

func TestSanitizeArchiveErrorStripsQueryAndUserinfo(t *testing.T) {
	uerr := &url.Error{
		Op:  "Get",
		URL: "https://user:pass@codeload.github.com/acme/widgets/legacy.tar.gz/sha?token=secret123#frag",
		Err: errors.New("connection reset"),
	}
	got := sanitizeArchiveError(fmt.Errorf("wrapped: %w", uerr))
	for _, forbidden := range []string{"token=secret123", "user:pass", "#frag"} {
		if strings.Contains(got, forbidden) {
			t.Fatalf("sanitizeArchiveError leaked %q in %q", forbidden, got)
		}
	}
	if !strings.Contains(got, "https://codeload.github.com/acme/widgets/legacy.tar.gz/sha") {
		t.Fatalf("sanitizeArchiveError dropped base URL: %q", got)
	}
	plain := sanitizeArchiveError(errors.New("plain error"))
	if plain != "plain error" {
		t.Fatalf("plain error = %q, want %q", plain, "plain error")
	}
}

func TestCheckoutFilesTarballPathFilterLargeSet(t *testing.T) {
	entries := make([]tarTestEntry, 0, 20)
	for i := range 20 {
		entries = append(entries, tarTestEntry{
			name: fmt.Sprintf("acme-widgets-commit-sha/dir/f%02d.txt", i),
			body: []byte(fmt.Sprintf("content-%02d", i)),
		})
	}
	tarball := buildTestTarGz(t, entries)

	var tarballCalled atomic.Bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v3/repos/acme/widgets/commits/main":
			_, _ = w.Write([]byte("commit-sha"))
		case "/api/v3/repos/acme/widgets/tarball/commit-sha":
			tarballCalled.Store(true)
			w.Header().Set("Location", "http://"+r.Host+"/archive.tar.gz")
			w.WriteHeader(http.StatusFound)
		case "/archive.tar.gz":
			_, _ = w.Write(tarball)
		default:
			t.Errorf("unexpected request %s %s (large path set should use tarball)", r.Method, r.URL.Path)
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)

	// 9 paths (> checkoutTarballPathThreshold=8), deliberately unsorted + 1 missing.
	paths := []string{
		"dir/f19.txt", "dir/f05.txt", "dir/f01.txt", "dir/f12.txt",
		"dir/f03.txt", "dir/f15.txt", "dir/f00.txt", "dir/f08.txt", "dir/missing.txt",
	}
	got := runTestCheckout(t, srv, backend.RepositoryCheckoutInput{
		MaxFiles: 100, MaxFileBytes: 1024, MaxTotalBytes: 4096,
		Paths: paths,
	})
	if !tarballCalled.Load() {
		t.Fatal("expected tarball endpoint to be used for >8 paths")
	}
	wantPaths := []string{"dir/f00.txt", "dir/f01.txt", "dir/f03.txt", "dir/f05.txt", "dir/f08.txt", "dir/f12.txt", "dir/f15.txt", "dir/f19.txt"}
	if len(got.Files) != len(wantPaths) {
		t.Fatalf("got %d files (%+v), want %d", len(got.Files), got.Files, len(wantPaths))
	}
	for i, wp := range wantPaths {
		if got.Files[i].Path != wp {
			t.Fatalf("file[%d] = %q, want %q", i, got.Files[i].Path, wp)
		}
	}
	if len(got.Skipped) != 0 {
		t.Fatalf("unexpected skipped: %+v", got.Skipped)
	}
}

func TestStripTarTopLevel(t *testing.T) {
	for _, tc := range []struct {
		name   string
		want   string
		wantOK bool
	}{
		{"acme-widgets-sha/README.md", "README.md", true},
		{"acme-widgets-sha/src/main.go", "src/main.go", true},
		{"./acme-widgets-sha/a/b.txt", "a/b.txt", true},
		{"acme-widgets-sha/", "", false},
		{"stray-root-file", "", false},
		{"/etc/passwd", "", false},
		{"../etc/passwd", "", false},
		{"././README.md", "", false},
		{"./../etc/passwd", "", false},
		{"acme-widgets-sha/../../etc/passwd", "", false},
	} {
		got, ok := stripTarTopLevel(tc.name)
		if got != tc.want || ok != tc.wantOK {
			t.Errorf("stripTarTopLevel(%q) = (%q, %v), want (%q, %v)", tc.name, got, ok, tc.want, tc.wantOK)
		}
	}
}

func TestCheckoutFilesTreeSkipReasonFileCountPrecedence(t *testing.T) {
	// Wave fills MaxFiles=1 with a.txt while b.txt exceeds MaxFileBytes; once
	// the wave settles, b.txt must report "(file-count cap)", matching serial
	// and tarball behavior.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v3/repos/acme/widgets/commits/main":
			_, _ = w.Write([]byte("commit-sha"))
		case "/api/v3/repos/acme/widgets/tarball/commit-sha":
			http.NotFound(w, r)
		case "/api/v3/repos/acme/widgets/git/trees/commit-sha":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"sha":"commit-sha","tree":[
				{"path":"a.txt","type":"blob","sha":"blob-a","size":5},
				{"path":"b.bin","type":"blob","sha":"blob-b","size":20},
				{"path":"c.txt","type":"blob","sha":"blob-c","size":5}
			]}`))
		case "/api/v3/repos/acme/widgets/git/blobs/blob-a":
			_, _ = w.Write([]byte("hello"))
		default:
			t.Errorf("unexpected GitHub request %s %s", r.Method, r.URL.Path)
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)

	got := runTestCheckout(t, srv, backend.RepositoryCheckoutInput{
		MaxFiles: 1, MaxFileBytes: 8, MaxTotalBytes: 40,
	})
	if len(got.Files) != 1 || got.Files[0].Path != "a.txt" {
		t.Fatalf("files = %#v, want only a.txt", got.Files)
	}
	wantSkipped := []string{"b.bin (file-count cap)", "c.txt (file-count cap)"}
	if strings.Join(got.Skipped, "|") != strings.Join(wantSkipped, "|") {
		t.Fatalf("skipped = %q, want %q", got.Skipped, wantSkipped)
	}
}

func TestCheckoutFilesTarballCrossHostRedirectStripsAuth(t *testing.T) {
	tarball := buildTestTarGz(t, []tarTestEntry{
		{name: "acme-widgets-commit-sha/README.md", body: []byte("ok")},
	})

	var apiAuthOnSameHost, bounceBackAuth, doubleBounceAuth, cdnAuth atomic.Value
	var apiSrvURL string

	cdnSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		cdnAuth.Store(r.Header.Get("Authorization"))
		switch r.URL.Path {
		case "/redirect-back":
			w.Header().Set("Location", apiSrvURL+"/final-archive")
			w.WriteHeader(http.StatusFound)
		case "/redirect-back-twice":
			w.Header().Set("Location", apiSrvURL+"/bounce-hop")
			w.WriteHeader(http.StatusFound)
		default:
			_, _ = w.Write(tarball)
		}
	}))
	t.Cleanup(cdnSrv.Close)

	mode := "same-to-cross"
	apiSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v3/repos/acme/widgets/commits/main":
			_, _ = w.Write([]byte("commit-sha"))
		case "/api/v3/repos/acme/widgets/tarball/commit-sha":
			if mode == "direct-cross" {
				w.Header().Set("Location", cdnSrv.URL+"/direct")
			} else {
				w.Header().Set("Location", apiSrvURL+"/hop-same")
			}
			w.WriteHeader(http.StatusFound)
		case "/hop-same":
			apiAuthOnSameHost.Store(r.Header.Get("Authorization"))
			switch mode {
			case "bounce-back":
				w.Header().Set("Location", cdnSrv.URL+"/redirect-back")
			case "double-bounce":
				w.Header().Set("Location", cdnSrv.URL+"/redirect-back-twice")
			default:
				w.Header().Set("Location", cdnSrv.URL+"/after-hop")
			}
			w.WriteHeader(http.StatusFound)
		case "/bounce-hop":
			bounceBackAuth.Store(r.Header.Get("Authorization"))
			w.Header().Set("Location", apiSrvURL+"/final-archive")
			w.WriteHeader(http.StatusFound)
		case "/final-archive":
			if mode == "double-bounce" {
				doubleBounceAuth.Store(r.Header.Get("Authorization"))
			} else {
				bounceBackAuth.Store(r.Header.Get("Authorization"))
			}
			_, _ = w.Write(tarball)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(apiSrv.Close)
	apiSrvURL = apiSrv.URL

	for _, tc := range []struct {
		name             string
		mode             string
		wantSameHost     string
		wantCDN          string
		wantBounceBack   string
		wantDoubleBounce string
	}{
		{"direct cross-host redirect", "direct-cross", "", "", "", ""},
		{"same-host then cross-host redirect", "same-to-cross", "Bearer token", "", "", ""},
		{"cross-host bounce back does not restore auth", "bounce-back", "Bearer token", "", "", ""},
		{"cross-host double bounce back does not restore auth", "double-bounce", "Bearer token", "", "", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			mode = tc.mode
			apiAuthOnSameHost.Store("")
			cdnAuth.Store("")
			bounceBackAuth.Store("")
			doubleBounceAuth.Store("")

			got := runTestCheckout(t, apiSrv, backend.RepositoryCheckoutInput{})
			if len(got.Files) != 1 || got.Files[0].Content != "ok" {
				t.Fatalf("unexpected files: %+v", got.Files)
			}
			if got := apiAuthOnSameHost.Load().(string); got != tc.wantSameHost {
				t.Fatalf("same-host Authorization = %q, want %q", got, tc.wantSameHost)
			}
			if got := cdnAuth.Load().(string); got != tc.wantCDN {
				t.Fatalf("cross-host Authorization = %q, want %q", got, tc.wantCDN)
			}
			if got := bounceBackAuth.Load().(string); got != tc.wantBounceBack {
				t.Fatalf("bounce-back Authorization = %q, want %q", got, tc.wantBounceBack)
			}
			if got := doubleBounceAuth.Load().(string); got != tc.wantDoubleBounce {
				t.Fatalf("double-bounce Authorization = %q, want %q", got, tc.wantDoubleBounce)
			}
		})
	}
}

func TestCheckoutFilesTarballStreamLimitFallback(t *testing.T) {
	tarball := buildTestTarGz(t, []tarTestEntry{
		{name: "acme-widgets-commit-sha/a.txt", body: bytes.Repeat([]byte("a"), 256)},
		{name: "acme-widgets-commit-sha/b.txt", body: bytes.Repeat([]byte("b"), 256)},
	})
	opts := checkoutOptions{
		maxFiles: 10, maxFileBytes: 1024, maxBinaryFileBytes: 1024, maxTotalBytes: 4096, maxAnyFileBytes: 1024,
	}
	if _, err := readTarballArchive(bytes.NewReader(tarball), "main", "commit-sha", nil, opts, 100, 1<<20); err == nil {
		t.Fatal("expected error when decompressed archive exceeds maxArchiveBytes")
	}
	// Buffered-payload cap fails even when decompressed bytes fit maxArchiveBytes.
	if _, err := readTarballArchive(bytes.NewReader(tarball), "main", "commit-sha", nil, opts, 1<<20, 300); err == nil || !strings.Contains(err.Error(), "buffered payloads") {
		t.Fatalf("expected buffered-payload cap error, got %v", err)
	}
	// Oversized individual entry is skipped without failing.
	opts.maxFileBytes = 100
	opts.maxAnyFileBytes = 100
	got, err := readTarballArchive(bytes.NewReader(tarball), "main", "commit-sha", nil, opts, 1<<20, 1<<20)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(got.Files) != 0 || len(got.Skipped) != 2 {
		t.Fatalf("expected 0 files and 2 skipped, got files=%+v skipped=%+v", got.Files, got.Skipped)
	}
}

func TestArchiveLimitsOverflowAndBounds(t *testing.T) {
	maxArc, maxBuf := archiveLimits(defaultCheckoutMaxTotalBytes)
	if maxArc != minMaxArchiveStreamBytes || maxBuf != minMaxArchiveBufferBytes {
		t.Fatalf("default text limits = (%d, %d), want (%d, %d)", maxArc, maxBuf, minMaxArchiveStreamBytes, minMaxArchiveBufferBytes)
	}
	maxArc, maxBuf = archiveLimits(defaultCheckoutMaxTotalBytesWithBinary)
	if maxArc != defaultCheckoutMaxTotalBytesWithBinary*8 || maxBuf != defaultCheckoutMaxTotalBytesWithBinary*2 {
		t.Fatalf("default binary limits = (%d, %d), want (%d, %d)", maxArc, maxBuf, defaultCheckoutMaxTotalBytesWithBinary*8, defaultCheckoutMaxTotalBytesWithBinary*2)
	}
	maxArc, maxBuf = archiveLimits(math.MaxInt64)
	if maxArc != maxMaxArchiveStreamBytes || maxBuf != maxMaxArchiveStreamBytes {
		t.Fatalf("MaxInt64 limits = (%d, %d), want (%d, %d)", maxArc, maxBuf, maxMaxArchiveStreamBytes, maxMaxArchiveStreamBytes)
	}
}

func TestCheckoutFilesTarballDuplicatePathFallback(t *testing.T) {
	tarball := buildTestTarGz(t, []tarTestEntry{
		{name: "acme-widgets-commit-sha/a.txt", body: []byte("first")},
		{name: "acme-widgets-commit-sha/./a.txt", body: []byte("second")},
	})
	opts := checkoutOptions{
		maxFiles: 10, maxFileBytes: 1024, maxBinaryFileBytes: 1024, maxTotalBytes: 4096, maxAnyFileBytes: 1024,
	}
	if _, err := readTarballArchive(bytes.NewReader(tarball), "main", "commit-sha", nil, opts, 1<<20, 1<<20); err == nil || !strings.Contains(err.Error(), "duplicate path") {
		t.Fatalf("expected duplicate path error, got %v", err)
	}

	// End-to-end CheckoutFiles falls back to GetTree + GetBlobRaw on duplicate paths.
	var treeCalled atomic.Bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v3/repos/acme/widgets/commits/main":
			_, _ = w.Write([]byte("commit-sha"))
		case "/api/v3/repos/acme/widgets/tarball/commit-sha":
			w.Header().Set("Location", "http://"+r.Host+"/dup.tar.gz")
			w.WriteHeader(http.StatusFound)
		case "/dup.tar.gz":
			_, _ = w.Write(tarball)
		case "/api/v3/repos/acme/widgets/git/trees/commit-sha":
			treeCalled.Store(true)
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"sha":"commit-sha","tree":[{"path":"a.txt","type":"blob","sha":"blob-a","size":5}]}`))
		case "/api/v3/repos/acme/widgets/git/blobs/blob-a":
			_, _ = w.Write([]byte("clean"))
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)

	got := runTestCheckout(t, srv, backend.RepositoryCheckoutInput{})
	if !treeCalled.Load() {
		t.Fatal("expected fallback to GetTree on duplicate tarball path")
	}
	if len(got.Files) != 1 || got.Files[0].Path != "a.txt" || got.Files[0].Content != "clean" {
		t.Fatalf("unexpected fallback files: %+v", got.Files)
	}
}

func TestCheckoutFilesSmallPathsConcurrentBlobs(t *testing.T) {
	type treeEntry struct {
		Path string `json:"path"`
		Type string `json:"type"`
		SHA  string `json:"sha"`
		Size int    `json:"size"`
	}
	var treeEntries []treeEntry
	blobs := map[string][]byte{}
	for i := range 12 {
		sha := fmt.Sprintf("blob-%02d", i)
		body := []byte(fmt.Sprintf("file-%02d", i))
		treeEntries = append(treeEntries, treeEntry{
			Path: fmt.Sprintf("src/f%02d.txt", i), Type: "blob", SHA: sha, Size: len(body),
		})
		blobs[sha] = body
	}
	// Deliberately reverse order in tree response.
	for i, j := 0, len(treeEntries)-1; i < j; i, j = i+1, j-1 {
		treeEntries[i], treeEntries[j] = treeEntries[j], treeEntries[i]
	}

	var inFlight, maxInFlight atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/api/v3/repos/acme/widgets/commits/main":
			_, _ = w.Write([]byte("commit-sha"))
		case r.URL.Path == "/api/v3/repos/acme/widgets/tarball/commit-sha":
			t.Errorf("tarball endpoint must not be called for <=8 paths")
			http.NotFound(w, r)
		case r.URL.Path == "/api/v3/repos/acme/widgets/git/trees/commit-sha":
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{"sha": "commit-sha", "tree": treeEntries})
		case strings.HasPrefix(r.URL.Path, "/api/v3/repos/acme/widgets/git/blobs/"):
			cur := inFlight.Add(1)
			for {
				prev := maxInFlight.Load()
				if cur <= prev || maxInFlight.CompareAndSwap(prev, cur) {
					break
				}
			}
			time.Sleep(25 * time.Millisecond)
			inFlight.Add(-1)
			sha := strings.TrimPrefix(r.URL.Path, "/api/v3/repos/acme/widgets/git/blobs/")
			_, _ = w.Write(blobs[sha])
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)

	paths := []string{
		"src/f07.txt", "src/f01.txt", "src/f05.txt", "src/f03.txt",
		"src/f00.txt", "src/f06.txt", "src/f02.txt", "src/f04.txt",
	}
	got := runTestCheckout(t, srv, backend.RepositoryCheckoutInput{
		MaxFiles: 100, MaxFileBytes: 1024, MaxTotalBytes: 4096,
		Paths: paths,
	})
	if maxInFlight.Load() < 2 {
		t.Fatalf("expected concurrent blob downloads, maxInFlight = %d", maxInFlight.Load())
	}
	if len(got.Files) != 8 {
		t.Fatalf("got %d files, want 8", len(got.Files))
	}
	for i := range 8 {
		want := fmt.Sprintf("src/f%02d.txt", i)
		if got.Files[i].Path != want {
			t.Fatalf("file[%d] = %q, want %q", i, got.Files[i].Path, want)
		}
	}
}

func TestCheckoutFilesFallbackConcurrentOnArchiveError(t *testing.T) {
	for _, tc := range []struct {
		name           string
		archiveHandler func(w http.ResponseWriter, r *http.Request)
	}{
		{
			name: "GetArchiveLink returns 500",
			archiveHandler: func(w http.ResponseWriter, _ *http.Request) {
				http.Error(w, "internal error", http.StatusInternalServerError)
			},
		},
		{
			name: "archive download returns corrupt gzip",
			archiveHandler: func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/api/v3/repos/acme/widgets/tarball/commit-sha" {
					w.Header().Set("Location", "http://"+r.Host+"/bad.tar.gz")
					w.WriteHeader(http.StatusFound)
					return
				}
				_, _ = w.Write([]byte("not a valid gzip stream"))
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			type treeEntry struct {
				Path string `json:"path"`
				Type string `json:"type"`
				SHA  string `json:"sha"`
				Size int    `json:"size"`
			}
			var treeEntries []treeEntry
			for i := 9; i >= 0; i-- {
				treeEntries = append(treeEntries, treeEntry{
					Path: fmt.Sprintf("p%02d.txt", i), Type: "blob", SHA: fmt.Sprintf("b%02d", i), Size: 3,
				})
			}
			var inFlight, maxInFlight atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch {
				case r.URL.Path == "/api/v3/repos/acme/widgets/commits/main":
					_, _ = w.Write([]byte("commit-sha"))
				case r.URL.Path == "/api/v3/repos/acme/widgets/tarball/commit-sha", r.URL.Path == "/bad.tar.gz":
					tc.archiveHandler(w, r)
				case r.URL.Path == "/api/v3/repos/acme/widgets/git/trees/commit-sha":
					w.Header().Set("Content-Type", "application/json")
					_ = json.NewEncoder(w).Encode(map[string]any{"sha": "commit-sha", "tree": treeEntries})
				case strings.HasPrefix(r.URL.Path, "/api/v3/repos/acme/widgets/git/blobs/"):
					cur := inFlight.Add(1)
					for {
						prev := maxInFlight.Load()
						if cur <= prev || maxInFlight.CompareAndSwap(prev, cur) {
							break
						}
					}
					time.Sleep(25 * time.Millisecond)
					inFlight.Add(-1)
					sha := strings.TrimPrefix(r.URL.Path, "/api/v3/repos/acme/widgets/git/blobs/")
					_, _ = w.Write([]byte(sha))
				default:
					http.NotFound(w, r)
				}
			}))
			t.Cleanup(srv.Close)

			got := runTestCheckout(t, srv, backend.RepositoryCheckoutInput{
				MaxFiles: 100, MaxFileBytes: 1024, MaxTotalBytes: 4096,
			})
			if maxInFlight.Load() < 2 {
				t.Fatalf("expected concurrent fallback blob downloads, maxInFlight = %d", maxInFlight.Load())
			}
			if len(got.Files) != 10 {
				t.Fatalf("got %d files, want 10", len(got.Files))
			}
			for i := range 10 {
				want := fmt.Sprintf("p%02d.txt", i)
				if got.Files[i].Path != want {
					t.Fatalf("file[%d] = %q, want %q", i, got.Files[i].Path, want)
				}
			}
		})
	}
}

func TestCheckoutFilesArchiveRateLimitDoesNotFallback(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v3/repos/acme/widgets/commits/main":
			_, _ = w.Write([]byte("commit-sha"))
		case "/api/v3/repos/acme/widgets/tarball/commit-sha":
			w.Header().Set("Location", "http://"+r.Host+"/limited.tar.gz")
			w.WriteHeader(http.StatusFound)
		case "/limited.tar.gz":
			w.Header().Set("Retry-After", "60")
			w.WriteHeader(http.StatusTooManyRequests)
		default:
			t.Errorf("unexpected fallback request %s %s after rate limit", r.Method, r.URL.Path)
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)

	_, err := New().CheckoutFiles(context.Background(),
		&codev1alpha1.Connection{Spec: codev1alpha1.ConnectionSpec{Owner: "acme", BaseURL: srv.URL}},
		backend.Credential{Token: "token"},
		&codev1alpha1.Repository{Spec: codev1alpha1.RepositorySpec{Name: "widgets", DefaultBranch: "main"}},
		backend.RepositoryCheckoutInput{},
	)
	var rateLimited *backend.RateLimitError
	if !errors.As(err, &rateLimited) {
		t.Fatalf("expected *backend.RateLimitError, got %T: %v", err, err)
	}
}

func TestCheckoutFiles250FilesLatency(t *testing.T) {
	const fileCount = 250
	const blobLatency = 12 * time.Millisecond // serial would take >= 3.0s

	type treeEntry struct {
		Path string `json:"path"`
		Type string `json:"type"`
		SHA  string `json:"sha"`
		Size int    `json:"size"`
	}
	treeEntries := make([]treeEntry, fileCount)
	tarEntries := make([]tarTestEntry, fileCount)
	for i := range fileCount {
		p := fmt.Sprintf("pkg/file-%03d.txt", i)
		sha := fmt.Sprintf("sha-%03d", i)
		body := []byte(fmt.Sprintf("payload-%03d", i))
		treeEntries[i] = treeEntry{Path: p, Type: "blob", SHA: sha, Size: len(body)}
		tarEntries[i] = tarTestEntry{name: "acme-widgets-commit-sha/" + p, body: body}
	}
	tarball := buildTestTarGz(t, tarEntries)

	t.Run("tarball single archive download", func(t *testing.T) {
		var blobHits atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/api/v3/repos/acme/widgets/commits/main":
				_, _ = w.Write([]byte("commit-sha"))
			case "/api/v3/repos/acme/widgets/tarball/commit-sha":
				w.Header().Set("Location", "http://"+r.Host+"/archive.tar.gz")
				w.WriteHeader(http.StatusFound)
			case "/archive.tar.gz":
				time.Sleep(blobLatency)
				_, _ = w.Write(tarball)
			default:
				blobHits.Add(1)
				http.NotFound(w, r)
			}
		}))
		t.Cleanup(srv.Close)

		start := time.Now()
		got := runTestCheckout(t, srv, backend.RepositoryCheckoutInput{})
		elapsed := time.Since(start)
		if len(got.Files) != fileCount {
			t.Fatalf("got %d files, want %d", len(got.Files), fileCount)
		}
		if blobHits.Load() != 0 {
			t.Fatalf("expected 0 tree/blob calls, got %d", blobHits.Load())
		}
		if elapsed >= time.Second {
			t.Fatalf("tarball checkout of %d files took %s (expected << 3s serial)", fileCount, elapsed)
		}
		t.Logf("tarball 250-file checkout took %s", elapsed)
	})

	t.Run("concurrent fallback beats serial", func(t *testing.T) {
		var inFlight, maxInFlight atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch {
			case r.URL.Path == "/api/v3/repos/acme/widgets/commits/main":
				_, _ = w.Write([]byte("commit-sha"))
			case r.URL.Path == "/api/v3/repos/acme/widgets/tarball/commit-sha":
				http.Error(w, "archive unavailable", http.StatusInternalServerError)
			case r.URL.Path == "/api/v3/repos/acme/widgets/git/trees/commit-sha":
				w.Header().Set("Content-Type", "application/json")
				_ = json.NewEncoder(w).Encode(map[string]any{"sha": "commit-sha", "tree": treeEntries})
			case strings.HasPrefix(r.URL.Path, "/api/v3/repos/acme/widgets/git/blobs/"):
				cur := inFlight.Add(1)
				for {
					prev := maxInFlight.Load()
					if cur <= prev || maxInFlight.CompareAndSwap(prev, cur) {
						break
					}
				}
				time.Sleep(blobLatency)
				inFlight.Add(-1)
				sha := strings.TrimPrefix(r.URL.Path, "/api/v3/repos/acme/widgets/git/blobs/")
				_, _ = w.Write([]byte("payload-" + strings.TrimPrefix(sha, "sha-")))
			default:
				http.NotFound(w, r)
			}
		}))
		t.Cleanup(srv.Close)

		start := time.Now()
		got := runTestCheckout(t, srv, backend.RepositoryCheckoutInput{})
		elapsed := time.Since(start)
		if len(got.Files) != fileCount {
			t.Fatalf("got %d files, want %d", len(got.Files), fileCount)
		}
		if maxInFlight.Load() < 4 || maxInFlight.Load() > checkoutBlobConcurrency {
			t.Fatalf("maxInFlight = %d, want in [4, %d]", maxInFlight.Load(), checkoutBlobConcurrency)
		}
		serialFloor := fileCount * blobLatency
		if elapsed >= serialFloor/2 {
			t.Fatalf("concurrent fallback of %d files took %s (serial >= %s)", fileCount, elapsed, serialFloor)
		}
		t.Logf("concurrent fallback 250-file checkout took %s (maxInFlight=%d, serial floor=%s)", elapsed, maxInFlight.Load(), serialFloor)
	})
}

func TestCheckoutFilesArchiveSecondaryRateLimit403(t *testing.T) {
	t.Run("same-origin 403 secondary rate limit does not fallback and records in requestCache", func(t *testing.T) {
		var archiveHits atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/api/v3/repos/acme/widgets/commits/main":
				_, _ = w.Write([]byte("commit-sha"))
			case "/api/v3/repos/acme/widgets/tarball/commit-sha":
				w.Header().Set("Location", "http://"+r.Host+"/limited.tar.gz")
				w.WriteHeader(http.StatusFound)
			case "/limited.tar.gz":
				archiveHits.Add(1)
				w.WriteHeader(http.StatusForbidden)
				_, _ = w.Write([]byte(`{"message":"You have exceeded a secondary rate limit. Please wait a few minutes before you try again."}`))
			default:
				t.Errorf("unexpected request %s %s after secondary rate limit", r.Method, r.URL.Path)
				http.NotFound(w, r)
			}
		}))
		t.Cleanup(srv.Close)

		b := New()
		conn := &codev1alpha1.Connection{Spec: codev1alpha1.ConnectionSpec{Owner: "acme", BaseURL: srv.URL}}
		cred := backend.Credential{Token: "token"}
		repo := &codev1alpha1.Repository{Spec: codev1alpha1.RepositorySpec{Name: "widgets", DefaultBranch: "main"}}

		_, err := b.CheckoutFiles(context.Background(), conn, cred, repo, backend.RepositoryCheckoutInput{})
		var rateLimited *backend.RateLimitError
		if !errors.As(err, &rateLimited) {
			t.Fatalf("first call expected *backend.RateLimitError, got %T: %v", err, err)
		}
		if archiveHits.Load() != 1 {
			t.Fatalf("archiveHits = %d, want 1", archiveHits.Load())
		}

		// Subsequent API call on the same Backend/host/token is throttled via shared requestCache without hitting the server.
		_, err = b.CheckoutFiles(context.Background(), conn, cred, repo, backend.RepositoryCheckoutInput{})
		if !errors.As(err, &rateLimited) {
			t.Fatalf("second call expected cached *backend.RateLimitError, got %T: %v", err, err)
		}
		if archiveHits.Load() != 1 {
			t.Fatalf("second call should be blocked before reaching archive, archiveHits = %d", archiveHits.Load())
		}
	})

	t.Run("cross-origin 403 secondary rate limit returns RateLimitError without fallback", func(t *testing.T) {
		cdnSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusForbidden)
			_, _ = w.Write([]byte(`{"documentation_url":"https://docs.github.com/rest/overview/resources-in-the-rest-api#secondary-rate-limits"}`))
		}))
		t.Cleanup(cdnSrv.Close)

		apiSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/api/v3/repos/acme/widgets/commits/main":
				_, _ = w.Write([]byte("commit-sha"))
			case "/api/v3/repos/acme/widgets/tarball/commit-sha":
				w.Header().Set("Location", cdnSrv.URL+"/archive.tar.gz")
				w.WriteHeader(http.StatusFound)
			default:
				t.Errorf("unexpected fallback request %s %s", r.Method, r.URL.Path)
				http.NotFound(w, r)
			}
		}))
		t.Cleanup(apiSrv.Close)

		_, err := New().CheckoutFiles(context.Background(),
			&codev1alpha1.Connection{Spec: codev1alpha1.ConnectionSpec{Owner: "acme", BaseURL: apiSrv.URL}},
			backend.Credential{Token: "token"},
			&codev1alpha1.Repository{Spec: codev1alpha1.RepositorySpec{Name: "widgets", DefaultBranch: "main"}},
			backend.RepositoryCheckoutInput{},
		)
		var rateLimited *backend.RateLimitError
		if !errors.As(err, &rateLimited) {
			t.Fatalf("expected *backend.RateLimitError, got %T: %v", err, err)
		}
	})
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

type trackingCloser struct {
	io.Reader
	closed atomic.Bool
}

func (tc *trackingCloser) Close() error {
	tc.closed.Store(true)
	return nil
}

func TestConcurrentThrottleTransportRateLimits(t *testing.T) {
	t.Run("concurrent 429 burst does not amplify backoff and 2xx resets it", func(t *testing.T) {
		var mu sync.Mutex
		now := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
		cache := &requestCache{
			now:    func() time.Time { mu.Lock(); defer mu.Unlock(); return now },
			states: make(map[requestIdentity]*requestState),
		}
		cred := credentialHash("tok")
		const workers = 8
		var arrived atomic.Int32
		release := make(chan struct{})
		var status atomic.Int32
		status.Store(http.StatusTooManyRequests)

		tr := &concurrentThrottleTransport{
			cache:      cache,
			credential: cred,
			base: roundTripFunc(func(r *http.Request) (*http.Response, error) {
				if status.Load() == http.StatusTooManyRequests {
					if arrived.Add(1) == workers {
						close(release)
					}
					<-release
					return &http.Response{
						StatusCode: http.StatusTooManyRequests,
						Header:     http.Header{},
						Body:       io.NopCloser(strings.NewReader("slow down")),
						Request:    r,
					}, nil
				}
				return &http.Response{
					StatusCode: http.StatusOK,
					Header:     http.Header{},
					Body:       io.NopCloser(strings.NewReader("ok")),
					Request:    r,
				}, nil
			}),
		}

		var wg sync.WaitGroup
		errs := make([]error, workers)
		for i := range workers {
			wg.Add(1)
			go func(idx int) {
				defer wg.Done()
				req, _ := http.NewRequestWithContext(context.Background(), http.MethodGet, "https://api.example.test/blob", nil)
				resp, err := tr.RoundTrip(req)
				if resp != nil {
					_ = resp.Body.Close()
				}
				errs[idx] = err
			}(i)
		}
		wg.Wait()

		for i, err := range errs {
			var rl *backend.RateLimitError
			if !errors.As(err, &rl) {
				t.Fatalf("worker %d err = %v, want *backend.RateLimitError", i, err)
			}
		}

		id := requestIdentity{credential: cred, host: "https://api.example.test"}
		s, err := cache.acquire(context.Background(), id)
		if err != nil {
			t.Fatal(err)
		}
		gotBackoff, gotUntil := s.backoff, s.until
		cache.release(s)
		if gotBackoff != time.Minute {
			t.Fatalf("backoff after single concurrent wave = %s, want 1m (must not amplify)", gotBackoff)
		}
		if !gotUntil.Equal(now.Add(time.Minute)) {
			t.Fatalf("until = %s, want %s", gotUntil, now.Add(time.Minute))
		}

		// Advance past throttle window; a 200 OK must reset backoff to 0.
		mu.Lock()
		now = now.Add(2 * time.Minute)
		mu.Unlock()
		status.Store(http.StatusOK)

		req, _ := http.NewRequestWithContext(context.Background(), http.MethodGet, "https://api.example.test/blob", nil)
		resp, err := tr.RoundTrip(req)
		if err != nil {
			t.Fatalf("recovery 200 OK failed: %v", err)
		}
		_ = resp.Body.Close()

		s, err = cache.acquire(context.Background(), id)
		if err != nil {
			t.Fatal(err)
		}
		gotBackoff = s.backoff
		cache.release(s)
		if gotBackoff != 0 {
			t.Fatalf("backoff after 200 OK = %s, want 0", gotBackoff)
		}
	})

	t.Run("canceled context on 429 still records throttle and returns RateLimitError", func(t *testing.T) {
		now := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
		cache := &requestCache{
			now:    func() time.Time { return now },
			states: make(map[requestIdentity]*requestState),
		}
		cred := credentialHash("tok")
		ctx, cancel := context.WithCancel(context.Background())
		body := &trackingCloser{Reader: strings.NewReader("rate limited")}

		tr := &concurrentThrottleTransport{
			cache:      cache,
			credential: cred,
			base: roundTripFunc(func(r *http.Request) (*http.Response, error) {
				// Simulate errgroup canceling sibling context right as 429 arrives.
				cancel()
				h := http.Header{}
				h.Set("Retry-After", "90")
				return &http.Response{
					StatusCode: http.StatusTooManyRequests,
					Header:     h,
					Body:       body,
					Request:    r,
				}, nil
			}),
		}

		req, _ := http.NewRequestWithContext(ctx, http.MethodGet, "https://api.example.test/blob", nil)
		resp, err := tr.RoundTrip(req)
		if resp != nil {
			t.Fatalf("expected nil response on 429, got %+v", resp)
		}
		if !body.closed.Load() {
			t.Fatal("expected 429 response body to be closed")
		}
		var rl *backend.RateLimitError
		if !errors.As(err, &rl) {
			t.Fatalf("err = %T (%v), want *backend.RateLimitError", err, err)
		}
		wantUntil := now.Add(90 * time.Second)
		if !rl.RetryAt.Equal(wantUntil) {
			t.Fatalf("RetryAt = %s, want %s", rl.RetryAt, wantUntil)
		}

		id := requestIdentity{credential: cred, host: "https://api.example.test"}
		s, acqErr := cache.acquire(context.Background(), id)
		if acqErr != nil {
			t.Fatal(acqErr)
		}
		recordedUntil := s.until
		cache.release(s)
		if !recordedUntil.Equal(wantUntil) {
			t.Fatalf("recorded cache until = %s, want %s", recordedUntil, wantUntil)
		}
	})

	t.Run("acquire failure on 429 still closes body and returns RateLimitError", func(t *testing.T) {
		now := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
		cache := &requestCache{
			now:    func() time.Time { return now },
			states: make(map[requestIdentity]*requestState),
		}
		cred := credentialHash("tok")
		body := &trackingCloser{Reader: strings.NewReader("rate limited")}

		tr := &concurrentThrottleTransport{
			cache:      cache,
			credential: cred,
			base: roundTripFunc(func(r *http.Request) (*http.Response, error) {
				// Evict the idle entry and saturate cache capacity so post-flight acquire fails.
				cache.mu.Lock()
				clear(cache.states)
				for i := range maxRequestStates {
					st := &requestState{gate: make(chan struct{}, 1), users: 1, lastUsed: now}
					st.gate <- struct{}{}
					cache.states[requestIdentity{host: fmt.Sprintf("https://busy-%d.test", i)}] = st
				}
				cache.mu.Unlock()
				h := http.Header{}
				h.Set("Retry-After", "45")
				return &http.Response{
					StatusCode: http.StatusTooManyRequests,
					Header:     h,
					Body:       body,
					Request:    r,
				}, nil
			}),
		}

		req, _ := http.NewRequestWithContext(context.Background(), http.MethodGet, "https://api.example.test/blob", nil)
		resp, err := tr.RoundTrip(req)
		if resp != nil {
			t.Fatalf("expected nil response on 429, got %+v", resp)
		}
		if !body.closed.Load() {
			t.Fatal("expected 429 response body to be closed even when cache acquire fails")
		}
		var rl *backend.RateLimitError
		if !errors.As(err, &rl) {
			t.Fatalf("err = %T (%v), want *backend.RateLimitError", err, err)
		}
		wantUntil := now.Add(45 * time.Second)
		if !rl.RetryAt.Equal(wantUntil) {
			t.Fatalf("RetryAt = %s, want %s", rl.RetryAt, wantUntil)
		}
	})
}
