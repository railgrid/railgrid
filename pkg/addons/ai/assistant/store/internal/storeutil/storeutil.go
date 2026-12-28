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

// Package storeutil is what the store implementations share so they cannot
// disagree: argument validation and defaults, id generation, the session
// cursor, and the in-process watcher fan-out.
package storeutil

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/google/uuid"

	"github.com/railgrid/railgrid/pkg/addons/ai/assistant"
	"github.com/railgrid/railgrid/pkg/addons/ai/assistant/store"
)

// NewID returns a fresh object id.
func NewID() string { return uuid.NewString() }

// Now is the store clock: UTC at microsecond precision, which is what
// Postgres keeps, so both stores hand back identical timestamps.
func Now() time.Time { return Truncate(time.Now()) }

// Truncate brings a time to the store's precision.
func Truncate(t time.Time) time.Time {
	if t.IsZero() {
		return t
	}
	return t.UTC().Truncate(time.Microsecond)
}

func invalid(format string, args ...any) error {
	return fmt.Errorf("%w: %s", store.ErrInvalid, fmt.Sprintf(format, args...))
}

// Required checks named non-empty strings, in the order given.
func Required(pairs ...string) error {
	for i := 0; i+1 < len(pairs); i += 2 {
		if strings.TrimSpace(pairs[i+1]) == "" {
			return invalid("%s is required", pairs[i])
		}
	}
	return nil
}

// Scope validates a scope.
func Scope(scope assistant.Scope) error {
	if err := scope.Validate(); err != nil {
		return fmt.Errorf("%w: %v", store.ErrInvalid, err)
	}
	return nil
}

// Session validates a new session and fills its defaults.
func Session(s assistant.Session) (assistant.Session, error) {
	if err := Scope(s.Scope); err != nil {
		return s, err
	}
	if err := Required("created by", s.CreatedBy); err != nil {
		return s, err
	}
	switch s.Visibility {
	case "":
		s.Visibility = assistant.VisibilityPrivate
	case assistant.VisibilityPrivate, assistant.VisibilityShared:
	default:
		return s, invalid("unknown visibility %q", s.Visibility)
	}
	if s.ID == "" {
		s.ID = NewID()
	}
	if err := JSON("settings", s.Settings); err != nil {
		return s, err
	}
	if err := JSON("runtime state", s.RuntimeState); err != nil {
		return s, err
	}
	s.Title = SanitizeText(s.Title)
	s.Settings = SanitizeJSON(s.Settings)
	s.RuntimeState = SanitizeJSON(s.RuntimeState)
	s.EventSeq, s.ItemSeq = 0, 0
	return s, nil
}

// SessionUpdate validates a partial update and returns a sanitized copy.
func SessionUpdate(u store.SessionUpdate) (store.SessionUpdate, error) {
	if u.Visibility != nil {
		if err := Visibility(*u.Visibility); err != nil {
			return u, err
		}
	}
	if err := JSON("settings", u.Settings); err != nil {
		return u, err
	}
	if u.Settings != nil && len(u.SettingsPatch) > 0 {
		return u, invalid("settings and settings patch cannot both be set")
	}
	if len(u.SettingsPatch) > 0 {
		if err := JSON("settings patch", u.SettingsPatch); err != nil {
			return u, err
		}
		var obj map[string]any
		if err := json.Unmarshal(u.SettingsPatch, &obj); err != nil || obj == nil {
			return u, invalid("settings patch must be a JSON object")
		}
	}
	if err := JSON("runtime state", u.RuntimeState); err != nil {
		return u, err
	}
	if u.Title != nil {
		title := SanitizeText(*u.Title)
		u.Title = &title
	}
	u.Settings = SanitizeJSON(u.Settings)
	u.SettingsPatch = SanitizeJSON(u.SettingsPatch)
	u.RuntimeState = SanitizeJSON(u.RuntimeState)
	return u, nil
}

// Visibility validates a session visibility value.
func Visibility(v assistant.Visibility) error {
	switch v {
	case assistant.VisibilityPrivate, assistant.VisibilityShared:
		return nil
	default:
		return invalid("unknown visibility %q", v)
	}
}

