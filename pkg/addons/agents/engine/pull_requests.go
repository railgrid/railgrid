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

package engine

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/url"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/rest"
	"k8s.io/klog/v2"

	"github.com/railgrid/railgrid/pkg/addons/agents/store"
	"github.com/railgrid/railgrid/pkg/addons/ai/assistant"
	assistantengine "github.com/railgrid/railgrid/pkg/addons/ai/assistant/engine"
)

// EventSessionPullRequests is an ephemeral session event announcing that the
// server's tracked pull requests for the session changed.
const EventSessionPullRequests assistant.EventType = "x.agents.pull_requests"

const (
	sessionPullRequestsSettingKey = "pullRequests"
	maxTrackedPullRequests        = store.MaxTrackedPullRequests
	bulkPRListThreshold           = 3
	maxPRTitleRunes               = 256
	maxPRJSONDepth                = 6
	codePREnrichTimeout   = 2 * time.Second
	codePRListLimit       = 100
	codePRMaxPages        = 5
	codePRCacheTTL        = 15 * time.Second
	codePRCacheMaxEntries = 256

	prTitlePriorityNone       = 0
	prTitlePriorityLink       = 1
	prTitlePriorityStructured = 2
)

var codePullRequestsGVR = schema.GroupVersionResource{
	Group:    "code.railgrid.ai",
	Version:  "v1alpha1",
	Resource: "pullrequests",
}

// TrackedPullRequest is the wire representation returned by the
// agents/{name}/pull-requests verb.
type TrackedPullRequest struct {
	Key         string `json:"key"`
	URL         string `json:"url"`
	Provider    string `json:"provider"`
	Host        string `json:"host"`
	Owner       string `json:"owner"`
	Repo        string `json:"repo"`
	Number      int    `json:"number"`
	Title       string `json:"title,omitempty"`
	State       string `json:"state,omitempty"`
	Source      string `json:"source,omitempty"`
	LastSeenSeq int64  `json:"lastSeenSeq,omitempty"`
	UpdatedAt   string `json:"updatedAt,omitempty"`
}

type parsedPullRequestURL struct {
	key      string
	url      string
	provider string
	host     string
	owner    string
	repo     string
	number   int
}

type pullRequestSignal struct {
	parsedPullRequestURL
	title         string
	titlePriority int
	state         string
	source        string
	seq           int64
	updatedAt     string
}

type trackedPREntry struct {
	pr            TrackedPullRequest
	titlePriority int
}

type codePRRecord struct {
	parsed    parsedPullRequestURL
	title     string
	state     string
	branch    string
	repoRef   string
	updatedAt string
}

type codePRCacheEntry struct {
	expiresAt time.Time
	records   []codePRRecord
}

type sessionWorktreeMeta struct {
	branch          string
	isWorktree      bool
	primaryFolderID string
}

var (
	githubPullPathRe      = regexp.MustCompile(`^/([^/]+)/([^/]+)/pull/(\d+)(?:/(?:files|commits|checks|changes|diff|conversation|conflicts)(?:/.*)?)?/?$`)
	gitlabMRPathRe        = regexp.MustCompile(`^/(.+)/([^/]+)/-/merge_requests/(\d+)(?:/(?:diffs|commits|pipelines|reports|builds|edit)(?:/.*)?)?/?$`)
	bitbucketPRPathRe     = regexp.MustCompile(`^/([^/]+)/([^/]+)/pull-requests/(\d+)(?:/(?:diff|commits|overview|activity|tasks)(?:/.*)?)?/?$`)
	markdownPRLinkRe      = regexp.MustCompile(`\[([^\]\n]{1,300})\]\((https?://[^\s)<>"]+)\)`)
	barePRURLRe           = regexp.MustCompile(`https?://[^\s<>()"'` + "`" + `\\]+`)
	jsonFenceRe           = regexp.MustCompile("(?i)```(?:json)?\\s*([\\s\\S]*?)```")
	ghMutationOutcomeRe   = regexp.MustCompile(`(?im)\b(merged|closed|reopened)\s+pull\s+request\s+(?:([A-Za-z0-9._-]+/[A-Za-z0-9._-]+))?#(\d+)(?:\s+\(([^\r\n]+)\))?[ \t\r]*$`)
	ghReadyOutcomeRe      = regexp.MustCompile(`(?i)\bmarked\s+pull\s+request\s+(?:([A-Za-z0-9._-]+/[A-Za-z0-9._-]+))?#(\d+)\s+as\s+(?:ready\s+for\s+review|"ready\s+for\s+review")`)
	ghReadyBangRe         = regexp.MustCompile(`✓\s*Pull\s+request\s+(?:([A-Za-z0-9._-]+/[A-Za-z0-9._-]+))?#(\d+)\s+is\s+marked\s+as\s+"ready\s+for\s+review"`)
	ghPrMutationCmdRe     = regexp.MustCompile(`(?i)\bgh\s+pr\s+(merge|close|reopen|ready)\b([^;&|\n]*)`)
	ghMutationAutoMergeRe = regexp.MustCompile(`(?i)\bauto-merge\b|--auto\b`)
	ghMutationErrorRe     = regexp.MustCompile(`(?i)\b(?:error|failed|aborted|cannot|could not|denied)\b`)
	ghMutationNumberRe    = regexp.MustCompile(`^\s+#?(\d+)(?:\s|$)`)
	ghViewLineRe          = regexp.MustCompile(`^([a-zA-Z_-]+):\s*(.+)$`)
	numericLabelRe        = regexp.MustCompile(`^[#!]?\d+$`)
	prLabelNumberRe       = regexp.MustCompile(`(?i)^(?:pr|mr|pull request|merge request)\s*[#!]?\d+$`)
	ownerRepoNumberRe     = regexp.MustCompile(`^[^/\s]+/[^/\s]+[#!]?\d+$`)
	whitespaceCollapseRe  = regexp.MustCompile(`\s+`)
	shellEnvAssignRe      = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*=`)

	explicitPRToolNameRe = regexp.MustCompile(`(?:pull_?request|merge_?request|watch_pr|(?:^|[_./:\s-])pr(?:$|[_./:\s-]))`)

	ignoredPRToolKinds = map[string]bool{
		"read":   true,
		"search": true,
		"edit":   true,
		"delete": true,
		"think":  true,
		"fetch":  true,
	}

	genericPRLinkLabels = map[string]bool{
		"link":               true,
		"here":               true,
		"this pr":            true,
		"this mr":            true,
		"this pull request":  true,
		"this merge request": true,
		"pull request":       true,
		"merge request":      true,
		"pr":                 true,
		"mr":                 true,
		"view":               true,
		"open":               true,
		"details":            true,
		"diff":               true,
		"review":             true,
	}
)

func canonicalPullRequestKey(provider, host, owner, repo string, number int) string {
	return fmt.Sprintf("%s:%s/%s/%s#%d", provider, strings.ToLower(host), strings.ToLower(owner), strings.ToLower(repo), number)
}

func stripTrailingURLPunctuation(raw string) string {
	return strings.TrimRight(raw, ".,;:!?)]>'\"`")
}

func cleanSingleLinePR(value string, maxRunes int) string {
	collapsed := strings.TrimSpace(whitespaceCollapseRe.ReplaceAllString(value, " "))
	if collapsed == "" {
		return ""
	}
	runes := []rune(collapsed)
	if len(runes) <= maxRunes {
		return collapsed
	}
	return strings.TrimSpace(string(runes[:maxRunes]))
}

func validOwnerOrRepoPath(value string) bool {
	if value == "" {
		return false
	}
	for _, r := range value {
		if unicode.IsSpace(r) {
			return false
		}
	}
	for _, part := range strings.Split(value, "/") {
		if part == "" || part == "." || part == ".." {
			return false
		}
	}
	return true
}

func isIgnoredPRHost(hostname string) bool {
	host := strings.TrimSuffix(strings.ToLower(strings.TrimSpace(hostname)), ".")
	if host == "" {
		return true
	}
	switch host {
	case "example.com", "example.org", "example.net", "example", "invalid", "test":
		return true
	}
	for _, suffix := range []string{".example.com", ".example.org", ".example.net", ".example", ".invalid", ".test"} {
		if strings.HasSuffix(host, suffix) {
			return true
		}
	}
	return false
}

func normalizePRHost(scheme string, u *url.URL) (string, bool) {
	hostname := strings.ToLower(u.Hostname())
	if hostname == "" {
		return "", false
	}
	rawPort := u.Port()
	if rawPort == "" {
		if strings.Contains(hostname, ":") {
			return "[" + hostname + "]", true
		}
		return hostname, true
	}
	portNum, err := strconv.Atoi(rawPort)
	if err != nil || portNum < 0 || portNum > 65535 {
		return "", false
	}
	if (scheme == "https" && portNum == 443) || (scheme == "http" && portNum == 80) {
		if strings.Contains(hostname, ":") {
			return "[" + hostname + "]", true
		}
		return hostname, true
	}
	return net.JoinHostPort(hostname, strconv.Itoa(portNum)), true
}

