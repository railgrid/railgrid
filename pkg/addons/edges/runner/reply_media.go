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

package runner

import (
	"regexp"
	"strings"
)

const (
	// ReplyMediaCapability advertises that this runner exports local raster
	// images referenced in a conversational turn's final reply as immutable
	// attempt artifacts alongside reply-media.json.
	ReplyMediaCapability = "reply-media-v1"

	// ReplyMediaManifestName is the artifact name listing exported reply images.
	ReplyMediaManifestName = "reply-media.json"

	// ReplyMediaManifestVersion is the wire schema version for ReplyMediaManifest.
	ReplyMediaManifestVersion = 1

	// MaxReplyMediaItems caps the distinct images exported from one reply.
	MaxReplyMediaItems = 8

	// MaxReplyMediaItemBytes caps each exported image (matching attachments.MaxImageBytes).
	MaxReplyMediaItemBytes = 8 << 20

	// MaxReplyMediaTotalBytes caps combined image bytes per reply (matching attachments.ImageMaxBytesPerTurn).
	MaxReplyMediaTotalBytes = 20 << 20

	// MaxReplyMediaManifestBytes caps the JSON manifest artifact size.
	MaxReplyMediaManifestBytes = 256 << 10

	// MaxReplyMediaMarkdownBytes bounds the reply Markdown scanned for local
	// image references so oversized replies cannot stall runner completion.
	MaxReplyMediaMarkdownBytes = 512 << 10
)

// ReplyMediaManifest describes raster images exported from a conversational
// turn's final Markdown reply.
type ReplyMediaManifest struct {
	Version int              `json:"version"`
	Items   []ReplyMediaItem `json:"items"`
}

// ReplyMediaItem describes one exported image artifact and the exact raw
// Markdown destinations in the reply that resolved to it.
type ReplyMediaItem struct {
	ArtifactID string   `json:"artifactID"`
	Filename   string   `json:"filename"`
	MediaType  string   `json:"mediaType"`
	Digest     string   `json:"digest"`
	Size       int64    `json:"size"`
	Sources    []string `json:"sources"`
}