// ListSessionsOptions validates session listing filters.
func ListSessionsOptions(opts store.ListSessionsOptions) error {
	if opts.Visibility != "" {
		return Visibility(opts.Visibility)
	}
	return nil
}

// SettingsMatch reports whether raw JSON object settings contains every key
// in match with an equal string value.
func SettingsMatch(raw json.RawMessage, match map[string]string) bool {
	if len(match) == 0 {
		return true
	}
	if len(raw) == 0 {
		return false
	}
	var obj map[string]any
	if err := json.Unmarshal(raw, &obj); err != nil || obj == nil {
		return false
	}
	for k, want := range match {
		got, ok := obj[k].(string)
		if !ok || got != want {
			return false
		}
	}
	return true
}

// IsHiddenSession reports whether raw JSON object settings marks the session
// as hidden (top-level boolean property "hidden": true).
func IsHiddenSession(raw json.RawMessage) bool {
	if len(raw) == 0 {
		return false
	}
	var obj map[string]any
	if err := json.Unmarshal(raw, &obj); err != nil || obj == nil {
		return false
	}
	hidden, ok := obj["hidden"].(bool)
	return ok && hidden
}

// Search bounds shared by the memory and Postgres stores so both behave
// identically.
const (
	MaxSearchQueryRunes    = 512
	MaxSearchTokens        = 12
	SearchSnippetMaxRunes  = 140
	MaxIndexedTitleRunes   = 4096
	MaxIndexedContentRunes = 200000
)

// IsSearchableItemType reports whether transcript items of type t are searched
// by ListSessionsOptions.Query.
func IsSearchableItemType(t assistant.ItemType) bool {
	return t == assistant.ItemUserMessage || t == assistant.ItemAgentMessage
}

// TruncateRunes returns s shortened to at most maxRunes Unicode code points,
// matching Postgres left(text, n).
func TruncateRunes(s string, maxRunes int) string {
	if maxRunes <= 0 {
		return ""
	}
	if len(s) <= maxRunes {
		return s
	}
	count := 0
	for i := range s {
		if count == maxRunes {
			return s[:i]
		}
		count++
	}
	return s
}

// NormalizeSearchQuery trims surrounding whitespace and caps the query length
// at MaxSearchQueryRunes.
func NormalizeSearchQuery(raw string) string {
	q := strings.TrimSpace(raw)
	if q == "" {
		return ""
	}
	if utf8.RuneCountInString(q) > MaxSearchQueryRunes {
		q = strings.TrimSpace(TruncateRunes(q, MaxSearchQueryRunes))
	}
	return q
}

func isAlnum(r rune) bool {
	return unicode.IsLetter(r) || unicode.IsNumber(r)
}

// TokenizeAlnum splits text into lowercased alphanumeric tokens, matching
// Postgres to_tsvector('simple', regexp_replace(..., '[^[:alnum:]]+', ' ', 'g')).
func TokenizeAlnum(text string) []string {
	var out []string
	var buf strings.Builder
	for _, r := range text {
		if isAlnum(r) {
			buf.WriteRune(unicode.ToLower(r))
			continue
		}
		if buf.Len() > 0 {
			out = append(out, buf.String())
			buf.Reset()
		}
	}
	if buf.Len() > 0 {
		out = append(out, buf.String())
	}
	return out
}

// SearchTokens returns up to MaxSearchTokens deduplicated lowercase
// alphanumeric tokens extracted from query in order of appearance.
func SearchTokens(query string) []string {
	raw := TokenizeAlnum(query)
	if len(raw) == 0 {
		return nil
	}
	seen := make(map[string]struct{}, len(raw))
	out := make([]string, 0, min(len(raw), MaxSearchTokens))
	for _, tok := range raw {
		if _, ok := seen[tok]; ok {
			continue
		}
		seen[tok] = struct{}{}
		out = append(out, tok)
		if len(out) >= MaxSearchTokens {
			break
		}
	}
	return out
}

