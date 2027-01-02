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

// Package memory is the in-process assistant store: for tests and for a
// single-replica development add-on. One mutex guards everything, which is
// what makes the multi-object rules (one active turn, exactly-once
// resolution, first settlement wins) trivially atomic. Nothing survives a
// restart.
package memory

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/railgrid/railgrid/pkg/addons/ai/assistant"
	"github.com/railgrid/railgrid/pkg/addons/ai/assistant/store"
	"github.com/railgrid/railgrid/pkg/addons/ai/assistant/store/feed"
	"github.com/railgrid/railgrid/pkg/addons/ai/assistant/store/internal/storeutil"
)

type key struct{ cluster, id string }

type callKey struct{ cluster, turn, call string }

// Store is the in-memory store.
type Store struct {
	mu          sync.Mutex
	sessions    map[key]*assistant.Session
	turns       map[key]*assistant.Turn
	items       map[key][]*assistant.Item
	events      map[key][]*assistant.Event
	toolCalls   map[callKey]*assistant.ToolCall
	requests    map[key]*assistant.Request
	attachments map[key]*assistant.Attachment

	watchers  storeutil.Broadcaster
	ephemeral storeutil.EventBroadcaster
	turnFeed  feed.Feed[store.TurnChange]
}

var _ store.Store = &Store{}

// New returns an empty store.
func New() *Store {
	return &Store{
		sessions:    map[key]*assistant.Session{},
		turns:       map[key]*assistant.Turn{},
		items:       map[key][]*assistant.Item{},
		events:      map[key][]*assistant.Event{},
		toolCalls:   map[callKey]*assistant.ToolCall{},
		requests:    map[key]*assistant.Request{},
		attachments: map[key]*assistant.Attachment{},
		turnFeed:    feed.Feed[store.TurnChange]{Resync: store.TurnChange{Resync: true}},
	}
}

func (s *Store) Close() error { return nil }

// Sessions.

