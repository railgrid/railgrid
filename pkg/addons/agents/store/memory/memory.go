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

// Package memory is the agents store in process memory: for tests, and for
// a single replica that may lose everything on restart.
package memory

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/railgrid/railgrid/pkg/addons/agents/store"
	"github.com/railgrid/railgrid/pkg/addons/ai/assistant/store/feed"
)

type grantKey struct {
	cluster         string
	grantee         string
	parentAgent     string
	parentSessionID string
	owner           string
}

type prSessionKey struct {
	cluster   string
	agentName string
	sessionID string
}

// Store keeps everything in maps.
type Store struct {
	mu           sync.Mutex
	now          func() time.Time
	memories     map[string][]store.Memory                            // cluster/agentUID
	deliveries   map[string][]store.WebhookDelivery                   // cluster/webhookUID, oldest first
	inputs       map[string]string                                    // cluster/run
	options      map[string]store.RunOptions                          // cluster/run
	sessions     map[string]string                                    // cluster/channel/chat
	commands     map[string]time.Time                                 // cluster/channelUID/id
	grants       map[grantKey]time.Time                               // expiry
	pullRequests map[prSessionKey]map[string]store.SessionPullRequest // prKey -> row
	notices      feed.Feed[store.WebhookDeliveryNotice]
}

var _ store.Store = &Store{}

// New returns an empty store.
func New() *Store {
	return &Store{
		now:          time.Now,
		memories:     map[string][]store.Memory{},
		deliveries:   map[string][]store.WebhookDelivery{},
		inputs:       map[string]string{},
		options:      map[string]store.RunOptions{},
		sessions:     map[string]string{},
		commands:     map[string]time.Time{},
		grants:       map[grantKey]time.Time{},
		pullRequests: map[prSessionKey]map[string]store.SessionPullRequest{},
		notices:      feed.Feed[store.WebhookDeliveryNotice]{Resync: store.WebhookDeliveryNotice{Resync: true}},
	}
}

func key(parts ...string) string { return strings.Join(parts, "\x00") }

func required(what map[string]string) error {
	var missing []string
	for name, value := range what {
		if strings.TrimSpace(value) == "" {
			missing = append(missing, name)
		}
	}
	if len(missing) > 0 {
		slices.Sort(missing)
		return fmt.Errorf("%w: %s required", store.ErrInvalid, strings.Join(missing, ", "))
	}
	return nil
}

func (s *Store) PutMemory(_ context.Context, cluster, agentUID string, m store.Memory) (store.Memory, error) {
	if err := required(map[string]string{"cluster": cluster, "agent uid": agentUID, "body": m.Body}); err != nil {
		return store.Memory{}, err
	}
	m.OwnerUser = strings.TrimSpace(m.OwnerUser)
	s.mu.Lock()
	defer s.mu.Unlock()
	k := key(cluster, agentUID)
	now := s.now().UTC()
	notes := s.memories[k]
	if m.ID != "" {
		for i := range notes {
			if notes[i].ID == m.ID {
				if notes[i].OwnerUser != m.OwnerUser {
					return store.Memory{}, store.ErrNotFound
				}
				m.CreatedAt, m.UpdatedAt = notes[i].CreatedAt, now
				notes[i] = m
				return m, nil
			}
		}
	} else {
		m.ID = uuid.NewString()
	}
	m.CreatedAt, m.UpdatedAt = now, now
	s.memories[k] = append(notes, m)
	return m, nil
}