// MatchesToken reports whether text contains an alphanumeric token starting
// with tok (already lowercased).
func MatchesToken(text, tok string) bool {
	if tok == "" {
		return true
	}
	for _, candidate := range TokenizeAlnum(text) {
		if strings.HasPrefix(candidate, tok) {
			return true
		}
	}
	return false
}

// MatchesAllTokens reports whether every token in tokens prefix-matches some
// alphanumeric token in text.
func MatchesAllTokens(text string, tokens []string) bool {
	if len(tokens) == 0 {
		return false
	}
	docTokens := TokenizeAlnum(text)
	if len(docTokens) == 0 {
		return false
	}
	for _, tok := range tokens {
		found := false
		for _, candidate := range docTokens {
			if strings.HasPrefix(candidate, tok) {
				found = true
				break
			}
		}
		if !found {
			return false
		}
	}
	return true
}

// MatchesAnyToken reports whether at least one token in tokens prefix-matches
// some alphanumeric token in text.
func MatchesAnyToken(text string, tokens []string) bool {
	if len(tokens) == 0 {
		return false
	}
	for _, candidate := range TokenizeAlnum(text) {
		for _, tok := range tokens {
			if strings.HasPrefix(candidate, tok) {
				return true
			}
		}
	}
	return false
}

func collapseWhitespace(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	inSpace := false
	for _, r := range s {
		if unicode.IsSpace(r) {
			if b.Len() > 0 {
				inSpace = true
			}
			continue
		}
		if inSpace {
			b.WriteByte(' ')
			inSpace = false
		}
		b.WriteRune(r)
	}
	return b.String()
}

func runesHasPrefix(haystack, needle []rune) bool {
	if len(needle) > len(haystack) {
		return false
	}
	for i := range needle {
		if haystack[i] != needle[i] {
			return false
		}
	}
	return true
}

func findMatchSpan(lowerRunes []rune, query string, tokens []string) (start, end int, ok bool) {
	if len(tokens) > 0 {
		tokRunes := make([][]rune, len(tokens))
		for i, t := range tokens {
			tokRunes[i] = []rune(t)
		}
		for i := 0; i < len(lowerRunes); {
			if !isAlnum(lowerRunes[i]) {
				i++
				continue
			}
			j := i
			for j < len(lowerRunes) && isAlnum(lowerRunes[j]) {
				j++
			}
			word := lowerRunes[i:j]
			for _, tr := range tokRunes {
				if runesHasPrefix(word, tr) {
					return i, i + len(tr), true
				}
			}
			i = j
		}
	}
	qRunes := []rune(strings.ToLower(NormalizeSearchQuery(query)))
	if len(qRunes) == 0 || len(qRunes) > len(lowerRunes) {
		return 0, 0, false
	}
	for i := 0; i <= len(lowerRunes)-len(qRunes); i++ {
		if runesHasPrefix(lowerRunes[i:], qRunes) {
			return i, i + len(qRunes), true
		}
	}
	return 0, 0, false
}

// ExtractSnippet returns a plain-text excerpt of up to maxRunes (excluding
// ellipses) centered near the earliest match of query in content.
func ExtractSnippet(content, query string, maxRunes int) string {
	collapsed := collapseWhitespace(content)
	if collapsed == "" {
		return ""
	}
	if maxRunes <= 0 {
		maxRunes = SearchSnippetMaxRunes
	}
	runes := []rune(collapsed)
	if len(runes) <= maxRunes {
		return collapsed
	}
	lowerRunes := make([]rune, len(runes))
	for i, r := range runes {
		lowerRunes[i] = unicode.ToLower(r)
	}
	matchStart, matchEnd, found := findMatchSpan(lowerRunes, query, SearchTokens(query))
	start, end := 0, maxRunes
	if found {
		lead := maxRunes / 3
		start = max(0, matchStart-lead)
		end = start + maxRunes
		if end > len(runes) {
			end = len(runes)
			start = max(0, end-maxRunes)
		}
		if start > 0 && runes[start-1] != ' ' && runes[start] != ' ' {
			limit := min(matchStart, start+24)
			for i := start; i < limit; i++ {
				if runes[i] == ' ' {
					start = i + 1
					break
				}
			}
		}
		if end < len(runes) && runes[end] != ' ' && runes[end-1] != ' ' {
			minEnd := max(matchEnd, end-24)
			for i := end - 1; i >= minEnd; i-- {
				if runes[i] == ' ' {
					end = i
					break
				}
			}
		}
	} else if runes[end] != ' ' && runes[end-1] != ' ' {
		for i := end - 1; i >= max(0, end-24); i-- {
			if runes[i] == ' ' {
				end = i
				break
			}
		}
	}
	excerpt := strings.TrimSpace(string(runes[start:end]))
	if start > 0 {
		excerpt = "…" + excerpt
	}
	if end < len(runes) {
		excerpt += "…"
	}
	return excerpt
}

