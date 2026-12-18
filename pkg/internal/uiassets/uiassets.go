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

// Package uiassets holds shared HTTP helpers for serving add-on UI bundles
// and digest-pinned sibling assets.
package uiassets

import (
	"bytes"
	"compress/gzip"
	"mime"
	"net/http"
	"path"
	"strconv"
	"strings"
)

// AcceptsGzip reports whether r permits a gzip-encoded response according to
// its Accept-Encoding header(s), honoring case-insensitive tokens and q values.
func AcceptsGzip(r *http.Request) bool {
	for _, header := range r.Header.Values("Accept-Encoding") {
		for _, part := range strings.Split(header, ",") {
			enc, params, hasParams := strings.Cut(strings.TrimSpace(part), ";")
			if !strings.EqualFold(strings.TrimSpace(enc), "gzip") {
				continue
			}
			if !hasParams {
				return true
			}
			allowed := true
			for _, param := range strings.Split(params, ";") {
				k, v, ok := strings.Cut(strings.TrimSpace(param), "=")
				if ok && strings.EqualFold(strings.TrimSpace(k), "q") {
					if q, err := strconv.ParseFloat(strings.TrimSpace(v), 64); err == nil && q <= 0 {
						allowed = false
					}
				}
			}
			if allowed {
				return true
			}
		}
	}
	return false
}

// IsCompressible reports whether a UI asset filename is worth gzip-compressing.
func IsCompressible(name string) bool {
	switch strings.ToLower(path.Ext(name)) {
	case ".js", ".mjs", ".css", ".svg", ".json", ".html", ".txt", ".map", ".bcmap":
		return true
	default:
		return false
	}
}

// ContentType returns the canonical Content-Type for known UI asset extensions,
// falling back to mime.TypeByExtension or "" when unknown so callers can pick
// their own default (for example http.DetectContentType or application/octet-stream).
func ContentType(name string) string {
	switch strings.ToLower(path.Ext(name)) {
	case ".js", ".mjs":
		return "text/javascript; charset=utf-8"
	case ".css":
		return "text/css; charset=utf-8"
	case ".webp":
		return "image/webp"
	case ".png":
		return "image/png"
	case ".jpg", ".jpeg":
		return "image/jpeg"
	case ".svg":
		return "image/svg+xml"
	case ".woff2":
		return "font/woff2"
	case ".woff":
		return "font/woff"
	case ".json":
		return "application/json; charset=utf-8"
	default:
		return mime.TypeByExtension(path.Ext(name))
	}
}

// GzipBytes compresses raw if len(raw) >= minBytes and the compressed output is
// strictly smaller than raw; otherwise it returns nil.
func GzipBytes(raw []byte, minBytes int) []byte {
	if len(raw) < minBytes {
		return nil
	}
	var buf bytes.Buffer
	gw := gzip.NewWriter(&buf)
	if _, err := gw.Write(raw); err != nil {
		return nil
	}
	if err := gw.Close(); err != nil {
		return nil
	}
	if buf.Len() >= len(raw) {
		return nil
	}
	return buf.Bytes()
}