func (s *Store) ListMemories(_ context.Context, cluster, agentUID string, q store.MemoryQuery) ([]store.Memory, error) {
	q.OwnerUser = strings.TrimSpace(q.OwnerUser)
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []store.Memory
	for _, m := range s.memories[key(cluster, agentUID)] {
		switch {
		case q.OwnerUser == "":
			if m.OwnerUser == "" {
				out = append(out, m)
			}
		case q.IncludeShared:
			if m.OwnerUser == "" || m.OwnerUser == q.OwnerUser {
				out = append(out, m)
			}
		default:
			if m.OwnerUser == q.OwnerUser {
				out = append(out, m)
			}
		}
	}
	slices.SortStableFunc(out, func(a, b store.Memory) int { return b.UpdatedAt.Compare(a.UpdatedAt) })
	if limit := store.ClampLimit(q.Limit); len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}

func (s *Store) DeleteMemory(_ context.Context, cluster, agentUID, ownerUser, id string) error {
	ownerUser = strings.TrimSpace(ownerUser)
	s.mu.Lock()
	defer s.mu.Unlock()
	k := key(cluster, agentUID)
	notes := s.memories[k]
	for i := range notes {
		if notes[i].ID == id && notes[i].OwnerUser == ownerUser {
			s.memories[k] = slices.Delete(notes, i, i+1)
			return nil
		}
	}
	return store.ErrNotFound
}

func (s *Store) DeleteMemories(_ context.Context, cluster, agentUID string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.memories, key(cluster, agentUID))
	return nil
}

func (s *Store) RecordWebhookDelivery(_ context.Context, cluster string, d store.WebhookDelivery) error {
	if err := required(map[string]string{"cluster": cluster, "webhook uid": d.WebhookUID, "id": d.ID}); err != nil {
		return err
	}
	s.mu.Lock()
	k := key(cluster, d.WebhookUID)
	d.Headers = cloneMap(d.Headers)
	d.Routes = nil
	d.Pending, d.Outcome = true, store.OutcomePending
	if slices.ContainsFunc(s.deliveries[k], func(x store.WebhookDelivery) bool { return x.ID == d.ID }) {
		s.mu.Unlock()
		return fmt.Errorf("%w: delivery %s exists", store.ErrInvalid, d.ID)
	}
	s.deliveries[k] = append(s.deliveries[k], d)
	s.mu.Unlock()
	s.notices.Publish(store.WebhookDeliveryNotice{Cluster: cluster, WebhookName: d.WebhookName, WebhookUID: d.WebhookUID, ID: d.ID, Pending: true})
	return nil
}

func (s *Store) PendingWebhookDeliveries(_ context.Context, cluster, webhookUID string, limit int) ([]store.WebhookDelivery, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	limit = store.ClampLimit(limit)
	out := []store.WebhookDelivery{}
	for _, d := range s.deliveries[key(cluster, webhookUID)] {
		if !d.Pending || len(out) >= limit {
			continue
		}
		d.Headers = cloneMap(d.Headers)
		d.BodySize = len(d.Body)
		out = append(out, d)
	}
	return out, nil
}

func (s *Store) SettleWebhookDelivery(_ context.Context, cluster string, d store.WebhookDelivery, retain int) error {
	s.mu.Lock()
	k := key(cluster, d.WebhookUID)
	all := s.deliveries[k]
	i := slices.IndexFunc(all, func(x store.WebhookDelivery) bool { return x.ID == d.ID })
	if i < 0 {
		s.mu.Unlock()
		return store.ErrNotFound
	}
	all[i].Outcome, all[i].Reason, all[i].Routes, all[i].Pending = d.Outcome, d.Reason, slices.Clone(d.Routes), false
	all[i].Body = d.Body
	name := all[i].WebhookName
	// Keep every pending one and the newest retain settled ones.
	settled := 0
	for j := len(all) - 1; j >= 0; j-- {
		if all[j].Pending {
			continue
		}
		settled++
		if settled > max(retain, 0) {
			all = slices.Delete(all, j, j+1)
		}
	}
	s.deliveries[k] = all
	s.mu.Unlock()
	s.notices.Publish(store.WebhookDeliveryNotice{Cluster: cluster, WebhookName: name, WebhookUID: d.WebhookUID, ID: d.ID})
	return nil
}