// Turn validates a new turn and fills its defaults.
func Turn(t assistant.Turn) (assistant.Turn, error) {
	if err := Required("cluster", t.Cluster, "session id", t.SessionID, "actor", t.Actor); err != nil {
		return t, err
	}
	if t.Status == "" {
		t.Status = assistant.TurnQueued
	}
	t, err := TurnFields(t)
	if err != nil {
		return t, err
	}
	if t.ID == "" {
		t.ID = NewID()
	}
	t.Revision = 1
	t.LeaseOwner, t.LeaseUntil, t.CancelRequested = "", time.Time{}, false
	return t, nil
}

// TurnFields validates what UpdateTurn writes and returns a sanitized copy.
func TurnFields(t assistant.Turn) (assistant.Turn, error) {
	if !t.Status.Valid() {
		return t, invalid("unknown turn status %q", t.Status)
	}
	for name, raw := range map[string]json.RawMessage{"checkpoint": t.Checkpoint, "result": t.Result, "error": t.Error} {
		if err := JSON(name, raw); err != nil {
			return t, err
		}
	}
	t.Checkpoint = SanitizeJSON(t.Checkpoint)
	t.Result = SanitizeJSON(t.Result)
	t.Error = SanitizeJSON(t.Error)
	return t, nil
}

// Item validates a new item and fills its defaults.
func Item(it assistant.Item) (assistant.Item, error) {
	if err := Required("cluster", it.Cluster, "session id", it.SessionID); err != nil {
		return it, err
	}
	if !it.Type.Valid() {
		return it, invalid("unknown item type %q", it.Type)
	}
	if it.Status == "" {
		it.Status = assistant.ItemCompleted
	}
	it, err := ItemFields(it)
	if err != nil {
		return it, err
	}
	switch {
	case it.Type == assistant.ItemCompaction && it.Through <= 0:
		return it, invalid("a compaction item needs the sequence it summarizes through")
	case it.Type != assistant.ItemCompaction && it.Through != 0:
		return it, invalid("only a compaction item summarizes through a sequence")
	}
	if it.Phase != "" && it.Phase != assistant.PhaseCommentary && it.Phase != assistant.PhaseFinal {
		return it, invalid("unknown phase %q", it.Phase)
	}
	if it.ID == "" {
		it.ID = NewID()
	}
	return it, nil
}

// ItemFields validates what UpdateItem writes and returns a sanitized copy.
func ItemFields(it assistant.Item) (assistant.Item, error) {
	switch it.Status {
	case assistant.ItemInProgress, assistant.ItemCompleted, assistant.ItemFailed:
	default:
		return it, invalid("unknown item status %q", it.Status)
	}
	if it.Phase != "" && it.Phase != assistant.PhaseCommentary && it.Phase != assistant.PhaseFinal {
		return it, invalid("unknown phase %q", it.Phase)
	}
	if err := JSON("item data", it.Data); err != nil {
		return it, err
	}
	it.Content = SanitizeText(it.Content)
	it.Data = SanitizeJSON(it.Data)
	return it, nil
}