var uriSchemePattern = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9+.-]*:`)

// IsLocalMarkdownImageDestination reports whether dest points to a local file
// path (relative, absolute, Windows drive path, or file:// URI) rather than a
// web URL, fragment, data/blob URI, or railgrid-attachment URI.
func IsLocalMarkdownImageDestination(dest string) bool {
	trimmed := strings.TrimSpace(dest)
	if trimmed == "" || strings.HasPrefix(trimmed, "#") || strings.HasPrefix(trimmed, "//") {
		return false
	}
	lower := strings.ToLower(trimmed)
	if strings.HasPrefix(lower, "file:") {
		return true
	}
	if len(trimmed) >= 3 &&
		((trimmed[0] >= 'a' && trimmed[0] <= 'z') || (trimmed[0] >= 'A' && trimmed[0] <= 'Z')) &&
		trimmed[1] == ':' && (trimmed[2] == '\\' || trimmed[2] == '/') {
		return true
	}
	if uriSchemePattern.MatchString(trimmed) {
		return false
	}
	return true
}

// markdownDestSpan records one replaceable image destination in Markdown source.
type markdownDestSpan struct {
	destStart int
	destEnd   int
	angle     bool // true when source wrapped destination in <...>
	dest      string
	refLabel  string // non-empty for reference-style images
	isDef     bool   // true when this span is a [label]: dest definition line
}

// ExtractMarkdownImageDestinations returns unique raw image destinations in
// first-seen order from Markdown outside fenced code blocks, inline code spans,
// and escaped \![ markers. Both inline and referenced definitions are returned.
func ExtractMarkdownImageDestinations(markdown string) []string {
	if len(markdown) > MaxReplyMediaMarkdownBytes || !strings.Contains(markdown, "![") {
		return nil
	}
	defs := parseMarkdownLinkDefinitions(markdown)
	spans := scanMarkdownImages(markdown, defs)
	var out []string
	seen := map[string]struct{}{}
	for _, sp := range spans {
		if sp.dest == "" {
			continue
		}
		if _, dup := seen[sp.dest]; dup {
			continue
		}
		seen[sp.dest] = struct{}{}
		out = append(out, sp.dest)
	}
	return out
}

// RewriteMarkdownImageDestinations replaces matched image destinations (and
// reference definitions actually used by an image) outside fenced code blocks
// and inline code spans, preserving alt text, titles, and surrounding prose.
func RewriteMarkdownImageDestinations(markdown string, replacements map[string]string) string {
	if len(replacements) == 0 || len(markdown) > MaxReplyMediaMarkdownBytes || !strings.Contains(markdown, "![") {
		return markdown
	}
	defs := parseMarkdownLinkDefinitions(markdown)
	imgSpans := scanMarkdownImages(markdown, defs)

	var edits []markdownDestSpan
	usedDefLabels := map[string]struct{}{}
	for _, sp := range imgSpans {
		repl, ok := replacements[sp.dest]
		if !ok || repl == "" {
			continue
		}
		if sp.isDef {
			// Rewrite the definition line instead of the inline reference marker.
			if _, already := usedDefLabels[sp.refLabel]; already {
				continue
			}
			usedDefLabels[sp.refLabel] = struct{}{}
			edits = append(edits, sp)
		} else {
			edits = append(edits, sp)
		}
	}
	if len(edits) == 0 {
		return markdown
	}
	// Apply edits in ascending byte order (non-overlapping by construction).
	// Sort defensively in case reference definitions appear before/after images.
	sortDestSpans(edits)
	var b strings.Builder
	b.Grow(len(markdown))
	pos := 0
	for _, ed := range edits {
		if ed.destStart < pos || ed.destEnd > len(markdown) || ed.destStart > ed.destEnd {
			continue
		}
		repl := replacements[ed.dest]
		b.WriteString(markdown[pos:ed.destStart])
		if ed.angle && !strings.ContainsAny(repl, " \t\r\n<>()") {
			b.WriteString(repl)
		} else if ed.angle {
			b.WriteByte('<')
			b.WriteString(repl)
			b.WriteByte('>')
		} else {
			b.WriteString(repl)
		}
		pos = ed.destEnd
	}
	b.WriteString(markdown[pos:])
	return b.String()
}

func sortDestSpans(spans []markdownDestSpan) {
	for i := 1; i < len(spans); i++ {
		cur := spans[i]
		j := i - 1
		for j >= 0 && spans[j].destStart > cur.destStart {
			spans[j+1] = spans[j]
			j--
		}
		spans[j+1] = cur
	}
}

func normalizeRefLabel(label string) string {
	fields := strings.Fields(label)
	return strings.ToLower(strings.Join(fields, " "))
}

// parseMarkdownLinkDefinitions collects [label]: dest definitions outside
// fenced code blocks. First definition wins per CommonMark.
func parseMarkdownLinkDefinitions(src string) map[string]markdownDestSpan {
	defs := map[string]markdownDestSpan{}
	n := len(src)
	pos := 0
	inFence := false
	fenceChar := byte(0)
	fenceLen := 0

	for pos < n {
		lineStart := pos
		lineEnd := strings.IndexByte(src[pos:], '\n')
		nextPos := n
		if lineEnd >= 0 {
			lineEnd += pos
			nextPos = lineEnd + 1
		} else {
			lineEnd = n
		}
		line := src[lineStart:lineEnd]
		if lineEnd > lineStart && src[lineEnd-1] == '\r' {
			line = src[lineStart : lineEnd-1]
		}
		if fc, fl, ok := matchFenceOpen(line); !inFence && ok {
			inFence = true
			fenceChar = fc
			fenceLen = fl
			pos = nextPos
			continue
		} else if inFence && matchFenceClose(line, fenceChar, fenceLen) {
			inFence = false
			pos = nextPos
			continue
		}
		if inFence {
			pos = nextPos
			continue
		}
		// Skip up to 3 leading spaces.
		i := 0
		for i < len(line) && i < 3 && line[i] == ' ' {
			i++
		}
		if i < len(line) && line[i] == '[' {
			labelEnd := findClosingBracket(line, i)
			if labelEnd > i+1 && labelEnd+1 < len(line) && line[labelEnd+1] == ':' {
				rawLabel := line[i+1 : labelEnd]
				norm := normalizeRefLabel(rawLabel)
				if norm != "" {
					if _, exists := defs[norm]; !exists {
						restStart := lineStart + labelEnd + 2
						// Skip spaces/tabs and optional single newline before destination.
						j := restStart
						for j < n && (src[j] == ' ' || src[j] == '\t') {
							j++
						}
						if j < n && src[j] == '\r' {
							j++
						}
						if j < n && src[j] == '\n' {
							j++
							for j < n && (src[j] == ' ' || src[j] == '\t') {
								j++
							}
						}
						if dStart, dEnd, angle, dest, ok := parseDestination(src, j, true); ok {
							defs[norm] = markdownDestSpan{
								destStart: dStart,
								destEnd:   dEnd,
								angle:     angle,
								dest:      dest,
								refLabel:  norm,
								isDef:     true,
							}
						}
					}
				}
			}
		}
		pos = nextPos
	}
	return defs
}

// matchBrackets computes matching '[' -> ']' pairs in a single linear pass
// outside fenced code blocks, backslash escapes, and inline code spans.
func matchBrackets(src string) map[int]int {
	matches := map[int]int{}
	var stack []int
	failedBackticks := map[int]bool{}
	n := len(src)
	pos := 0
	inFence := false
	fenceChar := byte(0)
	fenceLen := 0

	for pos < n {
		if pos == 0 || src[pos-1] == '\n' {
			lineEnd := strings.IndexByte(src[pos:], '\n')
			if lineEnd < 0 {
				lineEnd = n
			} else {
				lineEnd += pos
			}
			line := src[pos:lineEnd]
			if len(line) > 0 && line[len(line)-1] == '\r' {
				line = line[:len(line)-1]
			}
			if !inFence {
				if fc, fl, ok := matchFenceOpen(line); ok {
					inFence = true
					fenceChar = fc
					fenceLen = fl
					pos = lineEnd
					if pos < n {
						pos++
					}
					continue
				}
			} else {
				if matchFenceClose(line, fenceChar, fenceLen) {
					inFence = false
				}
				pos = lineEnd
				if pos < n {
					pos++
				}
				continue
			}
		}
		if inFence {
			pos++
			continue
		}
		if src[pos] == '\\' && pos+1 < n {
			pos += 2
			continue
		}
		if src[pos] == '`' {
			tickEnd := pos
			for tickEnd < n && src[tickEnd] == '`' {
				tickEnd++
			}
			tickLen := tickEnd - pos
			if !failedBackticks[tickLen] {
				if closePos := findMatchingBackticks(src, tickEnd, tickLen); closePos >= 0 {
					pos = closePos + tickLen
					continue
				}
				failedBackticks[tickLen] = true
			}
			pos = tickEnd
			continue
		}
		switch src[pos] {
		case '[':
			stack = append(stack, pos)
		case ']':
			if len(stack) > 0 {
				openPos := stack[len(stack)-1]
				stack = stack[:len(stack)-1]
				matches[openPos] = pos
			}
		}
		pos++
	}
	return matches
}

