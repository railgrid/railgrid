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

package acpinstall

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
)

func buildTestTarGz(t *testing.T, files map[string]string) ([]byte, string) {
	t.Helper()
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	for name, content := range files {
		hdr := &tar.Header{
			Name: name,
			Mode: 0o755,
			Size: int64(len(content)),
		}
		if err := tw.WriteHeader(hdr); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write([]byte(content)); err != nil {
			t.Fatal(err)
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(buf.Bytes())
	return buf.Bytes(), hex.EncodeToString(sum[:])
}

func TestInstallClaudeACPVerifiesChecksumAndExtracts(t *testing.T) {
	data, sum := buildTestTarGz(t, map[string]string{
		"claude-agent-acp": "#!/bin/sh\necho 0.118.1\n",
		"claude":           "#!/bin/sh\necho 2.1.347\n",
	})
	prev := claudeACPAssets["linux/amd64"]
	claudeACPAssets["linux/amd64"] = releaseAsset{filename: "claude-agent-acp-linux-x64.tar.gz", sha256: sum}
	defer func() { claudeACPAssets["linux/amd64"] = prev }()

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write(data)
	}))
	defer srv.Close()

	stateRoot := t.TempDir()
	bin, err := Ensure(context.Background(), Options{
		StateRoot:     stateRoot,
		ClaudeBaseURL: srv.URL,
		Platform:      "linux/amd64",
		HTTPClient:    srv.Client(),
	}, "claude")
	if err != nil {
		t.Fatalf("Ensure: %v", err)
	}
	if !isExecutable(bin) {
		t.Fatalf("expected executable binary at %s", bin)
	}
	if sibling := filepath.Join(filepath.Dir(bin), "claude"); !isExecutable(sibling) {
		t.Fatalf("expected sibling claude binary at %s", sibling)
	}
	if found := FindInstalled(stateRoot, "claude"); found != bin {
		t.Fatalf("FindInstalled = %q, want %q", found, bin)
	}

	// Bad checksum must fail cleanly.
	claudeACPAssets["linux/amd64"] = releaseAsset{filename: "claude-agent-acp-linux-x64.tar.gz", sha256: "0000"}
	if _, err := Ensure(context.Background(), Options{
		StateRoot:     t.TempDir(),
		ClaudeBaseURL: srv.URL,
		Platform:      "linux/amd64",
		HTTPClient:    srv.Client(),
		Force:         true,
	}, "claude"); err == nil {
		t.Fatal("expected checksum mismatch error")
	}

	// Clean temp directory check.
	entries, err := os.ReadDir(filepath.Join(stateRoot, InstallRootDir, "claude-agent-acp"))
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 || entries[0].Name() != ClaudeACPVersion {
		t.Fatalf("unexpected staging leftovers: %+v", entries)
	}
}