// ValidateEvent checks an event's required fields and JSON data without
// modifying its payload.
func ValidateEvent(e assistant.Event) error {
	if err := Required("cluster", e.Cluster, "session id", e.SessionID); err != nil {
		return err
	}
	if !e.Type.Valid() {
		return invalid("unknown event type %q", e.Type)
	}
	if e.Type == assistant.EventItemCompleted || e.Type == assistant.EventItemDelta || e.Type == assistant.EventItemUpdated || e.Type == assistant.EventItemStarted {
		if e.ItemID == "" {
			return invalid("%s needs an item id", e.Type)
		}
	}
	return JSON("event data", e.Data)
}

// Event validates a new durable event and returns a sanitized copy.
func Event(e assistant.Event) (assistant.Event, error) {
	if err := ValidateEvent(e); err != nil {
		return e, err
	}
	e.Data = SanitizeJSON(e.Data)
	return e, nil
}

// BeginToolCall validates a call and computes its canonical arguments and
// digest.
func BeginToolCall(c assistant.ToolCall) (assistant.ToolCall, error) {
	if err := Required("cluster", c.Cluster, "turn id", c.TurnID, "call id", c.CallID, "tool", c.Tool); err != nil {
		return c, err
	}
	switch c.Effect {
	case assistant.ToolRead, assistant.ToolWrite:
	default:
		return c, invalid("unknown tool effect %q", c.Effect)
	}
	if err := JSON("tool args", c.Args); err != nil {
		return c, err
	}
	canonical, digest, err := assistant.ArgsDigest(c.Tool, c.Args)
	if err != nil {
		return c, fmt.Errorf("%w: %v", store.ErrInvalid, err)
	}
	c.Args, c.ArgsDigest = SanitizeJSON(canonical), digest
	c.State, c.Attempts = assistant.ToolCallStarted, 1
	c.Result, c.Error, c.DurationMS, c.SettledAt = "", "", 0, time.Time{}
	return c, nil
}

// FinishToolCall validates a settlement and returns a sanitized copy.
func FinishToolCall(c assistant.ToolCall) (assistant.ToolCall, error) {
	if err := Required("cluster", c.Cluster, "turn id", c.TurnID, "call id", c.CallID, "args digest", c.ArgsDigest); err != nil {
		return c, err
	}
	if !c.State.Settled() {
		return c, invalid("a tool call settles as succeeded or failed, not %q", c.State)
	}
	c.Result = SanitizeText(c.Result)
	c.Error = SanitizeText(c.Error)
	return c, nil
}

// Request validates a new request and fills its defaults.
func Request(r assistant.Request) (assistant.Request, error) {
	if err := Scope(r.Scope); err != nil {
		return r, err
	}
	if err := Required("session id", r.SessionID, "turn id", r.TurnID); err != nil {
		return r, err
	}
	if r.Kind != assistant.RequestApproval && r.Kind != assistant.RequestInput {
		return r, invalid("unknown request kind %q", r.Kind)
	}
	if err := JSON("request payload", r.Payload); err != nil {
		return r, err
	}
	r.Prompt = SanitizeText(r.Prompt)
	r.Payload = SanitizeJSON(r.Payload)
	if r.ID == "" {
		r.ID = NewID()
	}
	r.State, r.Response, r.ResolvedBy, r.ResolvedAt = assistant.RequestPending, nil, "", time.Time{}
	return r, nil
}

// Resolution validates a resolution and returns a sanitized copy.
func Resolution(res store.Resolution) (store.Resolution, error) {
	if res.State != assistant.RequestResolved && res.State != assistant.RequestCanceled {
		return res, invalid("a request resolves as resolved or canceled, not %q", res.State)
	}
	if err := JSON("request response", res.Response); err != nil {
		return res, err
	}
	res.Response = SanitizeJSON(res.Response)
	return res, nil
}

