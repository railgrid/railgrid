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

package webtools

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net"
	"net/http"
	"net/url"
	"path"
	"strings"
	"syscall"
	"time"

	"github.com/railgrid/railgrid/pkg/addons/ai/assistant"
	"github.com/railgrid/railgrid/pkg/addons/ai/assistant/tools"
	"github.com/railgrid/railgrid/pkg/addons/apps/workspace"
)

// The model cannot author binary bytes, so these two tools place a file the
// person or the web already has into the working copy: import_attachment
// copies an attachment from the conversation, download_file fetches a
// direct file URL. Both are working-copy writes with create_file's
// approval, commit and sync handling.

// Binary tool names.
const (
	ToolImportAttachment = "import_attachment"
	ToolDownloadFile     = "download_file"
)

const (
	downloadTimeout      = 60 * time.Second
	downloadMaxRedirects = 5
	// attachmentMaxIDBytes bounds an attachment id argument.
	attachmentMaxIDBytes = 128
)

// BinaryOptions is what the binary tools need.
type BinaryOptions struct {
	// Put writes data into the turn's working copy.
	Put func(ctx context.Context, opts workspace.PutOptions) (workspace.MutationResult, error)
	// ConfirmRead checks that the turn read path completely at
	// expectedVersion before an overwrite, and returns the version it
	// observed.
	ConfirmRead func(ctx context.Context, path, expectedVersion string) (string, error)
	// Attachment reads an attachment of the conversation and its bytes.
	Attachment func(ctx context.Context, id string) (assistant.Attachment, []byte, error)
	// Client replaces the guarded download client, for tests.
	Client *http.Client
}

// PlacementResult is a placement's result: the working-copy mutation and
// where its bytes came from.
type PlacementResult struct {
	workspace.MutationResult
	ContentType  string `json:"contentType,omitempty"`
	SHA256       string `json:"sha256"`
	AttachmentID string `json:"attachmentID,omitempty"`
	URL          string `json:"url,omitempty"`
}