// scanMarkdownImages finds all inline and reference-style image destinations
// outside fenced code blocks, inline code spans, and escaped \![ sequences.
func scanMarkdownImages(src string, defs map[string]markdownDestSpan) []markdownDestSpan {
	var spans []markdownDestSpan
	bracketMatches := matchBrackets(src)
	failedBackticks := map[int]bool{}
	var failedTitleClose [256]bool
	n := len(src)
	pos := 0
	inFence := false
	fenceChar := byte(0)
	fenceLen := 0

	for pos < n {
		// Check fence open/close at start of line.
		if pos == 0 || src[pos-1] == '\n' {
			lineEnd := strings.IndexByte(src[pos:], '\n')
			if lineEnd < 0 {
				lineEnd = n
			} else {
				lineEnd += pos
			}
			line := src[pos:lineEnd]
			if len(line) > 0 && line[len(line)-1] == '\r' {
				line = line[:len(line)-1]
			}
			if !inFence {
				if fc, fl, ok := matchFenceOpen(line); ok {
					inFence = true
					fenceChar = fc
					fenceLen = fl
					pos = lineEnd
					if pos < n {
						pos++
					}
					continue
				}
			} else {
				if matchFenceClose(line, fenceChar, fenceLen) {
					inFence = false
				}
				pos = lineEnd
				if pos < n {
					pos++
				}
				continue
			}
		}
		if inFence {
			pos++
			continue
		}
		// Skip backslash escapes (e.g. \![alt](path) or \`...).
		if src[pos] == '\\' && pos+1 < n {
			pos += 2
			continue
		}
		// Skip inline code spans (matching backtick runs).
		if src[pos] == '`' {
			tickEnd := pos
			for tickEnd < n && src[tickEnd] == '`' {
				tickEnd++
			}
			tickLen := tickEnd - pos
			if !failedBackticks[tickLen] {
				if closePos := findMatchingBackticks(src, tickEnd, tickLen); closePos >= 0 {
					pos = closePos + tickLen
					continue
				}
				failedBackticks[tickLen] = true
			}
			pos = tickEnd
			continue
		}
		if src[pos] == '!' && pos+1 < n && src[pos+1] == '[' {
			altEnd, ok := bracketMatches[pos+1]
			if !ok {
				pos += 2
				continue
			}
			after := altEnd + 1
			// Inline image: ![alt](...)
			if after < n && src[after] == '(' {
				dStart, dEnd, parenEnd, angle, dest, ok := parseInlineImageParen(src, after, &failedTitleClose)
				if ok {
					spans = append(spans, markdownDestSpan{
						destStart: dStart,
						destEnd:   dEnd,
						angle:     angle,
						dest:      dest,
					})
					pos = parenEnd
					continue
				}
			}
			// Reference image: ![alt][label] or ![alt][] or shortcut ![alt].
			altText := src[pos+2 : altEnd]
			if after < n && src[after] == '[' {
				if refEnd, ok := bracketMatches[after]; ok {
					label := src[after+1 : refEnd]
					if strings.TrimSpace(label) == "" {
						label = altText
					}
					if def, ok := defs[normalizeRefLabel(label)]; ok {
						spans = append(spans, def)
						pos = refEnd + 1
						continue
					}
				}
			} else if def, ok := defs[normalizeRefLabel(altText)]; ok {
				spans = append(spans, def)
				pos = after
				continue
			}
			pos = after
			continue
		}
		pos++
	}
	return spans
}

