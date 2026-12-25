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
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"reflect"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode"

	"k8s.io/klog/v2"

	"github.com/railgrid/railgrid/pkg/addons/ai/assistant"
	assistantstore "github.com/railgrid/railgrid/pkg/addons/ai/assistant/store"
)

const (
	sessionPullRequestsSettingKey = "pullRequests"
	maxTrackedPullRequests        = 50
	bulkPRListThreshold           = 3
	maxPRTitleRunes               = 256
	maxPRJSONDepth                = 6

	prTitlePriorityNone       = 0
	prTitlePriorityLink       = 1
	prTitlePriorityStructured = 2
)

// TrackedPullRequest mirrors portal/src/agentkit/thread/pullRequests.ts and is
// persisted in session.Settings["pullRequests"] so older PRs survive snapshot
// pagination and reloads.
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
	seq           int64
	updatedAt     string
}

type trackedPREntry struct {
	pr            TrackedPullRequest
	titlePriority int
}

var (
	githubPullPathRe      = regexp.MustCompile(`^/([^/]+)/([^/]+)/pull/(\d+)(?:/(?:files|commits|checks|changes|diff|conversation|conflicts)(?:/.*)?)?/?$`)
	gitlabMRPathRe        = regexp.MustCompile(`^/(.+)/([^/]+)/-/merge_requests/(\d+)(?:/(?:diffs|commits|pipelines|reports|builds|edit)(?:/.*)?)?/?$`)
	bitbucketPRPathRe     = regexp.MustCompile(`^/([^/]+)/([^/]+)/pull-requests/(\d+)(?:/(?:diff|commits|overview|activity|tasks)(?:/.*)?)?/?$`)
	markdownPRLinkRe      = regexp.MustCompile(`\[([^\]\n]{1,300})\]\((https?://[^\s)<>"]+)\)`)
	barePRURLRe           = regexp.MustCompile(`https?://[^\s<>()"'` + "`" + `]+`)
	jsonFenceRe           = regexp.MustCompile("(?i)```(?:json)?\\s*([\\s\\S]*?)```")
	ghMutationOutcomeRe   = regexp.MustCompile(`(?im)\b(merged|closed|reopened)\s+pull\s+request\s+(?:([A-Za-z0-9._-]+/[A-Za-z0-9._-]+))?#(\d+)(?:\s+\(([^\r\n]+)\))?[ \t\r]*$`)
	ghReadyOutcomeRe      = regexp.MustCompile(`(?i)\bmarked\s+pull\s+request\s+(?:([A-Za-z0-9._-]+/[A-Za-z0-9._-]+))?#(\d+)\s+as\s+(?:ready\s+for\s+review|"ready\s+for\s+review")`)
	ghReadyBangRe         = regexp.MustCompile(`✓\s*Pull\s+request\s+(?:([A-Za-z0-9._-]+/[A-Za-z0-9._-]+))?#(\d+)\s+is\s+marked\s+as\s+"ready\s+for\s+review"`)
	ghPrCreateCmdRe       = regexp.MustCompile(`(?i)\bgh\s+pr\s+create\b`)
	ghPrListCmdRe         = regexp.MustCompile(`(?i)\bgh\s+pr\s+list\b`)
	ghPrMutationCmdRe     = regexp.MustCompile(`(?i)\bgh\s+pr\s+(merge|close|reopen|ready)\b([^;&|\n]*)`)
	ghMutationAutoMergeRe = regexp.MustCompile(`(?i)\bauto-merge\b|--auto\b`)
	ghMutationErrorRe     = regexp.MustCompile(`(?i)\b(?:error|failed|aborted|cannot|could not|denied)\b`)
	ghMutationNumberRe    = regexp.MustCompile(`^\s+#?(\d+)(?:\s|$)`)
	ghViewLineRe          = regexp.MustCompile(`^([a-zA-Z_-]+):\s*(.+)$`)
	numericLabelRe        = regexp.MustCompile(`^[#!]?\d+$`)
	prLabelNumberRe       = regexp.MustCompile(`(?i)^(?:pr|mr|pull request|merge request)\s*[#!]?\d+$`)
	ownerRepoNumberRe     = regexp.MustCompile(`^[^/\s]+/[^/\s]+[#!]?\d+$`)
	whitespaceCollapseRe  = regexp.MustCompile(`\s+`)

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

func (a *Adapter) syncSessionPullRequests(ctx context.Context, session assistant.Session, turn assistant.Turn) {
	if a.store == nil || a.engine == nil {
		return
	}
	if _, isSQ := parseSideQuestionSettings(session.Settings); isSQ {
		return
	}
	syncCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	// Share the per-session settings lock with syncSessionProjects so concurrent
	// turn-end writes never clobber each other's session.Settings keys.
	unlock := a.lockSessionProject(session.Scope.Cluster, session.ID)
	defer unlock()
	current, err := a.engine.Session(syncCtx, session.Scope, system("system"), session.ID)
	if err != nil || current.ItemSeq <= 0 {
		return
	}
	if _, isSQ := parseSideQuestionSettings(current.Settings); isSQ {
		return
	}
	items, err := a.turnItems(syncCtx, session.Scope.Cluster, session.ID, turn.ID, current.ItemSeq)
	if err != nil || len(items) == 0 {
		return
	}
	nextRaw, changed := mergeSessionPullRequestsSettings(current.Settings, items)
	if !changed {
		return
	}
	if _, err := a.engine.EditSession(syncCtx, current.Scope, system("system"), current.ID, assistantstore.SessionUpdate{
		Settings: nextRaw,
	}); err != nil {
		klog.FromContext(syncCtx).V(4).Info("Failed to sync session pull requests settings", "cluster", current.Scope.Cluster, "sessionID", current.ID, "err", err)
	}
}

func (a *Adapter) turnItems(ctx context.Context, cluster, sessionID, turnID string, itemSeq int64) ([]assistant.Item, error) {
	const pageLimit = 200
	before := itemSeq + 1
	var reversedPages [][]assistant.Item
	seenTurn := false
	for {
		items, err := a.store.ListItems(ctx, cluster, sessionID, assistantstore.ListOptions{
			Before: before,
			Limit:  pageLimit,
		})
		if err != nil || len(items) == 0 {
			return flattenReversedItemPages(reversedPages), err
		}
		var pageItems []assistant.Item
		for _, item := range items {
			if item.TurnID != turnID {
				continue
			}
			seenTurn = true
			pageItems = append(pageItems, item)
		}
		if len(pageItems) > 0 {
			reversedPages = append(reversedPages, pageItems)
		}
		firstSeq := items[0].Seq
		oldestTurn := items[0].TurnID
		if len(items) < pageLimit || firstSeq <= 1 || firstSeq >= before || (seenTurn && oldestTurn != "" && oldestTurn != turnID) {
			break
		}
		before = firstSeq
	}
	return flattenReversedItemPages(reversedPages), nil
}

func flattenReversedItemPages(pages [][]assistant.Item) []assistant.Item {
	if len(pages) == 0 {
		return nil
	}
	total := 0
	for _, p := range pages {
		total += len(p)
	}
	out := make([]assistant.Item, 0, total)
	for i := len(pages) - 1; i >= 0; i-- {
		out = append(out, pages[i]...)
	}
	sort.SliceStable(out, func(i, j int) bool {
		return out[i].Seq < out[j].Seq
	})
	return out
}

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

func parsePullRequestURL(rawURL string) (parsedPullRequestURL, bool) {
	cleaned := stripTrailingURLPunctuation(strings.TrimSpace(rawURL))
	if cleaned == "" || (!strings.HasPrefix(cleaned, "http://") && !strings.HasPrefix(cleaned, "https://")) {
		return parsedPullRequestURL{}, false
	}
	u, err := url.Parse(cleaned)
	if err != nil {
		return parsedPullRequestURL{}, false
	}
	scheme := strings.ToLower(u.Scheme)
	if scheme != "http" && scheme != "https" {
		return parsedPullRequestURL{}, false
	}
	host := strings.ToLower(u.Host)
	if host == "" {
		return parsedPullRequestURL{}, false
	}

	path := u.Path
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
		LastSeenSeq: lastSeenSeq,
		UpdatedAt:   updatedAt,
	}, true
}