func isValidPullRequestKey(key string) bool {
	if key == "" || len(key) > store.MaxPullRequestKeyLength || key != strings.ToLower(key) || strings.ContainsRune(key, '\\') {
		return false
	}
	for _, r := range key {
		if unicode.IsSpace(r) || unicode.IsControl(r) {
			return false
		}
	}
	provider, rest, ok := strings.Cut(key, ":")
	if !ok {
		return false
	}
	switch provider {
	case "github", "gitlab", "bitbucket":
	default:
		return false
	}
	hashIdx := strings.LastIndexByte(rest, '#')
	if hashIdx <= 0 || hashIdx >= len(rest)-1 {
		return false
	}
	pathPart := rest[:hashIdx]
	numStr := rest[hashIdx+1:]
	num, err := strconv.Atoi(numStr)
	if err != nil || num <= 0 || strconv.Itoa(num) != numStr {
		return false
	}
	hostPart, ownerRepo, ok := strings.Cut(pathPart, "/")
	if !ok || hostPart == "" || strings.HasSuffix(hostPart, ":") {
		return false
	}
	u, err := url.Parse("https://" + hostPart)
	if err != nil || u.User != nil || u.Path != "" || u.RawQuery != "" || u.Fragment != "" || u.Host != hostPart {
		return false
	}
	if rawPort := u.Port(); rawPort != "" {
		portNum, perr := strconv.Atoi(rawPort)
		if perr != nil || portNum < 0 || portNum > 65535 {
			return false
		}
	}
	if isIgnoredPRHost(u.Hostname()) {
		return false
	}
	if !validOwnerOrRepoPath(ownerRepo) {
		return false
	}
	parts := strings.Split(ownerRepo, "/")
	switch provider {
	case "github", "bitbucket":
		return len(parts) == 2
	case "gitlab":
		return len(parts) >= 2
	default:
		return false
	}
}

func parsePullRequestURL(rawURL string) (parsedPullRequestURL, bool) {
	if strings.ContainsRune(rawURL, '\\') {
		return parsedPullRequestURL{}, false
	}
	cleaned := stripTrailingURLPunctuation(strings.TrimSpace(rawURL))
	if cleaned == "" {
		return parsedPullRequestURL{}, false
	}
	if !strings.HasPrefix(cleaned, "http://") && !strings.HasPrefix(cleaned, "https://") {
		return parsedPullRequestURL{}, false
	}
	u, err := url.Parse(cleaned)
	if err != nil {
		return parsedPullRequestURL{}, false
	}
	scheme := u.Scheme
	if scheme != "http" && scheme != "https" {
		return parsedPullRequestURL{}, false
	}
	if isIgnoredPRHost(u.Hostname()) {
		return parsedPullRequestURL{}, false
	}
	host, ok := normalizePRHost(scheme, u)
	if !ok {
		return parsedPullRequestURL{}, false
	}

	path := u.EscapedPath()
	if m := gitlabMRPathRe.FindStringSubmatch(path); m != nil {
		owner, repo := m[1], m[2]
		num, err := strconv.Atoi(m[3])
		if err == nil && num > 0 && validOwnerOrRepoPath(owner) && validOwnerOrRepoPath(repo) {
			return parsedPullRequestURL{
				key:      canonicalPullRequestKey("gitlab", host, owner, repo, num),
				url:      fmt.Sprintf("%s://%s/%s/%s/-/merge_requests/%d", scheme, host, owner, repo, num),
				provider: "gitlab",
				host:     host,
				owner:    owner,
				repo:     repo,
				number:   num,
			}, true
		}
		return parsedPullRequestURL{}, false
	}
	if m := bitbucketPRPathRe.FindStringSubmatch(path); m != nil {
		owner, repo := m[1], m[2]
		num, err := strconv.Atoi(m[3])
		if err == nil && num > 0 && validOwnerOrRepoPath(owner) && validOwnerOrRepoPath(repo) {
			return parsedPullRequestURL{
				key:      canonicalPullRequestKey("bitbucket", host, owner, repo, num),
				url:      fmt.Sprintf("%s://%s/%s/%s/pull-requests/%d", scheme, host, owner, repo, num),
				provider: "bitbucket",
				host:     host,
				owner:    owner,
				repo:     repo,
				number:   num,
			}, true
		}
		return parsedPullRequestURL{}, false
	}
	if m := githubPullPathRe.FindStringSubmatch(path); m != nil {
		owner, repo := m[1], m[2]
		num, err := strconv.Atoi(m[3])
		if err == nil && num > 0 && validOwnerOrRepoPath(owner) && validOwnerOrRepoPath(repo) {
			return parsedPullRequestURL{
				key:      canonicalPullRequestKey("github", host, owner, repo, num),
				url:      fmt.Sprintf("%s://%s/%s/%s/pull/%d", scheme, host, owner, repo, num),
				provider: "github",
				host:     host,
				owner:    owner,
				repo:     repo,
				number:   num,
			}, true
		}
		return parsedPullRequestURL{}, false
	}
	return parsedPullRequestURL{}, false
}

func isExplicitPRMCPTool(lowerTool string) bool {
	if lowerTool == "" {
		return false
	}
	return explicitPRToolNameRe.MatchString(lowerTool)
}

// splitShellSegments splits command on unquoted shell control operators
// (;, newline, |, ||, &&, &) while tokenizing each segment with quote and
// backslash-escape awareness so quoted text never starts a fake segment.
func splitShellSegments(command string) [][]string {
	var segments [][]string
	var cur []string
	var tok strings.Builder
	var quote byte
	hasToken := false

	flushToken := func() {
		if hasToken || tok.Len() > 0 {
			cur = append(cur, tok.String())
			tok.Reset()
			hasToken = false
		}
	}
	flushSegment := func() {
		flushToken()
		if len(cur) > 0 {
			segments = append(segments, cur)
			cur = nil
		}
	}

	for i := 0; i < len(command); i++ {
		ch := command[i]
		if quote != 0 {
			if ch == '\\' && quote == '"' && i+1 < len(command) {
				tok.WriteByte(command[i+1])
				i++
				hasToken = true
				continue
			}
			if ch == quote {
				quote = 0
				continue
			}
			tok.WriteByte(ch)
			hasToken = true
			continue
		}
		if ch == '"' || ch == '\'' {
			quote = ch
			hasToken = true
			continue
		}
		if ch == '\\' && i+1 < len(command) {
			tok.WriteByte(command[i+1])
			i++
			hasToken = true
			continue
		}
		switch ch {
		case ';', '\n':
			flushSegment()
			continue
		case '|':
			if i+1 < len(command) && command[i+1] == '|' {
				i++
			}
			flushSegment()
			continue
		case '&':
			if i+1 < len(command) && command[i+1] == '&' {
				i++
			}
			flushSegment()
			continue
		}
		if unicode.IsSpace(rune(ch)) {
			flushToken()
			continue
		}
		tok.WriteByte(ch)
		hasToken = true
	}
	flushSegment()
	return segments
}

func skipGitGlobalFlags(tokens []string, start int) int {
	i := start
	for i < len(tokens) {
		tok := tokens[i]
		if tok == "--" {
			return i + 1
		}
		switch tok {
		case "-C", "-c", "--git-dir", "--work-tree", "--namespace", "--super-prefix", "--exec-path":
			i += 2
			continue
		case "-p", "--paginate", "--no-pager", "--bare", "--no-replace-objects", "--literal-pathspecs", "--glob-pathspecs", "--noglob-pathspecs", "--icase-pathspecs":
			i++
			continue
		}
		if strings.HasPrefix(tok, "--") && strings.ContainsRune(tok, '=') {
			i++
			continue
		}
		break
	}
	return i
}

func skipLeadingEnv(tokens []string) int {
	i := 0
	for i < len(tokens) {
		if shellEnvAssignRe.MatchString(tokens[i]) {
			i++
			continue
		}
		base := strings.ToLower(tokens[i])
		if slash := strings.LastIndexByte(base, '/'); slash >= 0 {
			base = base[slash+1:]
		}
		if base == "env" {
			i++
			for i < len(tokens) {
				t := tokens[i]
				if t == "--" {
					i++
					break
				}
				if t == "-u" && i+1 < len(tokens) {
					i += 2
					continue
				}
				if t == "-i" || shellEnvAssignRe.MatchString(t) {
					i++
					continue
				}
				break
			}
			continue
		}
		break
	}
	return i
}