func matchFenceOpen(line string) (byte, int, bool) {
	i := 0
	for i < len(line) && i < 3 && line[i] == ' ' {
		i++
	}
	if i >= len(line) || (line[i] != '`' && line[i] != '~') {
		return 0, 0, false
	}
	ch := line[i]
	j := i
	for j < len(line) && line[j] == ch {
		j++
	}
	count := j - i
	if count < 3 {
		return 0, 0, false
	}
	// Backtick info strings may not contain backticks per CommonMark.
	if ch == '`' && strings.IndexByte(line[j:], '`') >= 0 {
		return 0, 0, false
	}
	return ch, count, true
}

func matchFenceClose(line string, ch byte, minLen int) bool {
	i := 0
	for i < len(line) && i < 3 && line[i] == ' ' {
		i++
	}
	j := i
	for j < len(line) && line[j] == ch {
		j++
	}
	if j-i < minLen {
		return false
	}
	for j < len(line) {
		if line[j] != ' ' && line[j] != '\t' {
			return false
		}
		j++
	}
	return true
}

func findMatchingBackticks(src string, start, tickLen int) int {
	n := len(src)
	i := start
	for i < n {
		if src[i] != '`' {
			i++
			continue
		}
		j := i
		for j < n && src[j] == '`' {
			j++
		}
		if j-i == tickLen {
			return i
		}
		i = j
	}
	return -1
}

// findClosingBracket finds the ']' matching the '[' at openPos, respecting
// backslash escapes, inline code spans, and nested brackets.
func findClosingBracket(src string, openPos int) int {
	n := len(src)
	depth := 1
	i := openPos + 1
	for i < n {
		if src[i] == '\\' && i+1 < n {
			i += 2
			continue
		}
		if src[i] == '`' {
			tickEnd := i
			for tickEnd < n && src[tickEnd] == '`' {
				tickEnd++
			}
			if closePos := findMatchingBackticks(src, tickEnd, tickEnd-i); closePos >= 0 {
				i = closePos + (tickEnd - i)
				continue
			}
			i = tickEnd
			continue
		}
		switch src[i] {
		case '[':
			depth++
		case ']':
			depth--
			if depth == 0 {
				return i
			}
		}
		i++
	}
	return -1
}

