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

package server

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"time"

	"github.com/railgrid/railgrid/pkg/addons/edges/runner"
	"github.com/railgrid/railgrid/pkg/addons/edges/runner/harness"
)

type replyMediaRoots struct {
	Workdir         string
	AdditionalDirs  []string
	MediaRoots      []string
	MediaFreshRoots []harness.MediaFreshRoot
	TurnStartedAt   time.Time
}

type replyMediaArtifact struct {
	artifact runner.Artifact
	path     string
}

type resolvedMediaRoot struct {
	dir       string
	realDir   string
	workspace bool // enforces .git and IsBlockedHostPath checks
	fresh     bool
	notBefore time.Time
}

func cleanupReplyMediaArtifacts(items []replyMediaArtifact) {
	for _, item := range items {
		if item.path != "" {
			_ = os.Remove(item.path)
		}
	}
}

func prepareMediaRoots(raw replyMediaRoots) []resolvedMediaRoot {
	var out []resolvedMediaRoot
	add := func(dir string, workspace, fresh bool, notBefore time.Time) {
		dir = strings.TrimSpace(dir)
		if dir == "" {
			return
		}
		clean := filepath.Clean(dir)
		realDir, err := filepath.EvalSymlinks(clean)
		if err != nil {
			return
		}
		info, err := os.Stat(realDir)
		if err != nil || !info.IsDir() {
			return
		}
		out = append(out, resolvedMediaRoot{
			dir:       clean,
			realDir:   filepath.Clean(realDir),
			workspace: workspace,
			fresh:     fresh,
			notBefore: notBefore,
		})
	}
	add(raw.Workdir, true, false, time.Time{})
	for _, d := range raw.AdditionalDirs {
		add(d, true, false, time.Time{})
	}
	for _, d := range raw.MediaRoots {
		add(d, false, false, time.Time{})
	}
	for _, fr := range raw.MediaFreshRoots {
		add(fr.Dir, false, true, fr.NotBefore)
	}
	return out
}