func skipGhGlobalFlags(tokens []string, start int) int {
	i := start
	for i < len(tokens) {
		tok := tokens[i]
		if (tok == "-R" || tok == "--repo" || tok == "--hostname") && i+1 < len(tokens) {
			i += 2
			continue
		}
		if strings.HasPrefix(tok, "-R=") || strings.HasPrefix(tok, "--repo=") || strings.HasPrefix(tok, "--hostname=") {
			i++
			continue
		}
		break
	}
	return i
}

func isAuthoritativePRShellCommand(command string) bool {
	if strings.TrimSpace(command) == "" {
		return false
	}
	for _, tokens := range splitShellSegments(command) {
		i := skipLeadingEnv(tokens)
		if i+1 >= len(tokens) {
			continue
		}
		bin := strings.ToLower(tokens[i])
		if slash := strings.LastIndexByte(bin, '/'); slash >= 0 {
			bin = bin[slash+1:]
		}
		switch bin {
		case "gh":
			subIdx := skipGhGlobalFlags(tokens, i+1)
			if subIdx >= len(tokens) {
				continue
			}
			sub := strings.ToLower(tokens[subIdx])
			if sub == "pr" {
				return true
			}
			if sub == "api" {
				rest := strings.ToLower(strings.Join(tokens[subIdx+1:], " "))
				if strings.Contains(rest, "/pulls") || strings.Contains(rest, "/merge_requests") {
					return true
				}
			}
		case "glab":
			if strings.ToLower(tokens[i+1]) == "mr" {
				return true
			}
		case "git":
			subIdx := skipGitGlobalFlags(tokens, i+1)
			if subIdx < len(tokens) && strings.ToLower(tokens[subIdx]) == "push" {
				return true
			}
		}
	}
	return false
}

func isAuthoritativePRToolCall(toolName, toolKind, command string) bool {
	lowerTool := strings.ToLower(strings.TrimSpace(toolName))
	lowerKind := strings.ToLower(strings.TrimSpace(toolKind))
	if isExplicitPRMCPTool(lowerTool) {
		return true
	}
	if ignoredPRToolKinds[lowerKind] {
		return false
	}
	cmd := strings.TrimSpace(command)
	if cmd == "" && lowerKind == "execute" {
		cmd = toolName
	}
	return isAuthoritativePRShellCommand(cmd)
}

func parseFenceOpen(line string) (char byte, length int, ok bool) {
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
	n := j - i
	if n < 3 {
		return 0, 0, false
	}
	// Backtick info strings may not contain backticks (CommonMark).
	if ch == '`' && strings.ContainsRune(line[j:], '`') {
		return 0, 0, false
	}
	return ch, n, true
}

func isFenceClose(line string, openChar byte, openLen int) bool {
	i := 0
	for i < len(line) && i < 3 && line[i] == ' ' {
		i++
	}
	j := i
	for j < len(line) && line[j] == openChar {
		j++
	}
	if j-i < openLen {
		return false
	}
	return strings.Trim(line[j:], " \t\r") == ""
}

func stripFencedCodeBlocks(text string) string {
	if !strings.Contains(text, "```") && !strings.Contains(text, "~~~") {
		return text
	}
	lines := strings.Split(text, "\n")
	var out strings.Builder
	out.Grow(len(text))
	var fenceChar byte
	fenceLen := 0
	for _, line := range lines {
		if fenceLen == 0 {
			if ch, n, ok := parseFenceOpen(line); ok {
				fenceChar, fenceLen = ch, n
				continue
			}
			out.WriteString(line)
			out.WriteByte('\n')
		} else if isFenceClose(line, fenceChar, fenceLen) {
			fenceChar, fenceLen = 0, 0
		}
	}
	return out.String()
}

func stripInlineCodeSpans(text string) string {
	if !strings.ContainsRune(text, '`') {
		return text
	}
	var out strings.Builder
	out.Grow(len(text))
	i := 0
	for i < len(text) {
		if text[i] != '`' {
			out.WriteByte(text[i])
			i++
			continue
		}
		j := i
		for j < len(text) && text[j] == '`' {
			j++
		}
		tickLen := j - i
		closeIdx := -1
		for k := j; k < len(text); {
			if text[k] == '\n' {
				if k+1 < len(text) && text[k+1] == '\n' {
					break
				}
				if k+2 < len(text) && text[k+1] == '\r' && text[k+2] == '\n' {
					break
				}
			}
			if text[k] != '`' {
				k++
				continue
			}
			m := k
			for m < len(text) && text[m] == '`' {
				m++
			}
			if m-k == tickLen {
				closeIdx = m
				break
			}
			k = m
		}
		if closeIdx >= 0 {
			inner := strings.ToLower(text[j : closeIdx-tickLen])
			if strings.Contains(inner, "http://") || strings.Contains(inner, "https://") {
				out.WriteByte(' ')
			} else {
				out.WriteString(text[i:closeIdx])
			}
			i = closeIdx
			continue
		}
		out.WriteString(text[i:j])
		i = j
	}
	return out.String()
}

func normalizePRState(raw any) string {
	s, ok := raw.(string)
	if !ok {
		return ""
	}
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "open", "opened":
		return "open"
	case "draft":
		return "draft"
	case "merged":
		return "merged"
	case "closed":
		return "closed"
	default:
		return ""
	}
}

func cleanMarkdownPRTitle(rawLabel string, pr parsedPullRequestURL) string {
	label := cleanSingleLinePR(rawLabel, maxPRTitleRunes)
	label = strings.TrimSpace(strings.Trim(label, "`"))
	if label == "" {
		return ""
	}
	lower := strings.ToLower(label)
	if strings.HasPrefix(lower, "http://") || strings.HasPrefix(lower, "https://") {
		return ""
	}
	if genericPRLinkLabels[lower] {
		return ""
	}
	if numericLabelRe.MatchString(label) || prLabelNumberRe.MatchString(label) || ownerRepoNumberRe.MatchString(label) {
		return ""
	}
	if lower == strings.ToLower(pr.owner+"/"+pr.repo) {
		return ""
	}
	return label
}

func normalizePersistedPR(raw any) (TrackedPullRequest, bool) {
	obj, ok := raw.(map[string]any)
	if !ok || obj == nil {
		return TrackedPullRequest{}, false
	}
	rawURL, _ := obj["url"].(string)
	parsed, ok := parsePullRequestURL(rawURL)
	if !ok {
		return TrackedPullRequest{}, false
	}
	title := ""
	if t, ok := obj["title"].(string); ok {
		title = cleanSingleLinePR(t, maxPRTitleRunes)
	}
	state := normalizePRState(obj["state"])
	source := ""
	if s, ok := obj["source"].(string); ok {
		source = strings.TrimSpace(s)
	}
	var lastSeenSeq int64
	switch v := obj["lastSeenSeq"].(type) {
	case float64:
		if v > 0 {
			lastSeenSeq = int64(v)
		}
	case json.Number:
		if n, err := v.Int64(); err == nil && n > 0 {
			lastSeenSeq = n
		}
	case int64:
		if v > 0 {
			lastSeenSeq = v
		}
	}
	updatedAt := ""
	if s, ok := obj["updatedAt"].(string); ok {
		updatedAt = strings.TrimSpace(s)
	}
	return TrackedPullRequest{
		Key:         parsed.key,
		URL:         parsed.url,
		Provider:    parsed.provider,
		Host:        parsed.host,
		Owner:       parsed.owner,
		Repo:        parsed.repo,
		Number:      parsed.number,
		Title:       title,
		State:       state,
		Source:      source,
		LastSeenSeq: lastSeenSeq,
		UpdatedAt:   updatedAt,
	}, true
}

func prSourceRank(source string) int {
	switch source {
	case "code":
		return 3
	case "tool":
		return 2
	case "message":
		return 1
	default:
		return 0
	}
}