func applyPRSignal(entries map[string]trackedPREntry, sig pullRequestSignal, onlyExisting bool) {
	existing, found := entries[sig.key]
	if !found && onlyExisting {
		return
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
		if sig.seq > 0 {
			pr.LastSeenSeq = sig.seq
		}
		if sig.updatedAt != "" {
			pr.UpdatedAt = sig.updatedAt
		}
		entries[sig.key] = trackedPREntry{pr: pr, titlePriority: prio}
		return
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
	if sig.seq > next.LastSeenSeq {
		next.LastSeenSeq = sig.seq
	}
	if sig.updatedAt != "" && (next.UpdatedAt == "" || sig.updatedAt >= next.UpdatedAt) {
		next.UpdatedAt = sig.updatedAt
	}
	entries[sig.key] = trackedPREntry{pr: next, titlePriority: nextPrio}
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

func extractPRTextSignals(text string, seq int64, updatedAt string) []pullRequestSignal {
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
			seq:                  seq,
			updatedAt:            updatedAt,
		})
	}
	return out
}

func extractPRCommandString(args any) string {
	switch v := args.(type) {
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
	if strings.HasSuffix(lowerTool, "list_pull_requests") || strings.HasSuffix(lowerTool, "list_pullrequests") {
		return true
	}
	return ghPrListCmdRe.MatchString(command)
}

func tokenizeShellWords(command string) []string {
	var tokens []string
	i := 0
	for i < len(command) {
		for i < len(command) && unicode.IsSpace(rune(command[i])) {
			i++
		}
		if i >= len(command) {
			break
		}
		var quote byte
		var tok strings.Builder
		for i < len(command) {
			ch := command[i]
			if quote != 0 {
				if ch == '\\' && quote == '"' && i+1 < len(command) {
					tok.WriteByte(command[i+1])
					i += 2
					continue
				}
				if ch == quote {
					quote = 0
					i++
					continue
				}
				tok.WriteByte(ch)
				i++
				continue
			}
			if ch == '"' || ch == '\'' {
				quote = ch
				i++
				continue
			}
			if ch == '\\' && i+1 < len(command) {
				tok.WriteByte(command[i+1])
				i += 2
				continue
			}
			if unicode.IsSpace(rune(ch)) {
				break
			}
			tok.WriteByte(ch)
			i++
		}
		if tok.Len() > 0 {
			tokens = append(tokens, tok.String())
		}
	}
	return tokens
}

func parseGhPrCreateArgs(command string) (title string, draft bool, ok bool) {
	if !ghPrCreateCmdRe.MatchString(command) {
		return "", false, false
	}
	tokens := tokenizeShellWords(command)
	for i := 0; i < len(tokens); i++ {
		tok := tokens[i]
		switch {
		case tok == "--draft" || tok == "-d":
			draft = true
		case (tok == "--title" || tok == "-t") && i+1 < len(tokens):
			if cleaned := cleanSingleLinePR(tokens[i+1], maxPRTitleRunes); cleaned != "" {
				title = cleaned
			}
			i++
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
						seq:                  seq,
						updatedAt:            updatedAt,
					})
				}
			}
		}
	}
	return out
}