// exportReplyMedia exports native ACP OutputImages and local raster images
// referenced by replyText from confined workspace or adapter-owned media roots,
// writes immutable artifacts under cfg.StateDir/artifacts/<attemptID>, and
// appends reply-media.json. Native images are exported first and deduplicated
// against disk-scraped Markdown references by SHA-256. Missing, unsafe,
// invalid, or oversize candidates are skipped without failing the turn.
func exportReplyMedia(cfg Config, attemptID, replyText string, rawRoots replyMediaRoots, nativeImages []harness.OutputImage) []replyMediaArtifact {
	refs := runner.ExtractMarkdownMediaReferences(replyText)
	if len(refs) == 0 && len(nativeImages) == 0 {
		return nil
	}
	roots := prepareMediaRoots(rawRoots)
	var turnNotBefore time.Time
	if !rawRoots.TurnStartedAt.IsZero() {
		turnNotBefore = rawRoots.TurnStartedAt.Add(-2 * time.Second)
	}

	artifactDir := filepath.Join(cfg.StateDir, "artifacts", attemptID)
	perItemLimit := int64(runner.MaxReplyMediaItemBytes)
	if cfg.MaxArtifactSize > 0 && cfg.MaxArtifactSize < perItemLimit {
		perItemLimit = cfg.MaxArtifactSize
	}
	var totalBytes int64
	var exported []replyMediaArtifact
	var manifestItems []runner.ReplyMediaItem
	byCanonical := map[string]int{} // canonical path -> index in manifestItems
	byDigest := map[string]int{}    // sha256 digest -> index in manifestItems
	createdDir := false

	for _, img := range nativeImages {
		if len(img.Data) == 0 || int64(len(img.Data)) > perItemLimit {
			continue
		}
		detectedMIME := detectRasterImageMIME(img.Data)
		if detectedMIME == "" {
			continue
		}
		if len(manifestItems) >= runner.MaxReplyMediaItems || totalBytes+int64(len(img.Data)) > runner.MaxReplyMediaTotalBytes {
			continue
		}
		sum := sha256.Sum256(img.Data)
		digest := "sha256:" + hex.EncodeToString(sum[:])
		if _, exists := byDigest[digest]; exists {
			continue
		}
		if !createdDir {
			if err := os.MkdirAll(artifactDir, 0o700); err != nil {
				log.Printf("attempt %s: reply media dir unavailable: %v", attemptID, err)
				return nil
			}
			createdDir = true
		}
		name := fmt.Sprintf("reply-media-%d", len(manifestItems)+1)
		safeFilename := sanitizeNativeImageFilename(img.Filename, name+rasterExtForMIME(detectedMIME))
		item, err := writeReplyMediaFile(artifactDir, name, detectedMIME, img.Data, digest)
		if err != nil {
			log.Printf("attempt %s: native reply media write failed for %q: %v", attemptID, safeFilename, err)
			continue
		}
		totalBytes += int64(len(img.Data))
		idx := len(manifestItems)
		byDigest[digest] = idx
		exported = append(exported, item)
		manifestItems = append(manifestItems, runner.ReplyMediaItem{
			ArtifactID: item.artifact.ID,
			Filename:   safeFilename,
			MediaType:  detectedMIME,
			Digest:     item.artifact.Digest,
			Size:       item.artifact.Length,
			Inline:     true,
		})
	}

	for _, ref := range refs {
		if len(roots) == 0 {
			break
		}
		rawDest := ref.Dest
		if !runner.IsLocalMarkdownImageDestination(rawDest) {
			continue
		}
		candidates := mediaPathCandidates(rawDest)
		if len(candidates) == 0 {
			continue
		}
		requireFresh := !ref.IsImage

		var (
			foundKey  string
			foundName string
			foundData []byte
			foundMIME string
		)
		for _, cand := range candidates {
			if requireFresh && !hasRasterImageExtension(cand) {
				continue
			}
			key, name, data, mimeType, ok := readConfinedReplyImage(cand, roots, perItemLimit, requireFresh, turnNotBefore)
			if ok {
				foundKey, foundName, foundData, foundMIME = key, name, data, mimeType
				break
			}
		}
		if foundKey == "" {
			continue
		}
		sum := sha256.Sum256(foundData)
		digest := "sha256:" + hex.EncodeToString(sum[:])
		if idx, exists := byCanonical[foundKey]; exists {
			if !slices.Contains(manifestItems[idx].Sources, rawDest) {
				manifestItems[idx].Sources = append(manifestItems[idx].Sources, rawDest)
			}
			continue
		}
		if idx, exists := byDigest[digest]; exists {
			if !slices.Contains(manifestItems[idx].Sources, rawDest) {
				manifestItems[idx].Sources = append(manifestItems[idx].Sources, rawDest)
			}
			manifestItems[idx].Inline = false
			byCanonical[foundKey] = idx
			continue
		}
		if len(manifestItems) >= runner.MaxReplyMediaItems {
			continue
		}
		if totalBytes+int64(len(foundData)) > runner.MaxReplyMediaTotalBytes {
			continue
		}
		if !createdDir {
			if err := os.MkdirAll(artifactDir, 0o700); err != nil {
				log.Printf("attempt %s: reply media dir unavailable: %v", attemptID, err)
				return nil
			}
			createdDir = true
		}
		name := fmt.Sprintf("reply-media-%d", len(manifestItems)+1)
		item, err := writeReplyMediaFile(artifactDir, name, foundMIME, foundData, digest)
		if err != nil {
			log.Printf("attempt %s: reply media write failed for %q: %v", attemptID, rawDest, err)
			continue
		}
		totalBytes += int64(len(foundData))
		idx := len(manifestItems)
		byCanonical[foundKey] = idx
		byDigest[digest] = idx
		exported = append(exported, item)
		manifestItems = append(manifestItems, runner.ReplyMediaItem{
			ArtifactID: item.artifact.ID,
			Filename:   foundName,
			MediaType:  foundMIME,
			Digest:     item.artifact.Digest,
			Size:       item.artifact.Length,
			Sources:    []string{rawDest},
		})
	}

	if len(manifestItems) == 0 {
		cleanupReplyMediaArtifacts(exported)
		return nil
	}
	manifest := runner.ReplyMediaManifest{
		Version: runner.ReplyMediaManifestVersion,
		Items:   manifestItems,
	}
	manifestBytes, err := json.Marshal(manifest)
	if err != nil {
		cleanupReplyMediaArtifacts(exported)
		return nil
	}
	manifestLimit := int64(runner.MaxReplyMediaManifestBytes)
	if cfg.MaxArtifactSize > 0 && cfg.MaxArtifactSize < manifestLimit {
		manifestLimit = cfg.MaxArtifactSize
	}
	if int64(len(manifestBytes)) > manifestLimit {
		cleanupReplyMediaArtifacts(exported)
		return nil
	}
	manifestArt, err := writeReplyMediaFile(artifactDir, runner.ReplyMediaManifestName, "application/json", manifestBytes, "")
	if err != nil {
		log.Printf("attempt %s: reply media manifest write failed: %v", attemptID, err)
		cleanupReplyMediaArtifacts(exported)
		return nil
	}
	exported = append(exported, manifestArt)
	return exported
}