// parseInlineImageParen parses (...) starting at openParen and returns the byte
// span of the destination (including enclosing <...> if angle-bracketed) and
// the index immediately after the closing ')'.
func parseInlineImageParen(src string, openParen int, failedTitleClose *[256]bool) (destStart, destEnd, parenEnd int, angle bool, dest string, ok bool) {
	n := len(src)
	i := openParen + 1
	for i < n && (src[i] == ' ' || src[i] == '\t' || src[i] == '\r' || src[i] == '\n') {
		i++
	}
	if i >= n || src[i] == ')' {
		return 0, 0, 0, false, "", false
	}
	dStart, dEnd, isAngle, rawDest, valid := parseDestination(src, i, false)
	if !valid {
		return 0, 0, 0, false, "", false
	}
	j := dEnd
	// Skip whitespace before optional title or closing ')'.
	sawWS := false
	for j < n && (src[j] == ' ' || src[j] == '\t' || src[j] == '\r' || src[j] == '\n') {
		sawWS = true
		j++
	}
	if j >= n {
		return 0, 0, 0, false, "", false
	}
	if src[j] == ')' {
		return dStart, dEnd, j + 1, isAngle, rawDest, true
	}
	if !sawWS {
		return 0, 0, 0, false, "", false
	}
	// Optional title: "...", '...', or (...).
	titleEnd, titleOK := skipMarkdownTitle(src, j, failedTitleClose)
	if !titleOK {
		return 0, 0, 0, false, "", false
	}
	j = titleEnd
	for j < n && (src[j] == ' ' || src[j] == '\t' || src[j] == '\r' || src[j] == '\n') {
		j++
	}
	if j >= n || src[j] != ')' {
		return 0, 0, 0, false, "", false
	}
	return dStart, dEnd, j + 1, isAngle, rawDest, true
}

func parseDestination(src string, start int, isDef bool) (destStart, destEnd int, angle bool, dest string, ok bool) {
	n := len(src)
	if start >= n {
		return 0, 0, false, "", false
	}
	if src[start] == '<' {
		i := start + 1
		for i < n {
			if src[i] == '\\' && i+1 < n {
				i += 2
				continue
			}
			if src[i] == '\n' || src[i] == '\r' || src[i] == '<' {
				return 0, 0, false, "", false
			}
			if src[i] == '>' {
				raw := src[start+1 : i]
				if raw == "" {
					return 0, 0, false, "", false
				}
				return start, i + 1, true, raw, true
			}
			i++
		}
		return 0, 0, false, "", false
	}
	i := start
	parenDepth := 0
	for i < n {
		ch := src[i]
		if ch == '\\' && i+1 < n {
			i += 2
			continue
		}
		if ch == ' ' || ch == '\t' || ch == '\r' || ch == '\n' {
			break
		}
		if !isDef {
			if ch == '(' {
				parenDepth++
			} else if ch == ')' {
				if parenDepth == 0 {
					break
				}
				parenDepth--
			}
		}
		i++
	}
	if i == start || parenDepth != 0 {
		return 0, 0, false, "", false
	}
	return start, i, false, src[start:i], true
}

func skipMarkdownTitle(src string, start int, failedTitleClose *[256]bool) (int, bool) {
	n := len(src)
	if start >= n {
		return 0, false
	}
	var closeCh byte
	switch src[start] {
	case '"':
		closeCh = '"'
	case '\'':
		closeCh = '\''
	case '(':
		closeCh = ')'
	default:
		return 0, false
	}
	if failedTitleClose != nil && failedTitleClose[closeCh] {
		return 0, false
	}
	i := start + 1
	for i < n {
		if src[i] == '\\' && i+1 < n {
			i += 2
			continue
		}
		if closeCh == ')' && src[i] == '(' {
			return 0, false
		}
		if src[i] == closeCh {
			return i + 1, true
		}
		i++
	}
	if failedTitleClose != nil {
		failedTitleClose[closeCh] = true
	}
	return 0, false
}