func applyPRSignal(entries map[string]trackedPREntry, sig pullRequestSignal, onlyExisting bool) bool {
	existing, found := entries[sig.key]
	if !found && onlyExisting {
		return false
	}
	if !found {
		pr := TrackedPullRequest{
			Key:      sig.key,
			URL:      sig.url,
			Provider: sig.provider,
			Host:     sig.host,
			Owner:    sig.owner,
			Repo:     sig.repo,
			Number:   sig.number,
		}
		prio := prTitlePriorityNone
		if sig.title != "" {
			pr.Title = sig.title
			prio = sig.titlePriority
		}
		if sig.state != "" {
			pr.State = sig.state
		}
		if sig.source != "" {
			pr.Source = sig.source
		}
		if sig.seq > 0 {
			pr.LastSeenSeq = sig.seq
		}
		if sig.updatedAt != "" {
			pr.UpdatedAt = sig.updatedAt
		}
		entries[sig.key] = trackedPREntry{pr: pr, titlePriority: prio}
		return true
	}

	next := existing.pr
	if sig.url != "" {
		next.URL = sig.url
	}
	nextPrio := existing.titlePriority
	if sig.title != "" && sig.titlePriority >= existing.titlePriority {
		next.Title = sig.title
		nextPrio = sig.titlePriority
	}
	if sig.state != "" {
		next.State = sig.state
	}
	if sig.source != "" && (next.Source == "" || prSourceRank(sig.source) >= prSourceRank(next.Source)) {
		next.Source = sig.source
	}
	if sig.seq > next.LastSeenSeq {
		next.LastSeenSeq = sig.seq
	}
	if sig.updatedAt != "" && (next.UpdatedAt == "" || sig.updatedAt >= next.UpdatedAt) {
		next.UpdatedAt = sig.updatedAt
	}
	entries[sig.key] = trackedPREntry{pr: next, titlePriority: nextPrio}
	return true
}

func sortedCappedPRs(entries map[string]trackedPREntry) []TrackedPullRequest {
	out := make([]TrackedPullRequest, 0, len(entries))
	for _, entry := range entries {
		out = append(out, entry.pr)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].LastSeenSeq != out[j].LastSeenSeq {
			return out[i].LastSeenSeq > out[j].LastSeenSeq
		}
		if out[i].UpdatedAt != out[j].UpdatedAt {
			return out[i].UpdatedAt > out[j].UpdatedAt
		}
		if out[i].Number != out[j].Number {
			return out[i].Number > out[j].Number
		}
		return out[i].Key < out[j].Key
	})
	if len(out) > maxTrackedPullRequests {
		out = out[:maxTrackedPullRequests]
	}
	return out
}

func extractPRTextSignals(text string, seq int64, updatedAt, source string) []pullRequestSignal {
	if text == "" {
		return nil
	}
	var out []pullRequestSignal
	for _, m := range markdownPRLinkRe.FindAllStringSubmatch(text, -1) {
		parsed, ok := parsePullRequestURL(m[2])
		if !ok {
			continue
		}
		title := cleanMarkdownPRTitle(m[1], parsed)
		prio := prTitlePriorityNone
		if title != "" {
			prio = prTitlePriorityLink
		}
		out = append(out, pullRequestSignal{
			parsedPullRequestURL: parsed,
			title:                title,
			titlePriority:        prio,
			source:               source,
			seq:                  seq,
			updatedAt:            updatedAt,
		})
	}
	for _, raw := range barePRURLRe.FindAllString(text, -1) {
		parsed, ok := parsePullRequestURL(raw)
		if !ok {
			continue
		}
		out = append(out, pullRequestSignal{
			parsedPullRequestURL: parsed,
			titlePriority:        prTitlePriorityNone,
			source:               source,
			seq:                  seq,
			updatedAt:            updatedAt,
		})
	}
	return out
}

func extractPRMessageSignals(text string, seq int64, updatedAt string) []pullRequestSignal {
	return extractPRTextSignals(stripInlineCodeSpans(stripFencedCodeBlocks(text)), seq, updatedAt, "message")
}

func extractPRCommandString(args any) string {
	switch v := args.(type) {
	case json.RawMessage:
		return extractPRCommandString(string(v))
	case []byte:
		return extractPRCommandString(string(v))
	case string:
		trimmed := strings.TrimSpace(v)
		if trimmed == "" {
			return ""
		}
		if strings.HasPrefix(trimmed, "{") || strings.HasPrefix(trimmed, "[") {
			var parsed any
			if err := json.Unmarshal([]byte(trimmed), &parsed); err == nil {
				return extractPRCommandString(parsed)
			}
		}
		return trimmed
	case map[string]any:
		for _, key := range []string{"CommandLine", "command", "cmd"} {
			val, ok := v[key]
			if !ok {
				continue
			}
			if s, ok := val.(string); ok && strings.TrimSpace(s) != "" {
				return strings.TrimSpace(s)
			}
			if arr, ok := val.([]any); ok {
				var parts []string
				for _, entry := range arr {
					if s, ok := entry.(string); ok {
						parts = append(parts, s)
					}
				}
				if len(parts) > 0 {
					return strings.TrimSpace(strings.Join(parts, " "))
				}
			}
		}
		for _, nestedKey := range []string{"arguments", "Arguments"} {
			if nested, ok := v[nestedKey]; ok {
				if cmd := extractPRCommandString(nested); cmd != "" {
					return cmd
				}
			}
		}
	}
	return ""
}

func prArgsText(args any) string {
	if args == nil {
		return ""
	}
	if s, ok := args.(string); ok {
		return s
	}
	b, err := json.Marshal(args)
	if err != nil {
		return fmt.Sprint(args)
	}
	return string(b)
}

func isBulkPRListToolCall(toolName, command string) bool {
	lowerTool := strings.ToLower(strings.TrimSpace(toolName))
	if strings.HasSuffix(lowerTool, "list_pull_requests") ||
		strings.HasSuffix(lowerTool, "list_pullrequests") ||
		strings.HasSuffix(lowerTool, "list_merge_requests") {
		return true
	}
	if strings.TrimSpace(command) == "" {
		return false
	}
	for _, tokens := range splitShellSegments(command) {
		i := skipLeadingEnv(tokens)
		if i+2 >= len(tokens) {
			continue
		}
		bin := strings.ToLower(tokens[i])
		if slash := strings.LastIndexByte(bin, '/'); slash >= 0 {
			bin = bin[slash+1:]
		}
		switch bin {
		case "gh":
			subIdx := skipGhGlobalFlags(tokens, i+1)
			if subIdx+1 < len(tokens) && strings.ToLower(tokens[subIdx]) == "pr" && strings.ToLower(tokens[subIdx+1]) == "list" {
				return true
			}
		case "glab":
			if strings.ToLower(tokens[i+1]) == "mr" && strings.ToLower(tokens[i+2]) == "list" {
				return true
			}
		}
	}
	return false
}

func parseGhPrCreateArgs(command string) (title string, draft bool, ok bool) {
	if strings.TrimSpace(command) == "" {
		return "", false, false
	}
	for _, tokens := range splitShellSegments(command) {
		i := skipLeadingEnv(tokens)
		if i+2 >= len(tokens) {
			continue
		}
		bin := strings.ToLower(tokens[i])
		if slash := strings.LastIndexByte(bin, '/'); slash >= 0 {
			bin = bin[slash+1:]
		}
		if bin != "gh" {
			continue
		}
		subIdx := skipGhGlobalFlags(tokens, i+1)
		if subIdx+1 >= len(tokens) || strings.ToLower(tokens[subIdx]) != "pr" || strings.ToLower(tokens[subIdx+1]) != "create" {
			continue
		}
		ok = true
		for j := subIdx + 2; j < len(tokens); j++ {
			tok := tokens[j]
			switch {
			case tok == "--draft" || tok == "-d":
				draft = true
			case (tok == "--title" || tok == "-t") && j+1 < len(tokens):
				if cleaned := cleanSingleLinePR(tokens[j+1], maxPRTitleRunes); cleaned != "" {
					title = cleaned
				}
				j++
			case strings.HasPrefix(tok, "--title="):
				if cleaned := cleanSingleLinePR(strings.TrimPrefix(tok, "--title="), maxPRTitleRunes); cleaned != "" {
					title = cleaned
				}
			case strings.HasPrefix(tok, "-t="):
				if cleaned := cleanSingleLinePR(strings.TrimPrefix(tok, "-t="), maxPRTitleRunes); cleaned != "" {
					title = cleaned
				}
			}
		}
		return title, draft, true
	}
	return "", false, false
}

func prStateFromJSONObject(obj map[string]any) string {
	if merged, ok := obj["merged"].(bool); ok && merged {
		return "merged"
	}
	if mergedAt, ok := obj["mergedAt"].(string); ok && strings.TrimSpace(mergedAt) != "" {
		return "merged"
	}
	if mergedAt, ok := obj["merged_at"].(string); ok && strings.TrimSpace(mergedAt) != "" {
		return "merged"
	}
	draft, _ := obj["draft"].(bool)
	if !draft {
		draft, _ = obj["isDraft"].(bool)
	}
	rawState := normalizePRState(obj["state"])
	switch rawState {
	case "merged":
		return "merged"
	case "closed":
		return "closed"
	case "draft":
		return "draft"
	case "open":
		if draft {
			return "draft"
		}
		return "open"
	default:
		if draft {
			return "draft"
		}
		return ""
	}
}