// Attachment validates a new attachment receipt.
func Attachment(a assistant.Attachment) (assistant.Attachment, error) {
	if err := Scope(a.Scope); err != nil {
		return a, err
	}
	if err := Required("created by", a.CreatedBy, "media type", a.MediaType, "sha256", a.SHA256, "blob ref", a.BlobRef); err != nil {
		return a, err
	}
	if a.Size < 0 {
		return a, invalid("attachment size is negative")
	}
	a.Filename = SanitizeText(a.Filename)
	if a.ID == "" {
		a.ID = NewID()
	}
	a.SessionID, a.TurnID = "", ""
	a.ExpiresAt = Truncate(a.ExpiresAt)
	return a, nil
}

// SanitizeText strips NUL bytes and replaces invalid UTF-8 sequences with
// U+FFFD so values can be stored cleanly in PostgreSQL text columns.
func SanitizeText(s string) string {
	if !strings.ContainsRune(s, 0) && utf8.ValidString(s) {
		return s
	}
	return strings.ReplaceAll(strings.ToValidUTF8(s, "\uFFFD"), "\x00", "")
}

var escapedNUL = []byte(`\u0000`)

// SanitizeJSON strips raw 0x00 bytes and JSON \u0000 escapes inside JSON
// strings (while preserving literal \\u0000 sequences) and replaces invalid
// UTF-8 sequences with U+FFFD so values can be stored in PostgreSQL jsonb.
func SanitizeJSON(raw json.RawMessage) json.RawMessage {
	if len(raw) == 0 {
		return nil
	}
	if !bytes.ContainsRune(raw, 0) && !bytes.Contains(raw, escapedNUL) && utf8.Valid(raw) {
		return raw
	}
	var out bytes.Buffer
	out.Grow(len(raw))
	inString := false
	for i := 0; i < len(raw); {
		b := raw[i]
		if b == 0 {
			i++
			continue
		}
		if b >= utf8.RuneSelf {
			r, size := utf8.DecodeRune(raw[i:])
			if r == utf8.RuneError && size == 1 {
				out.WriteString("\uFFFD")
				i++
				continue
			}
			out.Write(raw[i : i+size])
			i += size
			continue
		}
		if inString {
			if b == '\\' {
				if i+6 <= len(raw) && bytes.Equal(raw[i+1:i+6], escapedNUL[1:]) {
					i += 6
					continue
				}
				if i+1 < len(raw) {
					next := raw[i+1]
					if next == 0 {
						i += 2
						continue
					}
					if next >= utf8.RuneSelf {
						out.WriteByte(b)
						i++
						continue
					}
					out.WriteByte(b)
					out.WriteByte(next)
					i += 2
					continue
				}
				out.WriteByte(b)
				i++
				continue
			}
			if b == '"' {
				inString = false
			}
			out.WriteByte(b)
			i++
			continue
		}
		if b == '"' {
			inString = true
		}
		out.WriteByte(b)
		i++
	}
	return out.Bytes()
}

// JSON accepts an empty or well-formed JSON value.
func JSON(name string, raw json.RawMessage) error {
	if len(raw) > 0 && !json.Valid(raw) {
		return invalid("%s is not valid JSON", name)
	}
	return nil
}

// Clone copies raw JSON so a caller's buffer is never shared with the store.
func Clone(raw json.RawMessage) json.RawMessage {
	if len(raw) == 0 {
		return nil
	}
	return append(json.RawMessage(nil), raw...)
}

// EncodeCursor and DecodeCursor carry the session list's keyset position.
func EncodeCursor(updatedAt time.Time, id string) string {
	return base64.RawURLEncoding.EncodeToString([]byte(strconv.FormatInt(updatedAt.UnixMicro(), 10) + ":" + id))
}

func DecodeCursor(cursor string) (time.Time, string, error) {
	raw, err := base64.RawURLEncoding.DecodeString(cursor)
	if err != nil {
		return time.Time{}, "", invalid("malformed continue token")
	}
	micros, id, ok := strings.Cut(string(raw), ":")
	n, err := strconv.ParseInt(micros, 10, 64)
	if !ok || err != nil || id == "" {
		return time.Time{}, "", invalid("malformed continue token")
	}
	return time.UnixMicro(n).UTC(), id, nil
}