func (s *Store) WatchWebhookDeliveries(context.Context) (<-chan store.WebhookDeliveryNotice, func(), error) {
	ch, cancel := s.notices.Subscribe()
	return ch, cancel, nil
}

func (s *Store) ListWebhookDeliveries(_ context.Context, cluster, webhookUID string, q store.WebhookDeliveryQuery) ([]store.WebhookDelivery, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	all := s.deliveries[key(cluster, webhookUID)]
	limit := store.ClampLimit(q.Limit)
	out := []store.WebhookDelivery{}
	for i := len(all) - 1; i >= 0 && len(out) < limit; i-- {
		d := all[i]
		if q.Outcome != "" && d.Outcome != q.Outcome {
			continue
		}
		if q.DeliveryID != "" && d.DeliveryID != q.DeliveryID {
			continue
		}
		if q.Trigger != "" && !slices.ContainsFunc(d.Routes, func(r store.WebhookRoute) bool { return r.Trigger == q.Trigger }) {
			continue
		}
		d.Headers = cloneMap(d.Headers)
		d.Routes = slices.Clone(d.Routes)
		out = append(out, store.Preview(d))
	}
	return out, nil
}

func (s *Store) GetWebhookDelivery(_ context.Context, cluster, webhookUID, id string) (store.WebhookDelivery, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, d := range s.deliveries[key(cluster, webhookUID)] {
		if d.ID == id {
			d.Headers = cloneMap(d.Headers)
			d.Routes = slices.Clone(d.Routes)
			d.BodySize = len(d.Body)
			return d, true, nil
		}
	}
	return store.WebhookDelivery{}, false, nil
}

func (s *Store) PurgeWebhookDeliveries(_ context.Context, cluster, webhookUID string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.deliveries, key(cluster, webhookUID))
	return nil
}

func (s *Store) PutRunInput(_ context.Context, cluster, run, input string) error {
	if err := required(map[string]string{"cluster": cluster, "run": run}); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.inputs[key(cluster, run)] = input
	return nil
}

func (s *Store) GetRunInput(_ context.Context, cluster, run string) (string, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	input, ok := s.inputs[key(cluster, run)]
	return input, ok, nil
}

func (s *Store) PutRunOptions(_ context.Context, cluster, run string, opts store.RunOptions) error {
	if err := required(map[string]string{"cluster": cluster, "run": run}); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	opts.ResultSchema = append(json.RawMessage(nil), opts.ResultSchema...)
	if opts.Callback != nil {
		cb := *opts.Callback
		opts.Callback = &cb
	}
	s.options[key(cluster, run)] = opts
	return nil
}

func (s *Store) GetRunOptions(_ context.Context, cluster, run string) (store.RunOptions, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	opts, ok := s.options[key(cluster, run)]
	return opts, ok, nil
}

func (s *Store) DeleteRunOptions(_ context.Context, cluster, run string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.options, key(cluster, run))
	return nil
}

func (s *Store) DeleteRunInput(_ context.Context, cluster, run string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.inputs, key(cluster, run))
	return nil
}

func (s *Store) ChannelSession(_ context.Context, cluster, channel, chat string) (string, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	id, ok := s.sessions[key(cluster, channel, chat)]
	return id, ok, nil
}

func (s *Store) SetChannelSession(_ context.Context, cluster, channel, chat, sessionID string) error {
	if err := required(map[string]string{"cluster": cluster, "channel": channel, "chat": chat, "session": sessionID}); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.sessions[key(cluster, channel, chat)] = sessionID
	return nil
}

func (s *Store) DeleteChannelSessions(_ context.Context, cluster, channel string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	prefix := key(cluster, channel) + "\x00"
	for k := range s.sessions {
		if strings.HasPrefix(k, prefix) {
			delete(s.sessions, k)
		}
	}
	return nil
}