func prURLFromJSONObject(obj map[string]any) (parsedPullRequestURL, bool) {
	for _, key := range []string{"html_url", "htmlURL", "web_url", "webUrl", "url"} {
		if raw, ok := obj[key].(string); ok {
			if parsed, ok := parsePullRequestURL(raw); ok {
				return parsed, true
			}
		}
	}
	if links, ok := obj["links"].(map[string]any); ok {
		if html, ok := links["html"].(map[string]any); ok {
			if href, ok := html["href"].(string); ok {
				if parsed, ok := parsePullRequestURL(href); ok {
					return parsed, true
				}
			}
		}
	}
	return parsedPullRequestURL{}, false
}

func collectPRJSONSignals(val any, depth int, seq int64, updatedAt string, out *[]pullRequestSignal) {
	if depth > maxPRJSONDepth || val == nil {
		return
	}
	switch typed := val.(type) {
	case []any:
		for _, entry := range typed {
			if obj, ok := entry.(map[string]any); ok {
				if typ, _ := obj["type"].(string); typ == "text" {
					if text, ok := obj["text"].(string); ok {
						extractPRJSONFromText(text, seq, updatedAt, out)
						continue
					}
				}
			}
			collectPRJSONSignals(entry, depth+1, seq, updatedAt, out)
		}
	case map[string]any:
		if parsed, ok := prURLFromJSONObject(typed); ok {
			title := ""
			if t, ok := typed["title"].(string); ok {
				title = cleanSingleLinePR(t, maxPRTitleRunes)
			}
			state := prStateFromJSONObject(typed)
			prio := prTitlePriorityNone
			if title != "" {
				prio = prTitlePriorityStructured
			}
			*out = append(*out, pullRequestSignal{
				parsedPullRequestURL: parsed,
				title:                title,
				titlePriority:        prio,
				state:                state,
				source:               "tool",
				seq:                  seq,
				updatedAt:            updatedAt,
			})
			return
		}
		for _, nested := range typed {
			switch nested.(type) {
			case map[string]any, []any:
				collectPRJSONSignals(nested, depth+1, seq, updatedAt, out)
			}
		}
	}
}

func extractPRJSONFromText(text string, seq int64, updatedAt string, out *[]pullRequestSignal) {
	trimmed := strings.TrimSpace(text)
	if trimmed == "" {
		return
	}
	if strings.HasPrefix(trimmed, "{") || strings.HasPrefix(trimmed, "[") {
		var parsed any
		if err := json.Unmarshal([]byte(trimmed), &parsed); err == nil {
			collectPRJSONSignals(parsed, 0, seq, updatedAt, out)
			return
		}
	}
	for _, m := range jsonFenceRe.FindAllStringSubmatch(trimmed, -1) {
		block := strings.TrimSpace(m[1])
		if !strings.HasPrefix(block, "{") && !strings.HasPrefix(block, "[") {
			continue
		}
		var parsed any
		if err := json.Unmarshal([]byte(block), &parsed); err == nil {
			collectPRJSONSignals(parsed, 0, seq, updatedAt, out)
		}
	}
}

func unwrapPRMCPTextContent(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if !strings.HasPrefix(trimmed, "[") {
		return raw
	}
	var parsed []any
	if err := json.Unmarshal([]byte(trimmed), &parsed); err != nil {
		return raw
	}
	var texts []string
	for _, entry := range parsed {
		obj, ok := entry.(map[string]any)
		if !ok {
			continue
		}
		if typ, _ := obj["type"].(string); typ == "text" {
			if text, ok := obj["text"].(string); ok {
				texts = append(texts, text)
			}
		}
	}
	if len(texts) > 0 {
		return strings.Join(texts, "\n")
	}
	return raw
}

func extractGhPrViewPlainText(text string, seq int64, updatedAt string) (pullRequestSignal, bool) {
	var rawURL, title, rawState string
	var draftFlag bool
	for _, line := range strings.Split(strings.ReplaceAll(text, "\r\n", "\n"), "\n") {
		m := ghViewLineRe.FindStringSubmatch(line)
		if m == nil {
			continue
		}
		key := strings.ToLower(m[1])
		val := strings.TrimSpace(m[2])
		switch key {
		case "url":
			if rawURL == "" {
				rawURL = val
			}
		case "title":
			if title == "" {
				title = cleanSingleLinePR(val, maxPRTitleRunes)
			}
		case "state":
			if rawState == "" {
				rawState = val
			}
		case "draft":
			draftFlag = strings.EqualFold(val, "true")
		}
	}
	parsed, ok := parsePullRequestURL(rawURL)
	if !ok {
		return pullRequestSignal{}, false
	}
	state := normalizePRState(rawState)
	if (state == "open" || state == "") && draftFlag {
		state = "draft"
	}
	if title == "" && state == "" {
		return pullRequestSignal{}, false
	}
	prio := prTitlePriorityNone
	if title != "" {
		prio = prTitlePriorityStructured
	}
	return pullRequestSignal{
		parsedPullRequestURL: parsed,
		title:                title,
		titlePriority:        prio,
		state:                state,
		source:               "tool",
		seq:                  seq,
		updatedAt:            updatedAt,
	}, true
}

func resolveTrackedPRByRef(entries map[string]trackedPREntry, ownerRepo string, prNumber int, candidateURLs []parsedPullRequestURL) (parsedPullRequestURL, bool) {
	cleanRepo := strings.ToLower(strings.TrimSpace(ownerRepo))
	for _, cand := range candidateURLs {
		if cand.number != prNumber {
			continue
		}
		if cleanRepo == "" || strings.ToLower(cand.owner+"/"+cand.repo) == cleanRepo {
			return cand, true
		}
	}
	var match parsedPullRequestURL
	count := 0
	for _, entry := range entries {
		if entry.pr.Number != prNumber {
			continue
		}
		if cleanRepo != "" && strings.ToLower(entry.pr.Owner+"/"+entry.pr.Repo) != cleanRepo {
			continue
		}
		match = parsedPullRequestURL{
			key:      entry.pr.Key,
			url:      entry.pr.URL,
			provider: entry.pr.Provider,
			host:     entry.pr.Host,
			owner:    entry.pr.Owner,
			repo:     entry.pr.Repo,
			number:   entry.pr.Number,
		}
		count++
	}
	if count == 1 {
		return match, true
	}
	return parsedPullRequestURL{}, false
}

func extractGhMutationSignals(entries map[string]trackedPREntry, command, content string, seq int64, updatedAt string) []pullRequestSignal {
	var out []pullRequestSignal
	var candidateURLs []parsedPullRequestURL
	seenKeys := map[string]bool{}
	for _, source := range []string{command, content} {
		for _, raw := range barePRURLRe.FindAllString(source, -1) {
			parsed, ok := parsePullRequestURL(raw)
			if ok && !seenKeys[parsed.key] {
				seenKeys[parsed.key] = true
				candidateURLs = append(candidateURLs, parsed)
			}
		}
	}

	for _, m := range ghMutationOutcomeRe.FindAllStringSubmatch(content, -1) {
		verb := strings.ToLower(m[1])
		state := "open"
		switch verb {
		case "merged":
			state = "merged"
		case "closed":
			state = "closed"
		}
		num, err := strconv.Atoi(m[3])
		if err != nil || num <= 0 {
			continue
		}
		target, ok := resolveTrackedPRByRef(entries, m[2], num, candidateURLs)
		if !ok {
			continue
		}
		rawTitle := cleanSingleLinePR(m[4], maxPRTitleRunes)
		prio := prTitlePriorityNone
		if rawTitle != "" {
			prio = prTitlePriorityStructured
		}
		out = append(out, pullRequestSignal{
			parsedPullRequestURL: target,
			title:                rawTitle,
			titlePriority:        prio,
			state:                state,
			source:               "tool",
			seq:                  seq,
			updatedAt:            updatedAt,
		})
	}

	for _, re := range []*regexp.Regexp{ghReadyOutcomeRe, ghReadyBangRe} {
		for _, m := range re.FindAllStringSubmatch(content, -1) {
			num, err := strconv.Atoi(m[2])
			if err != nil || num <= 0 {
				continue
			}
			target, ok := resolveTrackedPRByRef(entries, m[1], num, candidateURLs)
			if !ok {
				continue
			}
			out = append(out, pullRequestSignal{
				parsedPullRequestURL: target,
				titlePriority:        prTitlePriorityNone,
				state:                "open",
				source:               "tool",
				seq:                  seq,
				updatedAt:            updatedAt,
			})
		}
	}

	if len(out) == 0 && command != "" {
		if m := ghPrMutationCmdRe.FindStringSubmatch(command); m != nil {
			verb := strings.ToLower(m[1])
			rest := m[2]
			isAutoMerge := verb == "merge" && ghMutationAutoMergeRe.MatchString(command+"\n"+content)
			if !isAutoMerge && !ghMutationErrorRe.MatchString(content) {
				state := "open"
				switch verb {
				case "merge":
					state = "merged"
				case "close":
					state = "closed"
				}
				var target parsedPullRequestURL
				var found bool
				if len(candidateURLs) == 1 {
					target = candidateURLs[0]
					found = true
				} else if nm := ghMutationNumberRe.FindStringSubmatch(rest); nm != nil {
					if num, err := strconv.Atoi(nm[1]); err == nil && num > 0 {
						target, found = resolveTrackedPRByRef(entries, "", num, candidateURLs)
					}
				}
				if found {
					out = append(out, pullRequestSignal{
						parsedPullRequestURL: target,
						titlePriority:        prTitlePriorityNone,
						state:                state,
						source:               "tool",
						seq:                  seq,
						updatedAt:            updatedAt,
					})
				}
			}
		}
	}
	return out
}