func processPRToolCall(entries map[string]trackedPREntry, toolName string, args any, rawContent string, completed, failed bool, seq int64, updatedAt string) {
	command := extractPRCommandString(args)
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
						seq:                  seq,
						updatedAt:            updatedAt,
					})
				}
			}
			signals = append(signals, extractGhMutationSignals(entries, command, content, seq, updatedAt)...)
		}
	}

	signals = append(signals, extractPRTextSignals(prArgsText(args), seq, updatedAt)...)
	if !failed {
		signals = append(signals, extractPRTextSignals(content, seq, updatedAt)...)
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
		applyPRSignal(entries, sig, onlyExisting)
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

func foldPullRequests(entries map[string]trackedPREntry, items []assistant.Item) {
	ordered := make([]assistant.Item, len(items))
	copy(ordered, items)
	sort.SliceStable(ordered, func(i, j int) bool {
		return ordered[i].Seq < ordered[j].Seq
	})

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
			for _, sig := range extractPRTextSignals(item.Content, seq, updatedAt) {
				applyPRSignal(entries, sig, false)
			}
		case assistant.ItemToolCall:
			errFlag, _ := data["error"].(bool)
			failed := item.Status == assistant.ItemFailed || errFlag
			completed := item.Status == assistant.ItemCompleted
			toolName, _ := data["name"].(string)
			processPRToolCall(entries, toolName, data["arguments"], item.Content, completed, failed, seq, updatedAt)
		case "subagent":
			if prompt, ok := data["prompt"].(string); ok {
				for _, sig := range extractPRTextSignals(prompt, seq, updatedAt) {
					applyPRSignal(entries, sig, false)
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
						processPRToolCall(entries, stepName, step["args"], stepResult, stepCompleted, stepFailed, seq, updatedAt)
					} else {
						text, _ := step["text"].(string)
						if text == "" {
							text, _ = step["content"].(string)
						}
						for _, sig := range extractPRTextSignals(text, seq, updatedAt) {
							applyPRSignal(entries, sig, false)
						}
					}
				}
			}
			finalText, _ := data["final"].(string)
			if finalText == "" {
				finalText = item.Content
			}
			for _, sig := range extractPRTextSignals(finalText, seq, updatedAt) {
				applyPRSignal(entries, sig, false)
			}
		}
	}
}

func existingSessionPullRequests(settings map[string]any) ([]TrackedPullRequest, map[string]trackedPREntry) {
	entries := map[string]trackedPREntry{}
	var prev []TrackedPullRequest
	if rawList, ok := settings[sessionPullRequestsSettingKey].([]any); ok {
		for _, raw := range rawList {
			pr, ok := normalizePersistedPR(raw)
			if !ok {
				continue
			}
			prev = append(prev, pr)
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
				seq:           pr.LastSeenSeq,
				updatedAt:     pr.UpdatedAt,
			}, false)
		}
	}
	return prev, entries
}

func mergeSessionPullRequestsSettings(raw json.RawMessage, items []assistant.Item) (json.RawMessage, bool) {
	if len(items) == 0 {
		return nil, false
	}
	settings := map[string]any{}
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &settings); err != nil || settings == nil {
			settings = map[string]any{}
		}
	}
	prev, entries := existingSessionPullRequests(settings)
	foldPullRequests(entries, items)
	if len(entries) == 0 {
		return nil, false
	}
	next := sortedCappedPRs(entries)
	if reflect.DeepEqual(prev, next) {
		return nil, false
	}
	settings[sessionPullRequestsSettingKey] = next
	encoded, err := json.Marshal(settings)
	if err != nil {
		return nil, false
	}
	return encoded, true
}