func mediaPathCandidates(rawDest string) []string {
	trimmed := strings.TrimSpace(rawDest)
	if trimmed == "" {
		return nil
	}
	if strings.HasPrefix(strings.ToLower(trimmed), "file:") {
		u, err := url.Parse(trimmed)
		if err != nil || !strings.EqualFold(u.Scheme, "file") {
			return nil
		}
		if u.Host != "" && !strings.EqualFold(u.Host, "localhost") {
			return nil
		}
		p := u.Path
		if p == "" {
			return nil
		}
		if runtime.GOOS == "windows" && len(p) >= 3 && p[0] == '/' && isASCIIAlpha(p[1]) && p[2] == ':' {
			p = p[1:]
		}
		out := []string{filepath.FromSlash(p)}
		if unescaped, err := url.PathUnescape(u.RawPath); err == nil && unescaped != "" && unescaped != u.Path {
			alt := unescaped
			if runtime.GOOS == "windows" && len(alt) >= 3 && alt[0] == '/' && isASCIIAlpha(alt[1]) && alt[2] == ':' {
				alt = alt[1:]
			}
			out = append(out, filepath.FromSlash(alt))
		}
		return out
	}
	out := []string{filepath.FromSlash(trimmed)}
	if unescaped, err := url.PathUnescape(trimmed); err == nil && unescaped != "" && unescaped != trimmed {
		out = append(out, filepath.FromSlash(unescaped))
	}
	return out
}

func hasRasterImageExtension(path string) bool {
	switch strings.ToLower(filepath.Ext(path)) {
	case ".png", ".jpg", ".jpeg", ".webp":
		return true
	default:
		return false
	}
}

func readConfinedReplyImage(candidate string, roots []resolvedMediaRoot, maxBytes int64, requireFresh bool, turnNotBefore time.Time) (key, filename string, data []byte, mediaType string, ok bool) {
	if candidate == "" || strings.ContainsRune(candidate, 0) {
		return "", "", nil, "", false
	}
	isAbs := filepath.IsAbs(candidate)
	if isAbs {
		cleanCand := filepath.Clean(candidate)
		for _, root := range roots {
			rel, match := relativeWithinRoot(cleanCand, root)
			if !match {
				continue
			}
			if key, name, data, mt, ok := openAndReadRootImage(root, rel, maxBytes, requireFresh, turnNotBefore); ok {
				return key, name, data, mt, true
			}
		}
		return "", "", nil, "", false
	}
	// Relative paths are resolved against workspace and session MediaRoots only,
	// never against MediaFreshRoots.
	for _, root := range roots {
		if root.fresh {
			continue
		}
		cleanRel := filepath.Clean(candidate)
		if cleanRel == "." || cleanRel == ".." || strings.HasPrefix(cleanRel, ".."+string(filepath.Separator)) || filepath.IsAbs(cleanRel) {
			return "", "", nil, "", false
		}
		if key, name, data, mt, ok := openAndReadRootImage(root, cleanRel, maxBytes, requireFresh, turnNotBefore); ok {
			return key, name, data, mt, true
		}
	}
	return "", "", nil, "", false
}

func relativeWithinRoot(cleanAbs string, root resolvedMediaRoot) (string, bool) {
	for _, base := range []string{root.dir, root.realDir} {
		rel, err := filepath.Rel(base, cleanAbs)
		if err != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) || filepath.IsAbs(rel) {
			continue
		}
		return rel, true
	}
	return "", false
}