// Binary is a Source of import_attachment and download_file.
func Binary(o BinaryOptions) tools.Source {
	return tools.SourceFunc(func(context.Context, tools.TurnInfo) (tools.Set, error) {
		if o.Put == nil || o.ConfirmRead == nil {
			return tools.Set{}, errors.New("binary tools need the working copy")
		}
		client := o.Client
		if client == nil {
			client = downloadClient()
		}
		set := tools.Set{Tools: []tools.Tool{{
			Name: ToolDownloadFile,
			Description: "Download one file from a direct http(s) file URL (up to 25 MiB) into the project workspace at a project-relative path — for binary assets such as images, 3D models (.glb), fonts, or audio. " +
				"The URL must return the file itself: web pages such as marketplace, gallery, or model-listing pages (Sketchfab, TurboSquid, GitHub blob pages, Google Drive previews) are NOT files; find the direct download/raw URL (or ask the user to attach the file) instead. " +
				"Internal addresses are blocked. Fails if the path exists unless overwrite is true. Replacing an existing file requires expectedVersion from a complete read_file result in an earlier response. The file is then committed to git and synced to the development sandbox like any other edit.",
			Schema:   json.RawMessage(fmt.Sprintf(`{"type":"object","properties":{"url":{"type":"string","minLength":1,"maxLength":4096,"description":"Direct http(s) URL of the file itself, not a web page about it."},"path":{"type":"string","minLength":1,"maxLength":%d},"overwrite":{"type":"boolean","description":"Replace an existing file at path; requires expectedVersion from a complete read_file result."},"expectedVersion":{"type":"string","minLength":1,"maxLength":%d,"description":"Required with overwrite=true. Use the version from a complete read_file result shown in an earlier response."},"recoveryOf":{"type":"string","minLength":1,"maxLength":120,"description":"Optional server-issued action reference used only to correlate a retry in the activity feed."}},"required":["url","path"],"additionalProperties":false}`, workspace.MaxProjectPathBytes, workspace.MaxFileVersionBytes)),
			Effect:   assistant.ToolWrite,
			Approval: tools.ApprovalOnRequest,
			Exec: func(ctx context.Context, raw json.RawMessage) (string, error) {
				var args placementArgs
				if err := decodeArgs(raw, &args); err != nil {
					return "", err
				}
				clean, err := workspace.CleanProjectPath(args.Path)
				if err != nil {
					return "", err
				}
				download, err := fetchFile(ctx, client, args.URL, clean)
				if err != nil {
					return "", err
				}
				result, err := o.place(ctx, clean, download.data, args)
				if err != nil {
					return "", err
				}
				sum := sha256.Sum256(download.data)
				result.Operation = ToolDownloadFile
				return encode(PlacementResult{MutationResult: result, ContentType: download.contentType, SHA256: hex.EncodeToString(sum[:]), URL: download.finalURL})
			},
		}}}
		if o.Attachment != nil {
			set.Tools = append(set.Tools, tools.Tool{
				Name: ToolImportAttachment,
				Description: "Copy a file the user attached to this conversation into the project workspace at a project-relative path — the way to add images, 3D models (.glb/.gltf), fonts, audio, archives, or any other binary the user provides. " +
					"Use the attachmentID from the attachment notice. For a Vite app, static assets usually belong under public/ (e.g. public/assets/jeep.glb, served at /assets/jeep.glb). " +
					"Fails if the path exists unless overwrite is true. Replacing an existing file requires expectedVersion from a complete read_file result in an earlier response. The file is then committed to git and synced to the development sandbox like any other edit.",
				Schema:   json.RawMessage(fmt.Sprintf(`{"type":"object","properties":{"attachmentID":{"type":"string","minLength":1,"maxLength":%d},"path":{"type":"string","minLength":1,"maxLength":%d},"overwrite":{"type":"boolean","description":"Replace an existing file at path; requires expectedVersion from a complete read_file result."},"expectedVersion":{"type":"string","minLength":1,"maxLength":%d,"description":"Required with overwrite=true. Use the version from a complete read_file result shown in an earlier response."},"recoveryOf":{"type":"string","minLength":1,"maxLength":120,"description":"Optional server-issued action reference used only to correlate a retry in the activity feed."}},"required":["attachmentID","path"],"additionalProperties":false}`, attachmentMaxIDBytes, workspace.MaxProjectPathBytes, workspace.MaxFileVersionBytes)),
				Effect:   assistant.ToolWrite,
				Approval: tools.ApprovalOnRequest,
				Exec: func(ctx context.Context, raw json.RawMessage) (string, error) {
					var args placementArgs
					if err := decodeArgs(raw, &args); err != nil {
						return "", err
					}
					id := strings.TrimSpace(args.AttachmentID)
					if id == "" {
						return "", errors.New("import_attachment requires attachmentID")
					}
					receipt, data, err := o.Attachment(ctx, id)
					if err != nil {
						return "", fmt.Errorf("read attachment %q: %w", id, err)
					}
					if err := validateAttachment(receipt, data); err != nil {
						return "", err
					}
					result, err := o.place(ctx, args.Path, data, args)
					if err != nil {
						return "", err
					}
					result.Operation = ToolImportAttachment
					return encode(PlacementResult{MutationResult: result, ContentType: receipt.MediaType, SHA256: strings.TrimPrefix(receipt.SHA256, "sha256:"), AttachmentID: receipt.ID})
				},
			})
		}
		return set, nil
	})
}

type placementArgs struct {
	URL             string `json:"url"`
	AttachmentID    string `json:"attachmentID"`
	Path            string `json:"path"`
	Overwrite       bool   `json:"overwrite"`
	ExpectedVersion string `json:"expectedVersion"`
	RecoveryOf      string `json:"recoveryOf"`
}

func decodeArgs(raw json.RawMessage, args *placementArgs) error {
	if err := json.Unmarshal(raw, args); err != nil {
		return fmt.Errorf("arguments: %w", err)
	}
	return nil
}