func processPRToolCall(entries map[string]trackedPREntry, touched map[string]bool, toolName, toolKind string, args any, rawContent string, completed, failed bool, seq int64, updatedAt string) {
	command := extractPRCommandString(args)
	if !isAuthoritativePRToolCall(toolName, toolKind, command) {
		return
	}
	content := unwrapPRMCPTextContent(rawContent)
	var signals []pullRequestSignal

	if !failed {
		extractPRJSONFromText(content, seq, updatedAt, &signals)
		if viewSig, ok := extractGhPrViewPlainText(content, seq, updatedAt); ok {
			signals = append(signals, viewSig)
		}
		if completed {
			if title, draft, ok := parseGhPrCreateArgs(command); ok {
				var createdURLs []parsedPullRequestURL
				seen := map[string]bool{}
				for _, raw := range barePRURLRe.FindAllString(content, -1) {
					parsed, ok := parsePullRequestURL(raw)
					if ok && !seen[parsed.key] {
						seen[parsed.key] = true
						createdURLs = append(createdURLs, parsed)
					}
				}
				if len(createdURLs) > 0 {
					created := createdURLs[len(createdURLs)-1]
					state := "open"
					if draft {
						state = "draft"
					}
					prio := prTitlePriorityNone
					if title != "" {
						prio = prTitlePriorityStructured
					}
					signals = append(signals, pullRequestSignal{
						parsedPullRequestURL: created,
						title:                title,
						titlePriority:        prio,
						state:                state,
						source:               "tool",
						seq:                  seq,
						updatedAt:            updatedAt,
					})
				}
			}
			signals = append(signals, extractGhMutationSignals(entries, command, content, seq, updatedAt)...)
		}
	}

	signals = append(signals, extractPRTextSignals(prArgsText(args), seq, updatedAt, "tool")...)
	if !failed {
		signals = append(signals, extractPRTextSignals(content, seq, updatedAt, "tool")...)
	}

	if len(signals) == 0 {
		return
	}
	distinct := map[string]struct{}{}
	for _, sig := range signals {
		distinct[sig.key] = struct{}{}
	}
	onlyExisting := isBulkPRListToolCall(toolName, command) && len(distinct) > bulkPRListThreshold
	for _, sig := range signals {
		if applyPRSignal(entries, sig, onlyExisting) && touched != nil {
			touched[sig.key] = true
		}
	}
}

func itemUpdatedAtString(item assistant.Item) string {
	ts := item.UpdatedAt
	if ts.IsZero() {
		ts = item.CreatedAt
	}
	if ts.IsZero() {
		return ""
	}
	return ts.UTC().Format(time.RFC3339Nano)
}

func foldPullRequests(entries map[string]trackedPREntry, items []assistant.Item) map[string]bool {
	ordered := make([]assistant.Item, len(items))
	copy(ordered, items)
	sort.SliceStable(ordered, func(i, j int) bool {
		return ordered[i].Seq < ordered[j].Seq
	})

	touched := map[string]bool{}
	for _, item := range ordered {
		seq := item.Seq
		if seq < 0 {
			seq = 0
		}
		updatedAt := itemUpdatedAtString(item)
		var data map[string]any
		if len(item.Data) > 0 {
			_ = json.Unmarshal(item.Data, &data)
		}

		switch item.Type {
		case assistant.ItemUserMessage, assistant.ItemAgentMessage:
			for _, sig := range extractPRMessageSignals(item.Content, seq, updatedAt) {
				if applyPRSignal(entries, sig, false) {
					touched[sig.key] = true
				}
			}
		case assistant.ItemToolCall:
			errFlag, _ := data["error"].(bool)
			failed := item.Status == assistant.ItemFailed || errFlag
			completed := item.Status == assistant.ItemCompleted
			toolName, _ := data["name"].(string)
			toolKind, _ := data["kind"].(string)
			processPRToolCall(entries, touched, toolName, toolKind, data["arguments"], item.Content, completed, failed, seq, updatedAt)
		case "subagent":
			if prompt, ok := data["prompt"].(string); ok {
				for _, sig := range extractPRMessageSignals(prompt, seq, updatedAt) {
					if applyPRSignal(entries, sig, false) {
						touched[sig.key] = true
					}
				}
			}
			if steps, ok := data["steps"].([]any); ok {
				for _, rawStep := range steps {
					step, ok := rawStep.(map[string]any)
					if !ok || step == nil {
						continue
					}
					kind, _ := step["kind"].(string)
					if kind == "tool" {
						stepFailedFlag, _ := step["failed"].(bool)
						stepStatus, _ := step["status"].(string)
						stepFailed := stepFailedFlag || stepStatus == "failed"
						stepResult, _ := step["result"].(string)
						stepCompleted := stepStatus == "completed" || (!stepFailed && len(stepResult) > 0)
						stepName, _ := step["name"].(string)
						processPRToolCall(entries, touched, stepName, "", step["args"], stepResult, stepCompleted, stepFailed, seq, updatedAt)
					} else {
						text, _ := step["text"].(string)
						if text == "" {
							text, _ = step["content"].(string)
						}
						for _, sig := range extractPRMessageSignals(text, seq, updatedAt) {
							if applyPRSignal(entries, sig, false) {
								touched[sig.key] = true
							}
						}
					}
				}
			}
			finalText, _ := data["final"].(string)
			if finalText == "" {
				finalText = item.Content
			}
			for _, sig := range extractPRMessageSignals(finalText, seq, updatedAt) {
				if applyPRSignal(entries, sig, false) {
					touched[sig.key] = true
				}
			}
		}
	}
	return touched
}

func existingSessionPullRequests(settings map[string]any) map[string]trackedPREntry {
	entries := map[string]trackedPREntry{}
	if rawList, ok := settings[sessionPullRequestsSettingKey].([]any); ok {
		for _, raw := range rawList {
			pr, ok := normalizePersistedPR(raw)
			if !ok {
				continue
			}
			prio := prTitlePriorityNone
			if pr.Title != "" {
				prio = prTitlePriorityStructured
			}
			applyPRSignal(entries, pullRequestSignal{
				parsedPullRequestURL: parsedPullRequestURL{
					key:      pr.Key,
					url:      pr.URL,
					provider: pr.Provider,
					host:     pr.Host,
					owner:    pr.Owner,
					repo:     pr.Repo,
					number:   pr.Number,
				},
				title:         pr.Title,
				titlePriority: prio,
				state:         pr.State,
				source:        pr.Source,
				seq:           pr.LastSeenSeq,
				updatedAt:     pr.UpdatedAt,
			}, false)
		}
	}
	return entries
}

func storedPRToTracked(row store.SessionPullRequest) (TrackedPullRequest, bool) {
	parsed, ok := parsePullRequestURL(row.URL)
	if !ok {
		return TrackedPullRequest{}, false
	}
	updatedAt := ""
	if !row.UpdatedAt.IsZero() {
		updatedAt = row.UpdatedAt.UTC().Format(time.RFC3339Nano)
	}
	return TrackedPullRequest{
		Key:         row.Key,
		URL:         parsed.url,
		Provider:    row.Provider,
		Host:        row.Host,
		Owner:       row.Owner,
		Repo:        row.Repo,
		Number:      row.Number,
		Title:       row.Title,
		State:       row.State,
		Source:      row.Source,
		LastSeenSeq: row.LastSeenSeq,
		UpdatedAt:   updatedAt,
	}, true
}

