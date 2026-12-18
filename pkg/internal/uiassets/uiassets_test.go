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

package uiassets

import (
	"bytes"
	"compress/gzip"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestAcceptsGzip(t *testing.T) {
	cases := []struct {
		name    string
		headers []string
		want    bool
	}{
		{name: "absent", want: false},
		{name: "plain gzip", headers: []string{"gzip"}, want: true},
		{name: "case insensitive", headers: []string{"br, GZIP"}, want: true},
		{name: "q=0", headers: []string{"gzip;q=0"}, want: false},
		{name: "q=0.0000", headers: []string{"gzip;q=0.0000"}, want: false},
		{name: "uppercase Q=0", headers: []string{"gzip;Q=0"}, want: false},
		{name: "params with positive q", headers: []string{"gzip;level=5;q=0.8"}, want: true},
		{name: "multi header", headers: []string{"deflate", "br;q=1, gzip;level=5;q=0.8"}, want: true},
		{name: "only br and deflate", headers: []string{"br, deflate"}, want: false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, "http://example.invalid/main.js", nil)
			for _, h := range tc.headers {
				req.Header.Add("Accept-Encoding", h)
			}
			if got := AcceptsGzip(req); got != tc.want {
				t.Fatalf("AcceptsGzip(%v) = %v, want %v", tc.headers, got, tc.want)
			}
		})
	}
}

func TestIsCompressible(t *testing.T) {
	for _, name := range []string{"a.js", "a.MJS", "a.css", "a.svg", "a.json", "a.html", "a.txt", "a.map"} {
		if !IsCompressible(name) {
			t.Errorf("IsCompressible(%q) = false, want true", name)
		}
	}
	for _, name := range []string{"a.woff2", "a.webp", "a.png", "a.bin"} {
		if IsCompressible(name) {
			t.Errorf("IsCompressible(%q) = true, want false", name)
		}
	}
}

func TestContentType(t *testing.T) {
	cases := map[string]string{
		"main.js":         "text/javascript; charset=utf-8",
		"chunk.MJS":       "text/javascript; charset=utf-8",
		"app.css":         "text/css; charset=utf-8",
		"icon.svg":        "image/svg+xml",
		"m.json":          "application/json; charset=utf-8",
		"pic.webp":        "image/webp",
		"pic.png":         "image/png",
		"pic.jpg":         "image/jpeg",
		"pic.jpeg":        "image/jpeg",
		"f.woff2":         "font/woff2",
		"f.woff":          "font/woff",
		"x.unknownext123": "",
	}
	for name, want := range cases {
		if got := ContentType(name); got != want {
			t.Errorf("ContentType(%q) = %q, want %q", name, got, want)
		}
	}
}

func TestGzipBytes(t *testing.T) {
	raw := []byte(strings.Repeat("export const value = 123456;\n", 40))
	if gz := GzipBytes(raw, len(raw)+1); gz != nil {
		t.Fatalf("expected nil below minBytes, got %d bytes", len(gz))
	}
	if gz := GzipBytes([]byte("tiny"), 0); gz != nil {
		t.Fatalf("expected nil for incompressible tiny payload, got %d bytes", len(gz))
	}
	gz := GzipBytes(raw, MinGzipBytes)
	if len(gz) == 0 || len(gz) >= len(raw) {
		t.Fatalf("expected compressed output strictly smaller than %d, got %d", len(raw), len(gz))
	}
	zr, err := gzip.NewReader(bytes.NewReader(gz))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = zr.Close() }()
	got, err := io.ReadAll(zr)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, raw) {
		t.Fatalf("round-trip mismatch: got %d bytes, want %d", len(got), len(raw))
	}
}