func openAndReadRootImage(root resolvedMediaRoot, rel string, maxBytes int64, requireFresh bool, turnNotBefore time.Time) (key, filename string, data []byte, mediaType string, ok bool) {
	slashRel := filepath.ToSlash(rel)
	if slashRel == "" || slashRel == "." || slashRel == ".." || strings.HasPrefix(slashRel, "../") || strings.Contains(slashRel, "/../") {
		return "", "", nil, "", false
	}
	if root.workspace && isGitInternalRelPath(slashRel) {
		return "", "", nil, "", false
	}
	parts := strings.Split(filepath.FromSlash(slashRel), string(filepath.Separator))
	current := root.realDir
	for i, part := range parts {
		if part == "" || part == "." || part == ".." {
			return "", "", nil, "", false
		}
		current = filepath.Join(current, part)
		info, err := os.Lstat(current)
		if err != nil {
			return "", "", nil, "", false
		}
		if info.Mode()&os.ModeSymlink != 0 {
			return "", "", nil, "", false
		}
		if i < len(parts)-1 && !info.IsDir() {
			return "", "", nil, "", false
		}
	}
	if root.workspace && IsBlockedHostPath(current) {
		return "", "", nil, "", false
	}

	f, info, err := openConfinedRegularFile(root.realDir, current)
	if err != nil {
		return "", "", nil, "", false
	}
	defer func() { _ = f.Close() }()

	if info.Size() <= 0 || info.Size() > maxBytes {
		return "", "", nil, "", false
	}
	if root.fresh && info.ModTime().Compare(root.notBefore) < 0 {
		return "", "", nil, "", false
	}
	if requireFresh && (turnNotBefore.IsZero() || info.ModTime().Compare(turnNotBefore) < 0) {
		return "", "", nil, "", false
	}
	buf, err := io.ReadAll(io.LimitReader(f, maxBytes+1))
	if err != nil || len(buf) == 0 || int64(len(buf)) > maxBytes {
		return "", "", nil, "", false
	}
	detected := detectRasterImageMIME(buf)
	if detected == "" {
		return "", "", nil, "", false
	}
	return filepath.Clean(current), filepath.Base(current), buf, detected, true
}

// detectRasterImageMIME intentionally accepts only PNG, JPEG, and WebP magic
// bytes (excluding GIF/SVG/BMP accepted by http.DetectContentType) without
// coupling edges/runner/server to ai/assistant/attachments.
func detectRasterImageMIME(data []byte) string {
	switch {
	case bytes.HasPrefix(data, []byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n'}):
		return "image/png"
	case len(data) >= 3 && data[0] == 0xff && data[1] == 0xd8 && data[2] == 0xff:
		return "image/jpeg"
	case len(data) >= 12 && string(data[:4]) == "RIFF" && string(data[8:12]) == "WEBP":
		return "image/webp"
	default:
		return ""
	}
}

func rasterExtForMIME(mimeType string) string {
	switch mimeType {
	case "image/png":
		return ".png"
	case "image/jpeg":
		return ".jpg"
	case "image/webp":
		return ".webp"
	default:
		return ".bin"
	}
}

func writeReplyMediaFile(artifactDir, name, mediaType string, data []byte, digest string) (replyMediaArtifact, error) {
	artifactID := newArtifactID(name)
	dest := filepath.Join(artifactDir, artifactID+".bin")
	tmp, err := os.CreateTemp(artifactDir, ".reply-media-*.tmp")
	if err != nil {
		return replyMediaArtifact{}, err
	}
	tmpName := tmp.Name()
	cleanupTmp := true
	defer func() {
		if cleanupTmp {
			_ = tmp.Close()
			_ = os.Remove(tmpName)
		}
	}()
	if digest == "" {
		sum := sha256.Sum256(data)
		digest = "sha256:" + hex.EncodeToString(sum[:])
	}
	if _, err := tmp.Write(data); err != nil {
		return replyMediaArtifact{}, err
	}
	if err := tmp.Sync(); err != nil {
		return replyMediaArtifact{}, err
	}
	if err := tmp.Close(); err != nil {
		return replyMediaArtifact{}, err
	}
	if err := os.Rename(tmpName, dest); err != nil {
		return replyMediaArtifact{}, err
	}
	cleanupTmp = false
	artifact := runner.Artifact{
		ID:        artifactID,
		Name:      name,
		Digest:    digest,
		Length:    int64(len(data)),
		MediaType: mediaType,
		CreatedAt: eventNow(),
	}
	return replyMediaArtifact{artifact: artifact, path: dest}, nil
}

func sanitizeNativeImageFilename(raw, fallback string) string {
	s := strings.ReplaceAll(strings.TrimSpace(raw), "\\", "/")
	s = filepath.Base(s)
	var b strings.Builder
	b.Grow(len(s))
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c < 0x20 || c == 0x7f {
			continue
		}
		b.WriteByte(c)
	}
	s = strings.TrimSpace(b.String())
	if s == "" || s == "." || s == ".." || s == string(filepath.Separator) {
		return fallback
	}
	if len(s) > 128 {
		ext := filepath.Ext(s)
		if len(ext) > 16 {
			ext = ""
		}
		base := strings.TrimSpace(strings.TrimSuffix(s, ext))
		maxBase := 128 - len(ext)
		if len(base) > maxBase {
			// Truncate at a UTF-8 rune boundary.
			for maxBase > 0 && (base[maxBase]&0xc0) == 0x80 {
				maxBase--
			}
			base = base[:maxBase]
		}
		s = base + ext
		if s == "" || s == "." || s == ".." {
			return fallback
		}
	}
	return s
}
