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
)

// Store keeps everything in maps.
type Store struct {
	mu         sync.Mutex
	now        func() time.Time
	memories   map[string][]store.Memory          // cluster/agentUID
	deliveries map[string][]store.WebhookDelivery // cluster/webhookUID, oldest first
	inputs     map[string]string                  // cluster/run
	options    map[string]store.RunOptions        // cluster/run
	sessions   map[string]string                  // cluster/channel/chat
	inbound    map[string]bool                    // cluster/channel/id
}

var _ store.Store = &Store{}

// New returns an empty store.
func New() *Store {
	return &Store{
		now:        time.Now,
		memories:   map[string][]store.Memory{},
		deliveries: map[string][]store.WebhookDelivery{},
		inputs:     map[string]string{},
		options:    map[string]store.RunOptions{},
		sessions:   map[string]string{},
		inbound:    map[string]bool{},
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
	s.mu.Lock()
	defer s.mu.Unlock()
	k := key(cluster, agentUID)
	now := s.now().UTC()
	notes := s.memories[k]
	if m.ID != "" {
		for i := range notes {
			if notes[i].ID == m.ID {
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

func (s *Store) ListMemories(_ context.Context, cluster, agentUID string, limit int) ([]store.Memory, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := slices.Clone(s.memories[key(cluster, agentUID)])
	slices.SortStableFunc(out, func(a, b store.Memory) int { return b.UpdatedAt.Compare(a.UpdatedAt) })
	if limit = store.ClampLimit(limit); len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}

func (s *Store) DeleteMemory(_ context.Context, cluster, agentUID, id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	k := key(cluster, agentUID)
	notes := s.memories[k]
	for i := range notes {
		if notes[i].ID == id {
			s.memories[k] = slices.Delete(notes, i, i+1)
			return nil
		}
	}
	return store.ErrNotFound
}

func (s *Store) RecordWebhookDelivery(_ context.Context, cluster string, d store.WebhookDelivery, retain int) error {
	if err := required(map[string]string{"cluster": cluster, "webhook uid": d.WebhookUID, "id": d.ID}); err != nil {
		return err
	}
	if retain <= 0 {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	k := key(cluster, d.WebhookUID)
	d.Headers = cloneMap(d.Headers)
	d.Routes = slices.Clone(d.Routes)
	all := append(s.deliveries[k], d)
	if len(all) > retain {
		all = all[len(all)-retain:]
	}
	s.deliveries[k] = all
	return nil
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

func (s *Store) FirstInbound(_ context.Context, cluster, channel, id string) (bool, error) {
	if err := required(map[string]string{"cluster": cluster, "channel": channel, "id": id}); err != nil {
		return false, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	k := key(cluster, channel, id)
	if s.inbound[k] {
		return false, nil
	}
	s.inbound[k] = true
	return true, nil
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