func encode(v any) (string, error) {
	raw, err := json.Marshal(v)
	if err != nil {
		return "", err
	}
	return string(raw), nil
}

// place writes data create-only, or as an overwrite of the version the
// turn read.
func (o BinaryOptions) place(ctx context.Context, target string, data []byte, args placementArgs) (workspace.MutationResult, error) {
	opts := workspace.PutOptions{Path: target, Data: data, CreateOnly: !args.Overwrite}
	switch {
	case args.Overwrite:
		if strings.TrimSpace(args.ExpectedVersion) == "" {
			return workspace.MutationResult{}, errors.New("overwrite=true requires expectedVersion from a complete read_file result")
		}
		observed, err := o.ConfirmRead(ctx, target, args.ExpectedVersion)
		if err != nil {
			return workspace.MutationResult{}, err
		}
		opts.ExpectedVersion = observed
	case strings.TrimSpace(args.ExpectedVersion) != "":
		return workspace.MutationResult{}, errors.New("expectedVersion is only valid when overwrite=true")
	}
	result, err := o.Put(ctx, opts)
	if err != nil {
		var mutationErr *workspace.MutationError
		if errors.As(err, &mutationErr) && mutationErr.Code == workspace.MutationErrorTargetExists {
			mutationErr.Message = fmt.Sprintf("%s already exists; pass overwrite=true with expectedVersion from a complete read_file result to replace it, or choose another path", mutationErr.Path)
			return workspace.MutationResult{}, mutationErr
		}
		var tooLarge *workspace.FileTooLargeError
		if errors.As(err, &tooLarge) && !tooLarge.Binary {
			return workspace.MutationResult{}, fmt.Errorf("%s is a %d-byte text file; text files in the workspace are limited to %d bytes", tooLarge.Path, tooLarge.Size, tooLarge.Limit)
		}
		return workspace.MutationResult{}, err
	}
	// A whole-file placement has no reviewable diff.
	result.Diff = ""
	return result, nil
}

// validateAttachment checks the bytes against their receipt.
func validateAttachment(receipt assistant.Attachment, data []byte) error {
	if receipt.Size != int64(len(data)) {
		return fmt.Errorf("attachment %q bytes do not match its receipt size", receipt.ID)
	}
	if int64(len(data)) > workspace.MaxBinaryWriteBytes {
		return fmt.Errorf("attachment %q is %d bytes; the limit is %d", receipt.ID, len(data), workspace.MaxBinaryWriteBytes)
	}
	digest := strings.TrimPrefix(strings.ToLower(strings.TrimSpace(receipt.SHA256)), "sha256:")
	sum := sha256.Sum256(data)
	if !strings.EqualFold(hex.EncodeToString(sum[:]), digest) {
		return fmt.Errorf("attachment %q bytes do not match its receipt digest", receipt.ID)
	}
	return nil
}

type downloaded struct {
	data        []byte
	contentType string
	finalURL    string
}