// WatchKey names one session's journal across the fleet. Each part is
// length-prefixed, so an id containing the separator is never ambiguous.
func WatchKey(cluster, sessionID string) string {
	var b strings.Builder
	for _, part := range []string{cluster, sessionID} {
		b.WriteString(strconv.Itoa(len(part)))
		b.WriteByte(':')
		b.WriteString(part)
	}
	return b.String()
}

// Broadcaster fans a journal arrival out to every watcher of that session in
// this process. Each watcher channel has capacity one and is never blocked
// on: a pending signal already means "look again", so coalescing is correct
// and a slow reader never stalls an append.
type Broadcaster struct {
	mu   sync.Mutex
	subs map[string]map[chan struct{}]struct{}
}

// Subscribe adds a watcher for key.
func (b *Broadcaster) Subscribe(key string) (<-chan struct{}, func()) {
	ch := make(chan struct{}, 1)
	b.mu.Lock()
	if b.subs == nil {
		b.subs = map[string]map[chan struct{}]struct{}{}
	}
	if b.subs[key] == nil {
		b.subs[key] = map[chan struct{}]struct{}{}
	}
	b.subs[key][ch] = struct{}{}
	b.mu.Unlock()

	var once sync.Once
	return ch, func() {
		once.Do(func() {
			b.mu.Lock()
			defer b.mu.Unlock()
			if set := b.subs[key]; set != nil {
				delete(set, ch)
				if len(set) == 0 {
					delete(b.subs, key)
				}
			}
		})
	}
}

// Publish wakes the watchers of key.
func (b *Broadcaster) Publish(key string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	for ch := range b.subs[key] {
		wake(ch)
	}
}

// PublishAll wakes every watcher. A store uses it when it may have missed
// arrivals, so each watcher re-reads.
func (b *Broadcaster) PublishAll() {
	b.mu.Lock()
	defer b.mu.Unlock()
	for _, set := range b.subs {
		for ch := range set {
			wake(ch)
		}
	}
}

// Len is the number of sessions watched.
func (b *Broadcaster) Len() int {
	b.mu.Lock()
	defer b.mu.Unlock()
	return len(b.subs)
}

func wake(ch chan struct{}) {
	select {
	case ch <- struct{}{}:
	default:
	}
}

// EventBroadcaster fans ephemeral live-only events out to every subscriber of
// a session in this process. Each subscriber channel is buffered and Publish
// is strictly non-blocking so a slow reader never stalls a running turn or a
// LISTEN/NOTIFY consumer.
type EventBroadcaster struct {
	mu   sync.Mutex
	subs map[string]map[chan assistant.Event]struct{}
}

// EventBufferSize bounds queued ephemeral events per subscriber.
const EventBufferSize = 64

// Subscribe adds a live-event subscriber for key. The returned cancel function
// is idempotent.
func (b *EventBroadcaster) Subscribe(key string) (<-chan assistant.Event, func()) {
	ch := make(chan assistant.Event, EventBufferSize)
	b.mu.Lock()
	if b.subs == nil {
		b.subs = map[string]map[chan assistant.Event]struct{}{}
	}
	if b.subs[key] == nil {
		b.subs[key] = map[chan assistant.Event]struct{}{}
	}
	b.subs[key][ch] = struct{}{}
	b.mu.Unlock()

	var once sync.Once
	return ch, func() {
		once.Do(func() {
			b.mu.Lock()
			defer b.mu.Unlock()
			if set := b.subs[key]; set != nil {
				delete(set, ch)
				if len(set) == 0 {
					delete(b.subs, key)
				}
			}
		})
	}
}

// Publish delivers event to every subscriber of key without blocking.
func (b *EventBroadcaster) Publish(key string, event assistant.Event) {
	b.mu.Lock()
	defer b.mu.Unlock()
	for ch := range b.subs[key] {
		cp := event
		cp.Data = Clone(event.Data)
		select {
		case ch <- cp:
		default:
		}
	}
}