func (s *Store) CreateSession(_ context.Context, session assistant.Session) (assistant.Session, error) {
	session, err := storeutil.Session(session)
	if err != nil {
		return assistant.Session{}, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	k := key{session.Scope.Cluster, session.ID}
	if _, ok := s.sessions[k]; ok {
		return assistant.Session{}, fmt.Errorf("session %s: %w", session.ID, store.ErrExists)
	}
	now := storeutil.Now()
	session.CreatedAt, session.UpdatedAt = now, now
	saved := cloneSession(session)
	s.sessions[k] = &saved
	return cloneSession(saved), nil
}

// session returns the scope's session, or nil.
func (s *Store) session(scope assistant.Scope, id string) *assistant.Session {
	session := s.sessions[key{scope.Cluster, id}]
	if session == nil || session.Scope != scope {
		return nil
	}
	return session
}

func (s *Store) pendingRequestKind(cluster, sessionID, turnID string) assistant.RequestKind {
	var best *assistant.Request
	for _, req := range s.requests {
		if req.Scope.Cluster != cluster || req.SessionID != sessionID || req.TurnID != turnID || req.State != assistant.RequestPending {
			continue
		}
		if best == nil || req.CreatedAt.After(best.CreatedAt) || (req.CreatedAt.Equal(best.CreatedAt) && req.ID > best.ID) {
			best = req
		}
	}
	if best == nil {
		return ""
	}
	return best.Kind
}

func (s *Store) cloneSessionWithActiveTurn(session assistant.Session) assistant.Session {
	out := cloneSession(session)
	if active := s.activeTurn(session.Scope.Cluster, session.ID); active != nil {
		out.ActiveTurnID = active.ID
		out.ActiveTurnStatus = active.Status
		if active.Status == assistant.TurnWaiting {
			out.ActiveRequestKind = s.pendingRequestKind(session.Scope.Cluster, session.ID, active.ID)
		}
	}
	return out
}

func (s *Store) GetSession(_ context.Context, scope assistant.Scope, viewer assistant.Viewer, id string) (assistant.Session, error) {
	if err := storeutil.Scope(scope); err != nil {
		return assistant.Session{}, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	session := s.session(scope, id)
	if session == nil || !viewer.CanSee(*session) {
		return assistant.Session{}, fmt.Errorf("session %s: %w", id, store.ErrNotFound)
	}
	return s.cloneSessionWithActiveTurn(*session), nil
}

func (s *Store) ListSessions(_ context.Context, scope assistant.Scope, viewer assistant.Viewer, opts store.ListSessionsOptions) (store.SessionPage, error) {
	if err := storeutil.Scope(scope); err != nil {
		return store.SessionPage{}, err
	}
	if err := storeutil.ListSessionsOptions(opts); err != nil {
		return store.SessionPage{}, err
	}
	var afterTime time.Time
	var afterID string
	if opts.Continue != "" {
		var err error
		if afterTime, afterID, err = storeutil.DecodeCursor(opts.Continue); err != nil {
			return store.SessionPage{}, err
		}
	}
	limit := store.ClampLimit(opts.Limit)
	q := storeutil.NormalizeSearchQuery(opts.Query)
	lowerQ := strings.ToLower(q)
	tokens := storeutil.SearchTokens(q)

	s.mu.Lock()
	defer s.mu.Unlock()
	var matched []assistant.Session
	var matches map[string]store.SessionMatch
	if q != "" {
		matches = map[string]store.SessionMatch{}
	}
	for _, session := range s.sessions {
		if session.Scope != scope || session.Archived != opts.Archived || !viewer.CanSee(*session) {
			continue
		}
		if opts.Visibility != "" && session.Visibility != opts.Visibility {
			continue
		}
		if !opts.IncludeHidden && storeutil.IsHiddenSession(session.Settings) {
			continue
		}
		if !storeutil.SettingsMatch(session.Settings, opts.SettingsMatch) {
			continue
		}
		if opts.Continue != "" && !newer(afterTime, afterID, session.UpdatedAt, session.ID) {
			continue
		}
		if q != "" {
			match, ok := s.matchSession(scope.Cluster, session, q, lowerQ, tokens)
			if !ok {
				continue
			}
			matches[session.ID] = match
		}
		matched = append(matched, *session)
	}
	sort.Slice(matched, func(i, j int) bool {
		return newer(matched[i].UpdatedAt, matched[i].ID, matched[j].UpdatedAt, matched[j].ID)
	})
	var page store.SessionPage
	if q != "" {
		page.Matches = map[string]store.SessionMatch{}
	}
	for i, session := range matched {
		if i == limit {
			last := page.Sessions[len(page.Sessions)-1]
			page.Continue = storeutil.EncodeCursor(last.UpdatedAt, last.ID)
			break
		}
		page.Sessions = append(page.Sessions, s.cloneSessionWithActiveTurn(session))
		if q != "" {
			page.Matches[session.ID] = matches[session.ID]
		}
	}
	return page, nil
}

func (s *Store) matchSession(cluster string, session *assistant.Session, q, lowerQ string, tokens []string) (store.SessionMatch, bool) {
	titleTrunc := storeutil.TruncateRunes(session.Title, storeutil.MaxIndexedTitleRunes)
	titleSub := strings.Contains(strings.ToLower(session.Title), lowerQ)
	titleMatch := titleSub
	if len(tokens) > 0 {
		titleMatch = titleMatch || storeutil.MatchesAnyToken(titleTrunc, tokens)
	}

	items := s.items[key{cluster, session.ID}]
	var (
		bestItem *assistant.Item
		bestAll  bool
		bestBody string
	)
	matchedTokens := make([]bool, len(tokens))
	if len(tokens) > 0 {
		for i, tok := range tokens {
			if storeutil.MatchesToken(titleTrunc, tok) {
				matchedTokens[i] = true
			}
		}
	}
	for _, it := range items {
		if !storeutil.IsSearchableItemType(it.Type) || it.Content == "" {
			continue
		}
		body := storeutil.TruncateRunes(it.Content, storeutil.MaxIndexedContentRunes)
		if len(tokens) > 0 {
			hitAny := false
			hitAll := true
			for i, tok := range tokens {
				if storeutil.MatchesToken(body, tok) {
					matchedTokens[i] = true
					hitAny = true
				} else {
					hitAll = false
				}
			}
			if !hitAny {
				continue
			}
			if bestItem == nil || (hitAll && !bestAll) || (hitAll == bestAll && it.Seq > bestItem.Seq) {
				bestItem = it
				bestAll = hitAll
				bestBody = body
			}
			continue
		}
		if strings.Contains(strings.ToLower(body), lowerQ) {
			if bestItem == nil || it.Seq > bestItem.Seq {
				bestItem = it
				bestBody = body
			}
		}
	}

	var matched bool
	switch {
	case len(tokens) == 0:
		matched = titleMatch || bestItem != nil
	case len(tokens) == 1:
		matched = titleMatch || bestItem != nil
	default:
		allFound := true
		for _, ok := range matchedTokens {
			if !ok {
				allFound = false
				break
			}
		}
		matched = titleSub || allFound
	}
	if !matched {
		return store.SessionMatch{}, false
	}

	m := store.SessionMatch{}
	switch {
	case titleMatch && bestItem != nil:
		m.MatchedIn = "both"
	case titleMatch:
		m.MatchedIn = "title"
	default:
		m.MatchedIn = "content"
	}
	if bestItem != nil {
		m.Snippet = storeutil.ExtractSnippet(bestBody, q, storeutil.SearchSnippetMaxRunes)
		m.ItemSeq = bestItem.Seq
		m.ItemType = bestItem.Type
	}
	return m, true
}

// newer orders sessions most recently updated first, by id on ties.
func newer(at time.Time, id string, thanAt time.Time, thanID string) bool {
	if !at.Equal(thanAt) {
		return at.After(thanAt)
	}
	return id > thanID
}

func (s *Store) UpdateSession(_ context.Context, scope assistant.Scope, id string, update store.SessionUpdate) (assistant.Session, error) {
	if err := storeutil.Scope(scope); err != nil {
		return assistant.Session{}, err
	}
	update, err := storeutil.SessionUpdate(update)
	if err != nil {
		return assistant.Session{}, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	session := s.session(scope, id)
	if session == nil {
		return assistant.Session{}, fmt.Errorf("session %s: %w", id, store.ErrNotFound)
	}
	if update.ExpectedTitle != nil && session.Title != *update.ExpectedTitle {
		return assistant.Session{}, fmt.Errorf("session %s title changed: %w", id, store.ErrConflict)
	}
	if update.Title != nil {
		session.Title = *update.Title
	}
	if update.Visibility != nil {
		session.Visibility = *update.Visibility
	}
	if update.Model != nil {
		session.Model = *update.Model
	}
	if update.Settings != nil {
		session.Settings = storeutil.Clone(update.Settings)
	}
	if len(update.SettingsPatch) > 0 {
		if len(session.Settings) == 0 || bytes.Equal(bytes.TrimSpace(session.Settings), []byte("null")) {
			session.Settings = storeutil.Clone(update.SettingsPatch)
		} else {
			var curObj map[string]any
			if json.Unmarshal(session.Settings, &curObj) == nil && curObj != nil {
				var patchObj map[string]any
				if err := json.Unmarshal(update.SettingsPatch, &patchObj); err != nil {
					return assistant.Session{}, fmt.Errorf("apply settings patch: %w", err)
				}
				for k, v := range patchObj {
					curObj[k] = v
				}
				merged, err := json.Marshal(curObj)
				if err != nil {
					return assistant.Session{}, fmt.Errorf("encode patched settings: %w", err)
				}
				session.Settings = merged
			}
		}
	}
	if update.RuntimeState != nil {
		session.RuntimeState = storeutil.Clone(update.RuntimeState)
	}
	if update.Archived != nil {
		session.Archived = *update.Archived
	}
	session.UpdatedAt = storeutil.Now()
	return s.cloneSessionWithActiveTurn(*session), nil
}

func (s *Store) DeleteSession(_ context.Context, scope assistant.Scope, id string) error {
	if err := storeutil.Scope(scope); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.session(scope, id) == nil {
		return fmt.Errorf("session %s: %w", id, store.ErrNotFound)
	}
	k := key{scope.Cluster, id}
	delete(s.sessions, k)
	delete(s.items, k)
	delete(s.events, k)
	for tk, turn := range s.turns {
		if tk.cluster == scope.Cluster && turn.SessionID == id {
			delete(s.turns, tk)
			for ck := range s.toolCalls {
				if ck.cluster == scope.Cluster && ck.turn == turn.ID {
					delete(s.toolCalls, ck)
				}
			}
		}
	}
	for rk, request := range s.requests {
		if rk.cluster == scope.Cluster && request.SessionID == id {
			delete(s.requests, rk)
		}
	}
	return nil
}

// Turns.

func (s *Store) CreateTurn(_ context.Context, turn assistant.Turn) (assistant.Turn, bool, error) {
	turn, err := storeutil.Turn(turn)
	if err != nil {
		return assistant.Turn{}, false, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.sessions[key{turn.Cluster, turn.SessionID}] == nil {
		return assistant.Turn{}, false, fmt.Errorf("session %s: %w", turn.SessionID, store.ErrNotFound)
	}
	if _, ok := s.turns[key{turn.Cluster, turn.ID}]; ok {
		return assistant.Turn{}, false, fmt.Errorf("turn %s: %w", turn.ID, store.ErrExists)
	}
	for _, existing := range s.turns {
		if existing.Cluster != turn.Cluster || existing.SessionID != turn.SessionID {
			continue
		}
		if turn.ClientRequestID != "" && existing.ClientRequestID == turn.ClientRequestID {
			return cloneTurn(*existing), false, nil
		}
	}
	if turn.Status.Active() && s.activeTurn(turn.Cluster, turn.SessionID) != nil {
		return assistant.Turn{}, false, fmt.Errorf("session %s: %w", turn.SessionID, store.ErrTurnActive)
	}
	turn.CreatedAt = storeutil.Now()
	turn.StartedAt, turn.RunningSince, turn.FinishedAt = storeutil.Truncate(turn.StartedAt), storeutil.Truncate(turn.RunningSince), storeutil.Truncate(turn.FinishedAt)
	saved := cloneTurn(turn)
	s.turns[key{turn.Cluster, turn.ID}] = &saved
	s.turnFeed.Publish(turnChange(saved))
	return cloneTurn(saved), true, nil
}

func (s *Store) activeTurn(cluster, sessionID string) *assistant.Turn {
	for _, turn := range s.turns {
		if turn.Cluster == cluster && turn.SessionID == sessionID && turn.Status.Active() {
			return turn
		}
	}
	return nil
}

func (s *Store) GetTurn(_ context.Context, cluster, id string) (assistant.Turn, error) {
	if err := storeutil.Required("cluster", cluster, "turn id", id); err != nil {
		return assistant.Turn{}, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	turn := s.turns[key{cluster, id}]
	if turn == nil {
		return assistant.Turn{}, fmt.Errorf("turn %s: %w", id, store.ErrNotFound)
	}
	return cloneTurn(*turn), nil
}

func (s *Store) ActiveTurn(_ context.Context, cluster, sessionID string) (assistant.Turn, error) {
	if err := storeutil.Required("cluster", cluster, "session id", sessionID); err != nil {
		return assistant.Turn{}, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	turn := s.activeTurn(cluster, sessionID)
	if turn == nil {
		return assistant.Turn{}, fmt.Errorf("active turn of session %s: %w", sessionID, store.ErrNotFound)
	}
	return cloneTurn(*turn), nil
}

func (s *Store) UpdateTurn(_ context.Context, turn assistant.Turn) (assistant.Turn, error) {
	if err := storeutil.Required("cluster", turn.Cluster, "turn id", turn.ID); err != nil {
		return assistant.Turn{}, err
	}
	turn, err := storeutil.TurnFields(turn)
	if err != nil {
		return assistant.Turn{}, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	current := s.turns[key{turn.Cluster, turn.ID}]
	if current == nil {
		return assistant.Turn{}, fmt.Errorf("turn %s: %w", turn.ID, store.ErrNotFound)
	}
	if current.Revision != turn.Revision {
		return assistant.Turn{}, fmt.Errorf("turn %s at revision %d, not %d: %w", turn.ID, current.Revision, turn.Revision, store.ErrConflict)
	}
	if turn.Status.Active() && !current.Status.Active() {
		if other := s.activeTurn(turn.Cluster, current.SessionID); other != nil {
			return assistant.Turn{}, fmt.Errorf("session %s: %w", current.SessionID, store.ErrTurnActive)
		}
	}
	next := cloneTurn(*current)
	next.Status = turn.Status
	next.Mode = turn.Mode
	next.Checkpoint = storeutil.Clone(turn.Checkpoint)
	next.Usage = turn.Usage
	next.Result = storeutil.Clone(turn.Result)
	next.Error = storeutil.Clone(turn.Error)
	next.StartedAt = storeutil.Truncate(turn.StartedAt)
	next.RunningSince = storeutil.Truncate(turn.RunningSince)
	next.FinishedAt = storeutil.Truncate(turn.FinishedAt)
	next.WorkedMS = turn.WorkedMS
	next.Revision++
	if !next.Status.Active() {
		next.LeaseOwner, next.LeaseUntil = "", time.Time{}
	}
	changed := current.Status != next.Status
	*current = next
	if changed {
		s.turnFeed.Publish(turnChange(next))
	}
	return cloneTurn(next), nil
}

func (s *Store) AcquireLease(_ context.Context, cluster, turnID, owner string, ttl time.Duration) (assistant.Turn, error) {
	if err := storeutil.Required("cluster", cluster, "turn id", turnID, "lease owner", owner); err != nil {
		return assistant.Turn{}, err
	}
	if ttl <= 0 {
		return assistant.Turn{}, fmt.Errorf("%w: lease ttl must be positive", store.ErrInvalid)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	turn := s.turns[key{cluster, turnID}]
	if turn == nil {
		return assistant.Turn{}, fmt.Errorf("turn %s: %w", turnID, store.ErrNotFound)
	}
	if !turn.Status.Active() {
		return assistant.Turn{}, fmt.Errorf("turn %s is %s: %w", turnID, turn.Status, store.ErrTurnNotActive)
	}
	now := storeutil.Now()
	if turn.LeaseOwner != "" && turn.LeaseOwner != owner && turn.LeaseUntil.After(now) {
		return assistant.Turn{}, fmt.Errorf("turn %s held by %s: %w", turnID, turn.LeaseOwner, store.ErrLeaseHeld)
	}
	turn.LeaseOwner, turn.LeaseUntil = owner, storeutil.Truncate(now.Add(ttl))
	turn.Revision++
	return cloneTurn(*turn), nil
}

func (s *Store) RenewLease(_ context.Context, cluster, turnID, owner string, ttl time.Duration) (assistant.Turn, error) {
	if err := storeutil.Required("cluster", cluster, "turn id", turnID, "lease owner", owner); err != nil {
		return assistant.Turn{}, err
	}
	if ttl <= 0 {
		return assistant.Turn{}, fmt.Errorf("%w: lease ttl must be positive", store.ErrInvalid)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	turn := s.turns[key{cluster, turnID}]
	if turn == nil {
		return assistant.Turn{}, fmt.Errorf("turn %s: %w", turnID, store.ErrNotFound)
	}
	if turn.LeaseOwner != owner || !turn.Status.Active() {
		return assistant.Turn{}, fmt.Errorf("turn %s: %w", turnID, store.ErrLeaseLost)
	}
	turn.LeaseUntil = storeutil.Truncate(storeutil.Now().Add(ttl))
	return cloneTurn(*turn), nil
}

func (s *Store) ReleaseLease(_ context.Context, cluster, turnID, owner string) (assistant.Turn, error) {
	if err := storeutil.Required("cluster", cluster, "turn id", turnID, "lease owner", owner); err != nil {
		return assistant.Turn{}, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	turn := s.turns[key{cluster, turnID}]
	if turn == nil {
		return assistant.Turn{}, fmt.Errorf("turn %s: %w", turnID, store.ErrNotFound)
	}
	if turn.LeaseOwner != owner || !turn.Status.Active() {
		return assistant.Turn{}, fmt.Errorf("turn %s: %w", turnID, store.ErrLeaseLost)
	}
	turn.LeaseOwner, turn.LeaseUntil = "", time.Time{}
	return cloneTurn(*turn), nil
}

func (s *Store) ListExpiredLeases(_ context.Context, limit int) ([]assistant.Turn, error) {
	limit = store.ClampLimit(limit)
	s.mu.Lock()
	defer s.mu.Unlock()
	now := storeutil.Now()
	var expired []assistant.Turn
	for _, turn := range s.turns {
		if turn.Status.Active() && (turn.LeaseOwner == "" || !turn.LeaseUntil.After(now)) {
			expired = append(expired, cloneTurn(*turn))
		}
	}
	sort.Slice(expired, func(i, j int) bool {
		if !expired[i].CreatedAt.Equal(expired[j].CreatedAt) {
			return expired[i].CreatedAt.Before(expired[j].CreatedAt)
		}
		return expired[i].ID < expired[j].ID
	})
	return expired[:min(limit, len(expired))], nil
}

func (s *Store) RequestCancel(_ context.Context, cluster, turnID string) (assistant.Turn, error) {
	if err := storeutil.Required("cluster", cluster, "turn id", turnID); err != nil {
		return assistant.Turn{}, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	turn := s.turns[key{cluster, turnID}]
	if turn == nil {
		return assistant.Turn{}, fmt.Errorf("turn %s: %w", turnID, store.ErrNotFound)
	}
	if turn.Status.Active() {
		turn.CancelRequested = true
	}
	return cloneTurn(*turn), nil
}

// WatchTurns subscribes to this process's turn changes: the in-memory
// store has no other process to hear from.
func (s *Store) WatchTurns(context.Context) (<-chan store.TurnChange, func(), error) {
	ch, cancel := s.turnFeed.Subscribe()
	return ch, cancel, nil
}

func turnChange(t assistant.Turn) store.TurnChange {
	return store.TurnChange{Cluster: t.Cluster, TurnID: t.ID, SessionID: t.SessionID, ClientRequestID: t.ClientRequestID, Status: t.Status}
}

// Items.

func (s *Store) AppendItem(_ context.Context, item assistant.Item) (assistant.Item, error) {
	item, err := storeutil.Item(item)
	if err != nil {
		return assistant.Item{}, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	k := key{item.Cluster, item.SessionID}
	session := s.sessions[k]
	if session == nil {
		return assistant.Item{}, fmt.Errorf("session %s: %w", item.SessionID, store.ErrNotFound)
	}
	for _, existing := range s.items[k] {
		if existing.ID == item.ID {
			return cloneItem(*existing), nil
		}
	}
	if item.Type == assistant.ItemCompaction && item.Through > session.ItemSeq {
		return assistant.Item{}, fmt.Errorf("%w: compaction through %d is past the transcript's end %d", store.ErrInvalid, item.Through, session.ItemSeq)
	}
	now := storeutil.Now()
	session.ItemSeq++
	session.UpdatedAt = now
	item.Seq = session.ItemSeq
	item.CreatedAt, item.UpdatedAt = now, now
	saved := cloneItem(item)
	s.items[k] = append(s.items[k], &saved)
	return cloneItem(saved), nil
}

func (s *Store) UpdateItem(_ context.Context, item assistant.Item) (assistant.Item, error) {
	if err := storeutil.Required("cluster", item.Cluster, "session id", item.SessionID, "item id", item.ID); err != nil {
		return assistant.Item{}, err
	}
	item, err := storeutil.ItemFields(item)
	if err != nil {
		return assistant.Item{}, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, existing := range s.items[key{item.Cluster, item.SessionID}] {
		if existing.ID == item.ID {
			existing.Status = item.Status
			existing.Content = item.Content
			existing.Data = storeutil.Clone(item.Data)
			if item.Phase != "" {
				existing.Phase = item.Phase
			}
			existing.UpdatedAt = storeutil.Now()
			return cloneItem(*existing), nil
		}
	}
	return assistant.Item{}, fmt.Errorf("item %s: %w", item.ID, store.ErrNotFound)
}

func (s *Store) GetItem(_ context.Context, cluster, sessionID, id string) (assistant.Item, error) {
	if err := storeutil.Required("cluster", cluster, "session id", sessionID, "item id", id); err != nil {
		return assistant.Item{}, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, existing := range s.items[key{cluster, sessionID}] {
		if existing.ID == id {
			return cloneItem(*existing), nil
		}
	}
	return assistant.Item{}, fmt.Errorf("item %s: %w", id, store.ErrNotFound)
}

func (s *Store) listItemsLocked(cluster, sessionID string, opts store.ListOptions) []assistant.Item {
	limit := store.ClampLimit(opts.Limit)
	all := s.items[key{cluster, sessionID}]
	var out []assistant.Item
	if opts.Before > 0 {
		end := sort.Search(len(all), func(i int) bool { return all[i].Seq >= opts.Before })
		for _, item := range all[max(0, end-limit):end] {
			out = append(out, cloneItem(*item))
		}
		return out
	}
	start := sort.Search(len(all), func(i int) bool { return all[i].Seq > opts.After })
	for _, item := range all[start:min(len(all), start+limit)] {
		out = append(out, cloneItem(*item))
	}
	return out
}

func (s *Store) ListItems(_ context.Context, cluster, sessionID string, opts store.ListOptions) ([]assistant.Item, error) {
	if err := storeutil.Required("cluster", cluster, "session id", sessionID); err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.listItemsLocked(cluster, sessionID, opts), nil
}

func (s *Store) SessionSnapshot(_ context.Context, scope assistant.Scope, viewer assistant.Viewer, id string, opts store.ListOptions) (assistant.SessionSnapshot, error) {
	if err := storeutil.Scope(scope); err != nil {
		return assistant.SessionSnapshot{}, err
	}
	if err := storeutil.Required("session id", id); err != nil {
		return assistant.SessionSnapshot{}, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	session := s.session(scope, id)
	if session == nil || !viewer.CanSee(*session) {
		return assistant.SessionSnapshot{}, fmt.Errorf("session %s: %w", id, store.ErrNotFound)
	}
	snapSess := s.cloneSessionWithActiveTurn(*session)
	var items []assistant.Item
	if opts.After == 0 && opts.Before == 0 {
		limit := store.ClampLimit(opts.Limit)
		all := s.items[key{scope.Cluster, id}]
		items = make([]assistant.Item, 0, min(limit, len(all)))
		for _, item := range all[max(0, len(all)-limit):] {
			items = append(items, cloneItem(*item))
		}
	} else {
		items = s.listItemsLocked(scope.Cluster, id, opts)
	}
	if items == nil {
		items = []assistant.Item{}
	}

	turnIDs := map[string]bool{}
	if snapSess.ActiveTurnID != "" {
		turnIDs[snapSess.ActiveTurnID] = true
	}
	inProgress := map[string]int{}
	for i := range items {
		if items[i].TurnID != "" {
			turnIDs[items[i].TurnID] = true
		}
		if items[i].Status == assistant.ItemInProgress {
			inProgress[items[i].ID] = i
		}
	}

	sessionEvents := s.events[key{scope.Cluster, id}]
	if len(inProgress) > 0 {
		for _, ev := range sessionEvents {
			if ev.Type != assistant.EventItemDelta {
				continue
			}
			idx, ok := inProgress[ev.ItemID]
			if !ok {
				continue
			}
			var payload struct {
				Delta string `json:"delta"`
			}
			if len(ev.Data) > 0 && json.Unmarshal(ev.Data, &payload) == nil && payload.Delta != "" {
				items[idx].Content += payload.Delta
			}
		}
	}

	turns := []assistant.Turn{}
	if len(turnIDs) > 0 {
		for _, tr := range s.turns {
			if tr.Cluster == scope.Cluster && tr.SessionID == id && turnIDs[tr.ID] {
				turns = append(turns, cloneTurn(*tr))
			}
		}
		sort.Slice(turns, func(i, j int) bool {
			if !turns[i].CreatedAt.Equal(turns[j].CreatedAt) {
				return turns[i].CreatedAt.Before(turns[j].CreatedAt)
			}
			return turns[i].ID < turns[j].ID
		})
	}

	requests := []assistant.Request{}
	for _, req := range s.requests {
		if req.Scope.Cluster == scope.Cluster && req.SessionID == id && req.State == assistant.RequestPending {
			requests = append(requests, cloneRequest(*req))
		}
	}
	sort.Slice(requests, func(i, j int) bool {
		if !requests[i].CreatedAt.Equal(requests[j].CreatedAt) {
			return requests[i].CreatedAt.Before(requests[j].CreatedAt)
		}
		return requests[i].ID < requests[j].ID
	})

	var extEvents []assistant.Event
	latestByType := map[assistant.EventType]assistant.Event{}
	latestSessionMeta := map[assistant.EventType]assistant.Event{}
	type planKey struct {
		turnID   string
		typ      assistant.EventType
		planID   string
		planType string
	}
	turnIDSet := make(map[string]bool, len(turns))
	for _, t := range turns {
		turnIDSet[t.ID] = true
	}
	latestPlan := map[planKey]assistant.Event{}
	for _, ev := range sessionEvents {
		typ := ev.Type
		if !strings.HasPrefix(string(typ), "x.") {
			continue
		}
		if snapSess.ActiveTurnID != "" && ev.TurnID == snapSess.ActiveTurnID {
			latestByType[typ] = cloneEvent(*ev)
		}
		switch typ {
		case "x.agents.available_commands", "x.agents.config_options", "x.agents.context_usage":
			latestSessionMeta[typ] = cloneEvent(*ev)
		case "x.agents.plan", "x.agents.plan_removed":
			if turnIDSet[ev.TurnID] {
				var meta struct {
					PlanID   string `json:"planId"`
					PlanType string `json:"planType"`
				}
				_ = json.Unmarshal(ev.Data, &meta)
				latestPlan[planKey{turnID: ev.TurnID, typ: typ, planID: meta.PlanID, planType: meta.PlanType}] = cloneEvent(*ev)
			}
		}
	}
	bySeq := map[int64]assistant.Event{}
	for _, ev := range latestByType {
		bySeq[ev.Seq] = ev
	}
	for _, ev := range latestSessionMeta {
		bySeq[ev.Seq] = ev
	}
	for _, ev := range latestPlan {
		bySeq[ev.Seq] = ev
	}
	if len(bySeq) > 0 {
		extEvents = make([]assistant.Event, 0, len(bySeq))
		for _, ev := range bySeq {
			extEvents = append(extEvents, ev)
		}
		sort.Slice(extEvents, func(i, j int) bool { return extEvents[i].Seq < extEvents[j].Seq })
	}

	return assistant.SessionSnapshot{
		Session:  snapSess,
		Items:    items,
		Turns:    turns,
		Requests: requests,
		Events:   extEvents,
		EventSeq: snapSess.EventSeq,
	}, nil
}

func (s *Store) Transcript(_ context.Context, cluster, sessionID string) ([]assistant.Item, error) {
	if err := storeutil.Required("cluster", cluster, "session id", sessionID); err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	all := s.items[key{cluster, sessionID}]
	var compaction *assistant.Item
	for _, item := range slices.Backward(all) {
		if item.Type == assistant.ItemCompaction {
			compaction = item
			break
		}
	}
	var out []assistant.Item
	if compaction != nil {
		out = append(out, cloneItem(*compaction))
	}
	for _, item := range all {
		if compaction != nil && (item.Seq <= compaction.Through || item.Seq == compaction.Seq) {
			continue
		}
		out = append(out, cloneItem(*item))
	}
	return out, nil
}

// Events.

func (s *Store) AppendEvent(_ context.Context, event assistant.Event) (assistant.Event, error) {
	event, err := storeutil.Event(event)
	if err != nil {
		return assistant.Event{}, err
	}
	s.mu.Lock()
	k := key{event.Cluster, event.SessionID}
	session := s.sessions[k]
	if session == nil {
		s.mu.Unlock()
		return assistant.Event{}, fmt.Errorf("session %s: %w", event.SessionID, store.ErrNotFound)
	}
	now := storeutil.Now()
	session.EventSeq++
	session.UpdatedAt = now
	event.Seq = session.EventSeq
	event.CreatedAt = now
	event.Data = storeutil.Clone(event.Data)
	events := s.events[k]
	switch event.Type {
	case assistant.EventItemUpdated:
		events = slices.DeleteFunc(events, func(e *assistant.Event) bool {
			return e.ItemID == event.ItemID && e.Type == assistant.EventItemUpdated
		})
	case assistant.EventItemCompleted:
		events = slices.DeleteFunc(events, func(e *assistant.Event) bool {
			return e.ItemID == event.ItemID && (e.Type == assistant.EventItemDelta || e.Type == assistant.EventItemUpdated)
		})
	case "x.agents.available_commands", "x.agents.config_options", "x.agents.context_usage":
		events = slices.DeleteFunc(events, func(e *assistant.Event) bool {
			return e.Type == event.Type
		})
	}
	saved := event
	s.events[k] = append(events, &saved)
	s.mu.Unlock()

	s.watchers.Publish(storeutil.WatchKey(event.Cluster, event.SessionID))
	return cloneEvent(saved), nil
}

func (s *Store) ListEvents(_ context.Context, cluster, sessionID string, after int64, limit int) ([]assistant.Event, error) {
	if err := storeutil.Required("cluster", cluster, "session id", sessionID); err != nil {
		return nil, err
	}
	limit = store.ClampLimit(limit)
	s.mu.Lock()
	defer s.mu.Unlock()
	all := s.events[key{cluster, sessionID}]
	start := sort.Search(len(all), func(i int) bool { return all[i].Seq > after })
	var out []assistant.Event
	for _, event := range all[start:min(len(all), start+limit)] {
		out = append(out, cloneEvent(*event))
	}
	return out, nil
}

func (s *Store) Watch(_ context.Context, cluster, sessionID string) (<-chan struct{}, func(), error) {
	if err := storeutil.Required("cluster", cluster, "session id", sessionID); err != nil {
		return nil, nil, err
	}
	ch, cancel := s.watchers.Subscribe(storeutil.WatchKey(cluster, sessionID))
	return ch, cancel, nil
}

func (s *Store) PublishEphemeral(_ context.Context, event assistant.Event) error {
	if err := storeutil.ValidateEvent(event); err != nil {
		return err
	}
	event.Seq = 0
	if event.CreatedAt.IsZero() {
		event.CreatedAt = storeutil.Now()
	} else {
		event.CreatedAt = storeutil.Truncate(event.CreatedAt)
	}
	event.Data = storeutil.Clone(event.Data)
	s.ephemeral.Publish(storeutil.WatchKey(event.Cluster, event.SessionID), event)
	return nil
}

func (s *Store) WatchEphemeral(_ context.Context, cluster, sessionID string) (<-chan assistant.Event, func(), error) {
	if err := storeutil.Required("cluster", cluster, "session id", sessionID); err != nil {
		return nil, nil, err
	}
	ch, cancel := s.ephemeral.Subscribe(storeutil.WatchKey(cluster, sessionID))
	return ch, cancel, nil
}

// Tool calls.

func (s *Store) BeginToolCall(_ context.Context, call assistant.ToolCall) (assistant.ToolCall, bool, error) {
	call, err := storeutil.BeginToolCall(call)
	if err != nil {
		return assistant.ToolCall{}, false, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	turn := s.turns[key{call.Cluster, call.TurnID}]
	if turn == nil {
		return assistant.ToolCall{}, false, fmt.Errorf("turn %s: %w", call.TurnID, store.ErrNotFound)
	}
	k := callKey{call.Cluster, call.TurnID, call.CallID}
	existing := s.toolCalls[k]
	if existing == nil {
		call.CreatedAt = storeutil.Now()
		saved := cloneToolCall(call)
		s.toolCalls[k] = &saved
		return cloneToolCall(saved), true, nil
	}
	if existing.Tool != call.Tool || existing.ArgsDigest != call.ArgsDigest || existing.Effect != call.Effect {
		return assistant.ToolCall{}, false, fmt.Errorf("call %s recorded as %s (%s): %w", call.CallID, existing.Tool, existing.ArgsDigest, store.ErrToolCallConflict)
	}
	if existing.State.Settled() {
		return cloneToolCall(*existing), false, nil
	}
	if existing.Effect != assistant.ToolRead {
		return assistant.ToolCall{}, false, fmt.Errorf("%s call %s: %w", existing.Tool, call.CallID, store.ErrToolCallIncomplete)
	}
	existing.Attempts++
	return cloneToolCall(*existing), true, nil
}

func (s *Store) FinishToolCall(_ context.Context, call assistant.ToolCall) (assistant.ToolCall, error) {
	call, err := storeutil.FinishToolCall(call)
	if err != nil {
		return assistant.ToolCall{}, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	existing := s.toolCalls[callKey{call.Cluster, call.TurnID, call.CallID}]
	if existing == nil {
		return assistant.ToolCall{}, fmt.Errorf("tool call %s: %w", call.CallID, store.ErrNotFound)
	}
	if existing.ArgsDigest != call.ArgsDigest {
		return assistant.ToolCall{}, fmt.Errorf("call %s settled with digest %s, begun with %s: %w", call.CallID, call.ArgsDigest, existing.ArgsDigest, store.ErrToolCallConflict)
	}
	if !existing.State.Settled() {
		existing.State = call.State
		existing.Result = call.Result
		existing.Error = call.Error
		existing.DurationMS = call.DurationMS
		existing.SettledAt = storeutil.Now()
	}
	return cloneToolCall(*existing), nil
}

func (s *Store) GetToolCall(_ context.Context, cluster, turnID, callID string) (assistant.ToolCall, error) {
	if err := storeutil.Required("cluster", cluster, "turn id", turnID, "call id", callID); err != nil {
		return assistant.ToolCall{}, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	call := s.toolCalls[callKey{cluster, turnID, callID}]
	if call == nil {
		return assistant.ToolCall{}, fmt.Errorf("tool call %s: %w", callID, store.ErrNotFound)
	}
	return cloneToolCall(*call), nil
}

// Requests.

func (s *Store) CreateRequest(_ context.Context, request assistant.Request) (assistant.Request, error) {
	request, err := storeutil.Request(request)
	if err != nil {
		return assistant.Request{}, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.session(request.Scope, request.SessionID) == nil {
		return assistant.Request{}, fmt.Errorf("session %s: %w", request.SessionID, store.ErrNotFound)
	}
	k := key{request.Scope.Cluster, request.ID}
	if _, ok := s.requests[k]; ok {
		return assistant.Request{}, fmt.Errorf("request %s: %w", request.ID, store.ErrExists)
	}
	request.CreatedAt = storeutil.Now()
	saved := cloneRequest(request)
	s.requests[k] = &saved
	return cloneRequest(saved), nil
}

func (s *Store) request(scope assistant.Scope, id string) *assistant.Request {
	request := s.requests[key{scope.Cluster, id}]
	if request == nil || request.Scope != scope {
		return nil
	}
	return request
}

func (s *Store) GetRequest(_ context.Context, scope assistant.Scope, id string) (assistant.Request, error) {
	if err := storeutil.Scope(scope); err != nil {
		return assistant.Request{}, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	request := s.request(scope, id)
	if request == nil {
		return assistant.Request{}, fmt.Errorf("request %s: %w", id, store.ErrNotFound)
	}
	return cloneRequest(*request), nil
}

func (s *Store) ResolveRequest(_ context.Context, scope assistant.Scope, id string, resolution store.Resolution) (assistant.Request, error) {
	if err := storeutil.Scope(scope); err != nil {
		return assistant.Request{}, err
	}
	resolution, err := storeutil.Resolution(resolution)
	if err != nil {
		return assistant.Request{}, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	request := s.request(scope, id)
	if request == nil {
		return assistant.Request{}, fmt.Errorf("request %s: %w", id, store.ErrNotFound)
	}
	if request.State != assistant.RequestPending {
		return assistant.Request{}, fmt.Errorf("request %s is %s: %w", id, request.State, store.ErrAlreadyResolved)
	}
	request.State = resolution.State
	request.Response = storeutil.Clone(resolution.Response)
	request.ResolvedBy = resolution.ResolvedBy
	request.ResolvedAt = storeutil.Now()
	return cloneRequest(*request), nil
}

func (s *Store) ListRequests(_ context.Context, scope assistant.Scope, filter store.RequestFilter) ([]assistant.Request, error) {
	if err := storeutil.Scope(scope); err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []assistant.Request
	for _, request := range s.requests {
		if request.Scope != scope ||
			(filter.SessionID != "" && request.SessionID != filter.SessionID) ||
			(filter.State != "" && request.State != filter.State) {
			continue
		}
		out = append(out, cloneRequest(*request))
	}
	sort.Slice(out, func(i, j int) bool {
		if !out[i].CreatedAt.Equal(out[j].CreatedAt) {
			return out[i].CreatedAt.Before(out[j].CreatedAt)
		}
		return out[i].ID < out[j].ID
	})
	return out, nil
}

// Attachments.

func (s *Store) PutAttachment(_ context.Context, attachment assistant.Attachment) (assistant.Attachment, error) {
	attachment, err := storeutil.Attachment(attachment)
	if err != nil {
		return assistant.Attachment{}, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	k := key{attachment.Scope.Cluster, attachment.ID}
	if _, ok := s.attachments[k]; ok {
		return assistant.Attachment{}, fmt.Errorf("attachment %s: %w", attachment.ID, store.ErrExists)
	}
	attachment.CreatedAt = storeutil.Now()
	saved := attachment
	s.attachments[k] = &saved
	return saved, nil
}

func (s *Store) attachment(scope assistant.Scope, id string) *assistant.Attachment {
	attachment := s.attachments[key{scope.Cluster, id}]
	if attachment == nil || attachment.Scope != scope {
		return nil
	}
	return attachment
}

func (s *Store) GetAttachment(_ context.Context, scope assistant.Scope, id string) (assistant.Attachment, error) {
	if err := storeutil.Scope(scope); err != nil {
		return assistant.Attachment{}, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	attachment := s.attachment(scope, id)
	if attachment == nil {
		return assistant.Attachment{}, fmt.Errorf("attachment %s: %w", id, store.ErrNotFound)
	}
	return *attachment, nil
}

func (s *Store) BindAttachment(_ context.Context, scope assistant.Scope, id, sessionID, turnID string) (assistant.Attachment, error) {
	if err := storeutil.Scope(scope); err != nil {
		return assistant.Attachment{}, err
	}
	if err := storeutil.Required("attachment id", id, "session id", sessionID); err != nil {
		return assistant.Attachment{}, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	attachment := s.attachment(scope, id)
	if attachment == nil {
		return assistant.Attachment{}, fmt.Errorf("attachment %s: %w", id, store.ErrNotFound)
	}
	if s.session(scope, sessionID) == nil {
		return assistant.Attachment{}, fmt.Errorf("session %s: %w", sessionID, store.ErrNotFound)
	}
	if attachment.SessionID != "" {
		if attachment.SessionID != sessionID {
			return assistant.Attachment{}, fmt.Errorf("attachment %s is bound to another session: %w", id, store.ErrConflict)
		}
		return *attachment, nil
	}
	attachment.SessionID, attachment.TurnID, attachment.ExpiresAt = sessionID, turnID, time.Time{}
	return *attachment, nil
}

func (s *Store) ListAttachments(_ context.Context, scope assistant.Scope, filter store.AttachmentFilter) ([]assistant.Attachment, error) {
	if err := storeutil.Scope(scope); err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []assistant.Attachment
	for _, attachment := range s.attachments {
		if attachment.Scope != scope || (filter.CreatedBy != "" && attachment.CreatedBy != filter.CreatedBy) {
			continue
		}
		draft := attachment.SessionID == ""
		switch {
		case filter.SessionID != "" && attachment.SessionID != filter.SessionID && (!filter.Drafts || !draft):
			continue
		case filter.SessionID == "" && filter.Drafts && !draft:
			continue
		}
		out = append(out, *attachment)
	}
	sort.Slice(out, func(i, j int) bool {
		if !out[i].CreatedAt.Equal(out[j].CreatedAt) {
			return out[i].CreatedAt.Before(out[j].CreatedAt)
		}
		return out[i].ID < out[j].ID
	})
	return out, nil
}

func (s *Store) DeleteAttachment(_ context.Context, scope assistant.Scope, id string) (assistant.Attachment, error) {
	if err := storeutil.Scope(scope); err != nil {
		return assistant.Attachment{}, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	attachment := s.attachment(scope, id)
	if attachment == nil {
		return assistant.Attachment{}, fmt.Errorf("attachment %s: %w", id, store.ErrNotFound)
	}
	if attachment.SessionID != "" {
		return assistant.Attachment{}, fmt.Errorf("attachment %s is bound to a session: %w", id, store.ErrConflict)
	}
	deleted := *attachment
	delete(s.attachments, key{scope.Cluster, id})
	return deleted, nil
}

func (s *Store) DeleteExpiredAttachments(_ context.Context, limit int) ([]assistant.Attachment, error) {
	limit = store.ClampLimit(limit)
	s.mu.Lock()
	defer s.mu.Unlock()
	now := storeutil.Now()
	var expired []assistant.Attachment
	for _, attachment := range s.attachments {
		orphaned := attachment.SessionID != "" && s.sessions[key{attachment.Scope.Cluster, attachment.SessionID}] == nil
		lapsed := !attachment.ExpiresAt.IsZero() && !attachment.ExpiresAt.After(now)
		if orphaned || lapsed {
			expired = append(expired, *attachment)
		}
	}
	sort.Slice(expired, func(i, j int) bool { return expired[i].CreatedAt.Before(expired[j].CreatedAt) })
	expired = expired[:min(limit, len(expired))]
	for _, attachment := range expired {
		delete(s.attachments, key{attachment.Scope.Cluster, attachment.ID})
	}
	return expired, nil
}

// Copies: nothing the store holds is ever shared with a caller.

func cloneSession(s assistant.Session) assistant.Session {
	s.Settings = storeutil.Clone(s.Settings)
	s.RuntimeState = storeutil.Clone(s.RuntimeState)
	return s
}

func cloneTurn(t assistant.Turn) assistant.Turn {
	if len(t.ActorGroups) > 0 {
		t.ActorGroups = append([]string(nil), t.ActorGroups...)
	} else {
		t.ActorGroups = nil
	}
	t.Checkpoint = storeutil.Clone(t.Checkpoint)
	t.Result = storeutil.Clone(t.Result)
	t.Error = storeutil.Clone(t.Error)
	return t
}

func cloneItem(it assistant.Item) assistant.Item {
	it.Data = storeutil.Clone(it.Data)
	return it
}

func cloneEvent(e assistant.Event) assistant.Event {
	e.Data = storeutil.Clone(e.Data)
	return e
}

func cloneToolCall(c assistant.ToolCall) assistant.ToolCall {
	c.Args = storeutil.Clone(c.Args)
	return c
}

func cloneRequest(r assistant.Request) assistant.Request {
	r.Payload = storeutil.Clone(r.Payload)
	r.Response = storeutil.Clone(r.Response)
	return r
}