func (s *Store) CommandHandled(_ context.Context, cluster, channelUID, id string) (bool, error) {
	if err := required(map[string]string{"cluster": cluster, "channel uid": channelUID, "id": id}); err != nil {
		return false, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	_, ok := s.commands[key(cluster, channelUID, id)]
	return ok, nil
}

func (s *Store) MarkCommandHandled(_ context.Context, cluster, channelUID, id string) error {
	if err := required(map[string]string{"cluster": cluster, "channel uid": channelUID, "id": id}); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.now()
	prefix := key(cluster) + "\x00"
	for k, at := range s.commands {
		if strings.HasPrefix(k, prefix) && now.Sub(at) > store.CommandRetention {
			delete(s.commands, k)
		}
	}
	s.commands[key(cluster, channelUID, id)] = now
	return nil
}

func (s *Store) DeleteCommandMarks(_ context.Context, cluster, channelUID string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	prefix := key(cluster, channelUID) + "\x00"
	for k := range s.commands {
		if strings.HasPrefix(k, prefix) {
			delete(s.commands, k)
		}
	}
	return nil
}

func (s *Store) PutDelegationGrant(_ context.Context, cluster, grantee, parentAgent, parentSessionID, owner string) error {
	if cluster == "" || grantee == "" || parentAgent == "" || parentSessionID == "" || owner == "" {
		return fmt.Errorf("%w: delegation grant fields are required", store.ErrInvalid)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.now()
	for k, expires := range s.grants {
		if k.cluster == cluster && !expires.After(now) {
			delete(s.grants, k)
		}
	}
	s.grants[grantKey{cluster: cluster, grantee: grantee, parentAgent: parentAgent, parentSessionID: parentSessionID, owner: owner}] = now.Add(store.DelegationGrantTTL)
	return nil
}

func (s *Store) HasDelegationGrant(_ context.Context, cluster, grantee, parentAgent, parentSessionID, owner string) (bool, error) {
	if cluster == "" || grantee == "" || parentAgent == "" || parentSessionID == "" || owner == "" {
		return false, nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	expires, ok := s.grants[grantKey{cluster: cluster, grantee: grantee, parentAgent: parentAgent, parentSessionID: parentSessionID, owner: owner}]
	return ok && expires.After(s.now()), nil
}

func (s *Store) DeleteDelegationGrantsBySession(_ context.Context, cluster, parentAgent, parentSessionID string) error {
	if cluster == "" || parentAgent == "" || parentSessionID == "" {
		return fmt.Errorf("%w: cluster, parent agent and parent session id are required", store.ErrInvalid)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for k := range s.grants {
		if k.cluster == cluster && k.parentAgent == parentAgent && k.parentSessionID == parentSessionID {
			delete(s.grants, k)
		}
	}
	return nil
}

func (s *Store) DeleteDelegationGrantsByAgent(_ context.Context, cluster, parentAgent string) error {
	if cluster == "" || parentAgent == "" {
		return fmt.Errorf("%w: cluster and parent agent are required", store.ErrInvalid)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for k := range s.grants {
		if k.cluster == cluster && k.parentAgent == parentAgent {
			delete(s.grants, k)
		}
	}
	return nil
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

func compareSessionPRDesc(a, b store.SessionPullRequest) int {
	if a.LastSeenSeq != b.LastSeenSeq {
		if a.LastSeenSeq > b.LastSeenSeq {
			return -1
		}
		return 1
	}
	if !a.UpdatedAt.Equal(b.UpdatedAt) {
		if a.UpdatedAt.After(b.UpdatedAt) {
			return -1
		}
		return 1
	}
	if a.Number != b.Number {
		if a.Number > b.Number {
			return -1
		}
		return 1
	}
	return strings.Compare(a.Key, b.Key)
}

func hasHTTPURLScheme(raw string) bool {
	trimmed := strings.TrimSpace(raw)
	return strings.HasPrefix(trimmed, "http://") || strings.HasPrefix(trimmed, "https://")
}

func (s *Store) UpsertSessionPullRequests(_ context.Context, cluster, agentName, sessionID string, prs []store.SessionPullRequest) (bool, error) {
	if err := required(map[string]string{"cluster": cluster, "agent name": agentName, "session id": sessionID}); err != nil {
		return false, err
	}
	if len(prs) == 0 {
		return false, nil
	}
	filtered := make([]store.SessionPullRequest, 0, len(prs))
	for _, incoming := range prs {
		key := strings.TrimSpace(incoming.Key)
		if key == "" || len(key) > store.MaxPullRequestKeyLength || incoming.Number <= 0 || !hasHTTPURLScheme(incoming.URL) {
			continue
		}
		incoming.Key = key
		incoming.URL = strings.TrimSpace(incoming.URL)
		filtered = append(filtered, incoming)
	}
	if len(filtered) == 0 {
		return false, nil
	}
	slices.SortStableFunc(filtered, func(a, b store.SessionPullRequest) int {
		return strings.Compare(a.Key, b.Key)
	})
	s.mu.Lock()
	defer s.mu.Unlock()
	sk := prSessionKey{cluster: cluster, agentName: agentName, sessionID: sessionID}
	rows := s.pullRequests[sk]
	now := s.now().UTC()
	changed := false
	for _, incoming := range filtered {
		if rows == nil {
			rows = map[string]store.SessionPullRequest{}
			s.pullRequests[sk] = rows
		}
		ts := incoming.UpdatedAt.UTC()
		if incoming.UpdatedAt.IsZero() {
			ts = now
		}
		existing, found := rows[incoming.Key]
		if !found {
			incoming.UpdatedAt = ts
			incoming.Dismissed = false
			rows[incoming.Key] = incoming
			changed = true
			continue
		}
		if existing.Dismissed {
			continue
		}
		next := existing
		rowChanged := false
		if incoming.URL != "" && incoming.URL != next.URL {
			next.URL = incoming.URL
			rowChanged = true
		}
		if incoming.Provider != "" && incoming.Provider != next.Provider {
			next.Provider = incoming.Provider
			rowChanged = true
		}
		if incoming.Host != "" && incoming.Host != next.Host {
			next.Host = incoming.Host
			rowChanged = true
		}
		if incoming.Owner != "" && incoming.Owner != next.Owner {
			next.Owner = incoming.Owner
			rowChanged = true
		}
		if incoming.Repo != "" && incoming.Repo != next.Repo {
			next.Repo = incoming.Repo
			rowChanged = true
		}
		if incoming.Number > 0 && incoming.Number != next.Number {
			next.Number = incoming.Number
			rowChanged = true
		}
		if incoming.Title != "" && incoming.TitlePriority >= next.TitlePriority {
			if incoming.Title != next.Title || incoming.TitlePriority != next.TitlePriority {
				next.Title = incoming.Title
				next.TitlePriority = incoming.TitlePriority
				rowChanged = true
			}
		}
		if incoming.State != "" && incoming.State != next.State {
			next.State = incoming.State
			rowChanged = true
		}
		if incoming.Source != "" && (next.Source == "" || prSourceRank(incoming.Source) >= prSourceRank(next.Source)) {
			if incoming.Source != next.Source {
				next.Source = incoming.Source
				rowChanged = true
			}
		}
		if incoming.LastSeenSeq > next.LastSeenSeq {
			next.LastSeenSeq = incoming.LastSeenSeq
			rowChanged = true
		}
		if ts.After(next.UpdatedAt) {
			next.UpdatedAt = ts
		}
		if rowChanged {
			rows[incoming.Key] = next
			changed = true
		}
	}
	if len(rows) > store.MaxTrackedPullRequests {
		active := make([]store.SessionPullRequest, 0, len(rows))
		for _, pr := range rows {
			if !pr.Dismissed {
				active = append(active, pr)
			}
		}
		if len(active) > store.MaxTrackedPullRequests {
			slices.SortFunc(active, compareSessionPRDesc)
			for _, pr := range active[store.MaxTrackedPullRequests:] {
				delete(rows, pr.Key)
				changed = true
			}
		}
	}
	return changed, nil
}

func (s *Store) ListSessionPullRequests(_ context.Context, cluster, agentName, sessionID string, includeDismissed bool) ([]store.SessionPullRequest, error) {
	if err := required(map[string]string{"cluster": cluster, "agent name": agentName, "session id": sessionID}); err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	rows := s.pullRequests[prSessionKey{cluster: cluster, agentName: agentName, sessionID: sessionID}]
	out := make([]store.SessionPullRequest, 0, len(rows))
	for _, pr := range rows {
		if pr.Dismissed && !includeDismissed {
			continue
		}
		out = append(out, pr)
	}
	slices.SortFunc(out, compareSessionPRDesc)
	return out, nil
}

func (s *Store) DismissSessionPullRequest(_ context.Context, cluster, agentName, sessionID string, pr store.SessionPullRequest) error {
	pr.Key = strings.TrimSpace(pr.Key)
	if err := required(map[string]string{"cluster": cluster, "agent name": agentName, "session id": sessionID, "pr key": pr.Key}); err != nil {
		return err
	}
	if len(pr.Key) > store.MaxPullRequestKeyLength {
		return fmt.Errorf("%w: pr key exceeds maximum length %d", store.ErrInvalid, store.MaxPullRequestKeyLength)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	sk := prSessionKey{cluster: cluster, agentName: agentName, sessionID: sessionID}
	rows := s.pullRequests[sk]
	if rows == nil {
		rows = map[string]store.SessionPullRequest{}
		s.pullRequests[sk] = rows
	}
	now := s.now().UTC()
	if existing, found := rows[pr.Key]; found {
		existing.Dismissed = true
		existing.UpdatedAt = now
		rows[pr.Key] = existing
	} else {
		pr.Dismissed = true
		pr.UpdatedAt = now
		rows[pr.Key] = pr
	}
	if len(rows) > store.MaxDismissedPullRequests {
		dismissed := make([]store.SessionPullRequest, 0, len(rows))
		for _, row := range rows {
			if row.Dismissed {
				dismissed = append(dismissed, row)
			}
		}
		if len(dismissed) > store.MaxDismissedPullRequests {
			slices.SortFunc(dismissed, func(a, b store.SessionPullRequest) int {
				if !a.UpdatedAt.Equal(b.UpdatedAt) {
					if a.UpdatedAt.After(b.UpdatedAt) {
						return -1
					}
					return 1
				}
				return strings.Compare(a.Key, b.Key)
			})
			for _, row := range dismissed[store.MaxDismissedPullRequests:] {
				delete(rows, row.Key)
			}
		}
	}
	return nil
}

func (s *Store) DeleteSessionPullRequestsBySession(_ context.Context, cluster, agentName, sessionID string) error {
	if err := required(map[string]string{"cluster": cluster, "agent name": agentName, "session id": sessionID}); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.pullRequests, prSessionKey{cluster: cluster, agentName: agentName, sessionID: sessionID})
	return nil
}

func (s *Store) DeleteSessionPullRequestsByAgent(_ context.Context, cluster, agentName string) error {
	if err := required(map[string]string{"cluster": cluster, "agent name": agentName}); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for sk := range s.pullRequests {
		if sk.cluster == cluster && sk.agentName == agentName {
			delete(s.pullRequests, sk)
		}
	}
	return nil
}

func (s *Store) Close() error { return nil }

func cloneMap(m map[string]string) map[string]string {
	if m == nil {
		return nil
	}
	out := make(map[string]string, len(m))
	for k, v := range m {
		out[k] = v
	}
	return out
}