// fetchFile fetches one direct file URL within the bounds.
func fetchFile(ctx context.Context, client *http.Client, rawURL, targetPath string) (downloaded, error) {
	u, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return downloaded{}, errors.New("url must be an absolute http(s) URL")
	}
	if u.User != nil {
		return downloaded{}, errors.New("url must not embed credentials")
	}
	ctx, cancel := context.WithTimeout(ctx, downloadTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return downloaded{}, err
	}
	req.Header.Set("User-Agent", "railgrid-assistant/1 (+https://github.com/railgrid/railgrid)")
	resp, err := client.Do(req)
	if err != nil {
		return downloaded{}, fmt.Errorf("download %s: %w", u.Redacted(), err)
	}
	defer func() { _ = resp.Body.Close() }()
	finalURL := resp.Request.URL.Redacted()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return downloaded{}, fmt.Errorf("download %s: HTTP %d", finalURL, resp.StatusCode)
	}
	if resp.ContentLength > workspace.MaxBinaryWriteBytes {
		return downloaded{}, fmt.Errorf("download %s: file is %d bytes; the limit is %d", finalURL, resp.ContentLength, workspace.MaxBinaryWriteBytes)
	}
	mediaType, _, _ := mime.ParseMediaType(strings.TrimSpace(resp.Header.Get("Content-Type")))
	ext := strings.ToLower(path.Ext(targetPath))
	if (mediaType == "text/html" || mediaType == "application/xhtml+xml") && ext != ".html" && ext != ".htm" {
		return downloaded{}, fmt.Errorf("%s returned a web page (%s), not a file; pages such as marketplace or model listings are not downloads — find the direct file URL or ask the user to attach the file", finalURL, mediaType)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, workspace.MaxBinaryWriteBytes+1))
	if err != nil {
		return downloaded{}, fmt.Errorf("download %s: %w", finalURL, err)
	}
	if len(data) > workspace.MaxBinaryWriteBytes {
		return downloaded{}, fmt.Errorf("download %s: file exceeds the %d-byte limit", finalURL, workspace.MaxBinaryWriteBytes)
	}
	if len(data) == 0 {
		return downloaded{}, fmt.Errorf("download %s: the response was empty", finalURL)
	}
	return downloaded{data: data, contentType: mediaType, finalURL: finalURL}, nil
}

// blockedNetworks are non-public ranges beyond the net.IP predicates:
// carrier-grade NAT (often a cluster's pod or service space), benchmarking,
// "this network", reserved, IPv6 site-local and NAT64.
var blockedNetworks = func() []*net.IPNet {
	var out []*net.IPNet
	for _, cidr := range []string{
		"0.0.0.0/8", "100.64.0.0/10", "192.0.0.0/24", "198.18.0.0/15", "240.0.0.0/4",
		"fec0::/10", "64:ff9b::/96", "64:ff9b:1::/48",
	} {
		_, network, err := net.ParseCIDR(cidr)
		if err != nil {
			panic(err)
		}
		out = append(out, network)
	}
	return out
}()

// nonPublic reports an address a model-supplied URL must never reach:
// link-local (cloud metadata), loopback, private, multicast and reserved.
func nonPublic(ip net.IP) bool {
	if v4 := ip.To4(); v4 != nil {
		ip = v4
	}
	if ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() || ip.IsInterfaceLocalMulticast() ||
		ip.IsMulticast() || ip.IsLoopback() || ip.IsPrivate() || ip.IsUnspecified() {
		return true
	}
	for _, network := range blockedNetworks {
		if network.Contains(ip) {
			return true
		}
	}
	return false
}

// dialGuard runs on the resolved address of every connection, redirects
// included, so DNS cannot smuggle an internal target past a host check.
func dialGuard(_, address string, _ syscall.RawConn) error {
	host, _, err := net.SplitHostPort(address)
	if err != nil {
		return err
	}
	ip := net.ParseIP(host)
	if ip == nil {
		return fmt.Errorf("unparseable dial address %q", host)
	}
	if nonPublic(ip) {
		return fmt.Errorf("refusing to connect to non-public address %s", ip)
	}
	return nil
}

// downloadClient reaches public destinations only, through no proxy (a
// proxy would dial on the model's behalf past the guard).
func downloadClient() *http.Client {
	return &http.Client{
		Timeout: downloadTimeout,
		Transport: &http.Transport{
			Proxy:                 nil,
			DialContext:           (&net.Dialer{Timeout: 10 * time.Second, Control: dialGuard}).DialContext,
			TLSHandshakeTimeout:   10 * time.Second,
			ResponseHeaderTimeout: 30 * time.Second,
		},
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) > downloadMaxRedirects {
				return fmt.Errorf("stopped after %d redirects", downloadMaxRedirects)
			}
			if req.URL.Scheme != "http" && req.URL.Scheme != "https" {
				return fmt.Errorf("redirect to unsupported scheme %q", req.URL.Scheme)
			}
			return nil
		},
	}
}