func entryToStoredPR(entry trackedPREntry) store.SessionPullRequest {
	var updatedAt time.Time
	if entry.pr.UpdatedAt != "" {
		if parsed, err := time.Parse(time.RFC3339Nano, entry.pr.UpdatedAt); err == nil {
			updatedAt = parsed.UTC()
		}
	}
	return store.SessionPullRequest{
		Key:           entry.pr.Key,
		URL:           entry.pr.URL,
		Provider:      entry.pr.Provider,
		Host:          entry.pr.Host,
		Owner:         entry.pr.Owner,
		Repo:          entry.pr.Repo,
		Number:        entry.pr.Number,
		Title:         entry.pr.Title,
		TitlePriority: entry.titlePriority,
		State:         entry.pr.State,
		Source:        entry.pr.Source,
		LastSeenSeq:   entry.pr.LastSeenSeq,
		UpdatedAt:     updatedAt,
	}
}

func legacySettingsMap(raw json.RawMessage) map[string]any {
	if len(raw) == 0 {
		return nil
	}
	var settings map[string]any
	if err := json.Unmarshal(raw, &settings); err != nil {
		return nil
	}
	return settings
}

func sessionWorktreeInfo(raw json.RawMessage) sessionWorktreeMeta {
	if len(raw) == 0 {
		return sessionWorktreeMeta{}
	}
	var rt struct {
		Harness struct {
			FolderWorkspace struct {
				Mode            string `json:"mode"`
				Branch          string `json:"branch"`
				PrimaryFolderID string `json:"primaryFolderId"`
			} `json:"folderWorkspace"`
		} `json:"harness"`
	}
	if err := json.Unmarshal(raw, &rt); err != nil {
		return sessionWorktreeMeta{}
	}
	fw := rt.Harness.FolderWorkspace
	return sessionWorktreeMeta{
		branch:          strings.TrimSpace(fw.Branch),
		isWorktree:      strings.EqualFold(strings.TrimSpace(fw.Mode), "worktree"),
		primaryFolderID: strings.TrimSpace(fw.PrimaryFolderID),
	}
}

func isDefaultBranchName(branch string) bool {
	switch strings.ToLower(strings.TrimSpace(branch)) {
	case "main", "master", "develop", "dev", "trunk", "staging", "production", "head":
		return true
	default:
		return false
	}
}

func (a *Adapter) publishPullRequestsUpdated(ctx context.Context, cluster, sessionID string) {
	if a == nil || a.store == nil || cluster == "" || sessionID == "" {
		return
	}
	pubCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
	defer cancel()
	if err := a.store.PublishEphemeral(pubCtx, assistant.Event{
		Cluster:   cluster,
		SessionID: sessionID,
		Type:      EventSessionPullRequests,
		Data:      json.RawMessage(`{}`),
	}); err != nil {
		klog.FromContext(pubCtx).V(4).Info("Failed to publish pull requests update event", "cluster", cluster, "sessionID", sessionID, "err", err)
	}
}

func (a *Adapter) syncSessionPullRequests(ctx context.Context, session assistant.Session, items []assistant.Item) {
	if a == nil || a.hooks == nil || a.hooks.Store == nil || len(items) == 0 {
		return
	}
	if IsHiddenChildSession(session.Settings) {
		return
	}
	stored, err := a.hooks.Store.ListSessionPullRequests(ctx, session.Scope.Cluster, session.Scope.Owner, session.ID, true)
	if err != nil {
		klog.FromContext(ctx).V(4).Info("Failed to list stored session pull requests", "cluster", session.Scope.Cluster, "agent", session.Scope.Owner, "sessionID", session.ID, "err", err)
		return
	}
	dismissed := map[string]bool{}
	entries := map[string]trackedPREntry{}
	for _, row := range stored {
		if row.Dismissed {
			dismissed[row.Key] = true
			continue
		}
		tracked, ok := storedPRToTracked(row)
		if !ok {
			continue
		}
		entries[row.Key] = trackedPREntry{
			pr:            tracked,
			titlePriority: row.TitlePriority,
		}
	}
	// Seed non-dismissed legacy settings entries in-memory only so short
	// commands like `gh pr merge 1412` can resolve PR numbers against them.
	if settings := legacySettingsMap(session.Settings); settings != nil {
		for key, legacy := range existingSessionPullRequests(settings) {
			if dismissed[key] {
				continue
			}
			if _, exists := entries[key]; !exists {
				entries[key] = legacy
			}
		}
	}

	touched := foldPullRequests(entries, items)
	if len(touched) == 0 {
		return
	}
	var upserts []store.SessionPullRequest
	for key := range touched {
		if dismissed[key] {
			continue
		}
		entry, ok := entries[key]
		if !ok {
			continue
		}
		upserts = append(upserts, entryToStoredPR(entry))
	}
	if len(upserts) == 0 {
		return
	}
	changed, err := a.hooks.Store.UpsertSessionPullRequests(ctx, session.Scope.Cluster, session.Scope.Owner, session.ID, upserts)
	if err != nil {
		klog.FromContext(ctx).V(4).Info("Failed to upsert session pull requests", "cluster", session.Scope.Cluster, "agent", session.Scope.Owner, "sessionID", session.ID, "err", err)
		return
	}
	if changed {
		a.publishPullRequestsUpdated(ctx, session.Scope.Cluster, session.ID)
	}
}

// RecordHarnessPRToolCall incrementally persists authoritative PR/MR tool calls
// executed through the harness MCP gateway and notifies live listeners.
func (a *Adapter) RecordHarnessPRToolCall(ctx context.Context, scope assistant.Scope, turn assistant.Turn, toolName string, args json.RawMessage, result string) {
	if a == nil || a.hooks == nil || a.hooks.Store == nil || a.engine == nil {
		return
	}
	if !isAuthoritativePRToolCall(toolName, "", extractPRCommandString(args)) {
		return
	}
	syncCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
	defer cancel()
	unlock := a.lockSessionProject(scope.Cluster, turn.SessionID)
	defer unlock()
	current, err := a.engine.Session(syncCtx, scope, system("system"), turn.SessionID)
	if err != nil || IsHiddenChildSession(current.Settings) {
		return
	}
	rawArgs := bytes.TrimSpace(args)
	var encodedArgs any
	switch {
	case len(rawArgs) == 0:
		encodedArgs = json.RawMessage(`{}`)
	case json.Valid(rawArgs):
		encodedArgs = json.RawMessage(rawArgs)
	default:
		encodedArgs = string(rawArgs)
	}
	data, err := json.Marshal(map[string]any{
		"name":      toolName,
		"arguments": encodedArgs,
	})
	if err != nil {
		return
	}
	item := assistant.Item{
		Seq:       current.ItemSeq,
		Type:      assistant.ItemToolCall,
		Status:    assistant.ItemCompleted,
		Content:   result,
		Data:      data,
		UpdatedAt: time.Now().UTC(),
	}
	a.syncSessionPullRequests(syncCtx, current, []assistant.Item{item})
}

func codePRState(obj map[string]any) string {
	status, _ := obj["status"].(map[string]any)
	if status == nil {
		return ""
	}
	if merged, ok := status["merged"].(bool); ok && merged {
		return "merged"
	}
	phase, _ := status["phase"].(string)
	switch strings.ToLower(strings.TrimSpace(phase)) {
	case "merged":
		return "merged"
	case "closed":
		return "closed"
	case "open":
		if draft, ok := status["draft"].(bool); ok && draft {
			return "draft"
		}
		return "open"
	default:
		if state := normalizePRState(status["state"]); state != "" {
			if state == "open" {
				if draft, ok := status["draft"].(bool); ok && draft {
					return "draft"
				}
			}
			return state
		}
		return ""
	}
}

func (a *Adapter) fetchCodePRs(ctx context.Context, workspaceConfig *rest.Config) ([]codePRRecord, bool) {
	enrichCtx, cancel := context.WithTimeout(ctx, codePREnrichTimeout)
	defer cancel()
	dyn, err := dynamic.NewForConfig(workspaceConfig)
	if err != nil {
		return nil, false
	}
	var records []codePRRecord
	cont := ""
	complete := true
	for page := 0; page < codePRMaxPages; page++ {
		list, err := dyn.Resource(codePullRequestsGVR).List(enrichCtx, metav1.ListOptions{
			Limit:    codePRListLimit,
			Continue: cont,
		})
		if err != nil || list == nil {
			if page == 0 {
				return nil, false
			}
			complete = false
			break
		}
		for _, item := range list.Items {
			rawURL, _, _ := unstructured.NestedString(item.Object, "status", "url")
			parsed, ok := parsePullRequestURL(rawURL)
			if !ok {
				continue
			}
			title, _, _ := unstructured.NestedString(item.Object, "spec", "title")
			title = cleanSingleLinePR(title, maxPRTitleRunes)
			state := codePRState(item.Object)
			branch, _, _ := unstructured.NestedString(item.Object, "spec", "branch")
			branch = strings.TrimSpace(branch)
			repoRef, _, _ := unstructured.NestedString(item.Object, "spec", "repositoryRef")
			repoRef = strings.TrimSpace(repoRef)
			updatedAt := ""
			if ts, _, _ := unstructured.NestedString(item.Object, "status", "lastObserved"); ts != "" {
				updatedAt = ts
			} else if ct := item.GetCreationTimestamp(); !ct.IsZero() {
				updatedAt = ct.UTC().Format(time.RFC3339Nano)
			}
			records = append(records, codePRRecord{
				parsed:    parsed,
				title:     title,
				state:     state,
				branch:    branch,
				repoRef:   repoRef,
				updatedAt: updatedAt,
			})
		}
		cont = list.GetContinue()
		if cont == "" {
			break
		}
	}
	return records, complete
}

func (a *Adapter) listCodePRsCached(ctx context.Context, cluster string, workspaceConfig *rest.Config) []codePRRecord {
	if workspaceConfig == nil {
		return nil
	}
	if a == nil {
		records, _ := a.fetchCodePRs(ctx, workspaceConfig)
		return records
	}
	cacheKey := cluster + "\x00" + workspaceConfig.Host
	now := time.Now()
	a.codePRCacheMu.Lock()
	if entry, ok := a.codePRCache[cacheKey]; ok && now.Before(entry.expiresAt) {
		records := entry.records
		a.codePRCacheMu.Unlock()
		return records
	}
	a.codePRCacheMu.Unlock()

	ch := a.codePRFlight.DoChan(cacheKey, func() (any, error) {
		fetchNow := time.Now()
		a.codePRCacheMu.Lock()
		if entry, ok := a.codePRCache[cacheKey]; ok && fetchNow.Before(entry.expiresAt) {
			records := entry.records
			a.codePRCacheMu.Unlock()
			return records, nil
		}
		a.codePRCacheMu.Unlock()

		records, complete := a.fetchCodePRs(context.WithoutCancel(ctx), workspaceConfig)
		if complete {
			doneAt := time.Now()
			a.codePRCacheMu.Lock()
			if a.codePRCache == nil {
				a.codePRCache = map[string]codePRCacheEntry{}
			}
			if len(a.codePRCache) >= codePRCacheMaxEntries {
				for k, v := range a.codePRCache {
					if !doneAt.Before(v.expiresAt) {
						delete(a.codePRCache, k)
					}
				}
			}
			if len(a.codePRCache) >= codePRCacheMaxEntries {
				var oldestKey string
				var oldestExp time.Time
				for k, v := range a.codePRCache {
					if oldestKey == "" || v.expiresAt.Before(oldestExp) {
						oldestKey = k
						oldestExp = v.expiresAt
					}
				}
				if oldestKey != "" {
					delete(a.codePRCache, oldestKey)
				}
			}
			a.codePRCache[cacheKey] = codePRCacheEntry{
				expiresAt: doneAt.Add(codePRCacheTTL),
				records:   records,
			}
			a.codePRCacheMu.Unlock()
		}
		return records, nil
	})
	select {
	case <-ctx.Done():
		return nil
	case res := <-ch:
		records, _ := res.Val.([]codePRRecord)
		return records
	}
}

func (a *Adapter) enrichPRsFromCode(ctx context.Context, cluster string, workspaceConfig *rest.Config, entries map[string]trackedPREntry, dismissed map[string]bool, wt sessionWorktreeMeta) {
	discoverByBranch := wt.isWorktree && wt.branch != "" && !isDefaultBranchName(wt.branch)
	if workspaceConfig == nil || (len(entries) == 0 && !discoverByBranch) {
		return
	}
	records := a.listCodePRsCached(ctx, cluster, workspaceConfig)
	if len(records) == 0 {
		return
	}
	trackedRepos := map[string]bool{}
	for _, entry := range entries {
		if entry.pr.Owner != "" && entry.pr.Repo != "" {
			trackedRepos[strings.ToLower(entry.pr.Owner+"/"+entry.pr.Repo)] = true
		}
	}
	applyRecord := func(rec codePRRecord) {
		prio := prTitlePriorityNone
		if rec.title != "" {
			prio = prTitlePriorityStructured
		}
		applyPRSignal(entries, pullRequestSignal{
			parsedPullRequestURL: rec.parsed,
			title:                rec.title,
			titlePriority:        prio,
			state:                rec.state,
			source:               "code",
			updatedAt:            rec.updatedAt,
		}, false)
	}
	matchesRepo := func(rec codePRRecord) bool {
		if trackedRepos[strings.ToLower(rec.parsed.owner+"/"+rec.parsed.repo)] {
			return true
		}
		if wt.primaryFolderID != "" {
			return strings.EqualFold(rec.parsed.repo, wt.primaryFolderID) || strings.EqualFold(rec.repoRef, wt.primaryFolderID)
		}
		return false
	}

	var candidates []codePRRecord
	for _, rec := range records {
		if dismissed[rec.parsed.key] {
			continue
		}
		if _, tracked := entries[rec.parsed.key]; tracked {
			applyRecord(rec)
			continue
		}
		if discoverByBranch && rec.branch == wt.branch {
			candidates = append(candidates, rec)
		}
	}
	if len(candidates) == 1 {
		cand := candidates[0]
		if strings.HasPrefix(wt.branch, "railgrid/") || matchesRepo(cand) || (wt.primaryFolderID == "" && len(trackedRepos) == 0) {
			applyRecord(cand)
		}
	} else if len(candidates) > 1 {
		for _, cand := range candidates {
			if matchesRepo(cand) {
				applyRecord(cand)
			}
		}
	}
}

// ListSessionPullRequests returns the authoritative, deduplicated pull requests
// associated with sessionID, whether the viewer may dismiss items, combining
// normalized store rows, non-dismissed valid legacy session settings, and
// best-effort live code.railgrid.ai status.
func (a *Adapter) ListSessionPullRequests(ctx context.Context, scope assistant.Scope, viewer assistant.Viewer, workspaceConfig *rest.Config, sessionID string) ([]TrackedPullRequest, bool, error) {
	sess, err := a.engine.Session(ctx, scope, viewer, sessionID)
	if err != nil {
		return nil, false, err
	}
	if IsHiddenChildSession(sess.Settings) {
		return []TrackedPullRequest{}, false, nil
	}
	canDismiss := a.hooks != nil && a.hooks.Store != nil && a.policy(scope).MayAct(viewer, sess)
	dismissed := map[string]bool{}
	entries := map[string]trackedPREntry{}
	if a.hooks != nil && a.hooks.Store != nil {
		stored, err := a.hooks.Store.ListSessionPullRequests(ctx, scope.Cluster, scope.Owner, sessionID, true)
		if err != nil {
			return nil, false, err
		}
		for _, row := range stored {
			if row.Dismissed {
				dismissed[row.Key] = true
				continue
			}
			tracked, ok := storedPRToTracked(row)
			if !ok {
				continue
			}
			entries[row.Key] = trackedPREntry{
				pr:            tracked,
				titlePriority: row.TitlePriority,
			}
		}
	}
	if settings := legacySettingsMap(sess.Settings); settings != nil {
		for key, legacy := range existingSessionPullRequests(settings) {
			if dismissed[key] {
				continue
			}
			if _, exists := entries[key]; !exists {
				entries[key] = legacy
			}
		}
	}
	a.enrichPRsFromCode(ctx, scope.Cluster, workspaceConfig, entries, dismissed, sessionWorktreeInfo(sess.RuntimeState))
	return sortedCappedPRs(entries), canDismiss, nil
}

// DismissSessionPullRequest records a tombstone hiding prKey from sessionID so
// later turns and live code enrichment do not resurrect it.
func (a *Adapter) DismissSessionPullRequest(ctx context.Context, scope assistant.Scope, viewer assistant.Viewer, sessionID, prKey string) error {
	sess, err := a.engine.Session(ctx, scope, viewer, sessionID)
	if err != nil {
		return err
	}
	if IsHiddenChildSession(sess.Settings) || !a.policy(scope).MayAct(viewer, sess) {
		return assistantengine.ErrForbidden
	}
	prKey = strings.TrimSpace(prKey)
	if !isValidPullRequestKey(prKey) {
		return fmt.Errorf("%w: invalid pull request key", assistantengine.ErrInvalid)
	}
	if a.hooks == nil || a.hooks.Store == nil {
		return fmt.Errorf("%w: agents store is not configured", assistantengine.ErrInvalid)
	}
	if err := a.hooks.Store.DismissSessionPullRequest(ctx, scope.Cluster, scope.Owner, sessionID, store.SessionPullRequest{Key: prKey}); err != nil {
		return err
	}
	a.publishPullRequestsUpdated(ctx, scope.Cluster, sessionID)
	return nil
}
