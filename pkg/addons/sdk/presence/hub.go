// Copyright 2026 The Railgrid Authors.
// Licensed under the Apache License, Version 2.0.

// Package presence provides a shared ephemeral viewer presence hub and SSE
// stream handler for Railgrid add-ons.
//
// Presence is stored purely in memory per replica and synchronized across
// replicas through a pluggable Bus (typically backed by Postgres
// LISTEN/NOTIFY). Zero database tables are required.
package presence

import (
	"bytes"
	"context"
	"encoding/json"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
)

const (
	DefaultTTL           = 60 * time.Second
	DefaultSweepInterval = 15 * time.Second

	MaxTabsPerActor        = 4
	MaxPeersPerResource    = 64
	MaxPeerIDLen           = 128
	MaxNameLen             = 128
	MaxFocusBytes          = 4096
	maxNotifyEnvelopeBytes = 7400
)

const (
	ActionUpsert     = "upsert"
	ActionRemove     = "remove"
	actionTouch      = "touch"
	actionClearFocus = "clear_focus"
)

// Bus distributes serialized presence events across replicas (for example,
// via Postgres LISTEN/NOTIFY). A nil Bus keeps presence local to one replica.
type Bus interface {
	Publish(ctx context.Context, cluster, payload string)
	Subscribe(fn func(payload string)) (cancel func())
}

// Peer represents one connected browser tab's ephemeral viewer presence.
type Peer struct {
	PeerID      string          `json:"peerId"`
	Actor       string          `json:"actor"`
	DisplayName string          `json:"displayName,omitempty"`
	Color       string          `json:"color,omitempty"`
	Focus       json.RawMessage `json:"focus,omitempty"`
	UpdatedAt   time.Time       `json:"updatedAt"`
	streamID    string
	lastSeenAt  time.Time
	originID    string
	version     uint64
}

// LastSeen returns when this peer's liveness TTL was last refreshed (falling
// back to UpdatedAt for legacy/zero-value peers). UpdatedAt tracks only actual
// state changes (Set/ClearFocus) so heartbeats never rejuvenate stale Focus.
func (p Peer) LastSeen() time.Time {
	return peerLastSeen(p)
}

// Event describes a real-time presence state change for a resource.
type Event struct {
	OriginID    string `json:"originId,omitempty"`
	Cluster     string `json:"cluster,omitempty"`
	Kind        string `json:"kind"`
	ResourceUID string `json:"resourceUid"`
	Action      string `json:"action"`
	PeerID      string `json:"peerId"`
	Actor       string `json:"actor,omitempty"`
	StreamID    string `json:"streamId,omitempty"`
	Version     uint64 `json:"version,omitempty"`
	Peer        *Peer  `json:"peer,omitempty"`
}

type resourceKey struct {
	cluster string
	kind    string
	uid     string
}

type actorKey struct {
	resource resourceKey
	actor    string
}

type versionStamp struct {
	version  uint64
	originID string
	at       time.Time
}

type subscriber struct {
	mu       sync.Mutex
	closed   bool
	ch       chan Event
	actor    string
	peerID   string
	streamID string
}

func (s *subscriber) trySend(ev Event) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return
	}
	select {
	case s.ch <- ev:
		return
	default:
		// Drop oldest unread presence delta to keep the stream non-blocking.
		select {
		case <-s.ch:
		default:
		}
		select {
		case s.ch <- ev:
		default:
		}
	}
}

func (s *subscriber) close() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.closed {
		s.closed = true
		close(s.ch)
	}
}

// Hub maintains in-memory presence rosters per (cluster, kind, resourceUID),
// fans out deltas locally and across replicas via Bus, and sweeps stale tabs
// after TTL without silent drops.
type Hub struct {
	replicaID string
	bus       Bus
	unsubBus  func()
	ttl       time.Duration
	nowFn     func() time.Time

	closeCh chan struct{}
	wg      sync.WaitGroup

	mu              sync.RWMutex
	closed          bool
	nextSubID       uint64
	subscribers     map[resourceKey]map[uint64]*subscriber
	kindSubs        map[string]map[uint64]func(Event)
	peers           map[resourceKey]map[string]Peer
	clearWatermarks map[actorKey]versionStamp
}

// NewHub constructs a Hub with production defaults (60s TTL, 15s sweep).
// Passing a nil bus keeps presence local to this replica.
func NewHub(bus Bus) *Hub {
	return NewHubWithTiming(bus, DefaultTTL, DefaultSweepInterval, nil)
}

// NewHubWithTiming constructs a Hub with custom TTL, sweep interval, and clock
// (primarily for tests). Passing a nil bus keeps presence local to this replica.
func NewHubWithTiming(bus Bus, ttl, sweepInterval time.Duration, nowFn func() time.Time) *Hub {
	if ttl <= 0 {
		ttl = DefaultTTL
	}
	if sweepInterval <= 0 {
		sweepInterval = DefaultSweepInterval
	}
	if nowFn == nil {
		nowFn = func() time.Time { return time.Now().UTC() }
	}
	h := &Hub{
		replicaID:       uuid.NewString(),
		bus:             bus,
		ttl:             ttl,
		nowFn:           nowFn,
		closeCh:         make(chan struct{}),
		subscribers:     map[resourceKey]map[uint64]*subscriber{},
		kindSubs:        map[string]map[uint64]func(Event){},
		peers:           map[resourceKey]map[string]Peer{},
		clearWatermarks: map[actorKey]versionStamp{},
	}
	if bus != nil {
		h.unsubBus = bus.Subscribe(h.handleBusPayload)
	}
	h.wg.Add(1)
	go h.sweepLoop(sweepInterval)
	return h
}

func (h *Hub) sweepLoop(interval time.Duration) {
	defer h.wg.Done()
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-h.closeCh:
			return
		case <-ticker.C:
			h.SweepExpired()
		}
	}
}

// SweepExpired prunes expired peers across all resources and emits local remove
// events so connected subscribers do not retain crashed-replica peers.
func (h *Hub) SweepExpired() {
	if h == nil {
		return
	}
	now := h.nowFn().UTC()
	var expired []Event
	wmCutoff := now.Add(-2 * h.ttl)
	h.mu.Lock()
	for key := range h.peers {
		for _, peer := range h.pruneExpiredLocked(key, now) {
			expired = append(expired, Event{
				Cluster:     key.cluster,
				Kind:        key.kind,
				ResourceUID: key.uid,
				Action:      ActionRemove,
				PeerID:      peer.PeerID,
				Actor:       peer.Actor,
				StreamID:    peer.streamID,
				Version:     peer.version,
			})
		}
	}
	for ak, wm := range h.clearWatermarks {
		if wm.at.Before(wmCutoff) {
			delete(h.clearWatermarks, ak)
		}
	}
	h.mu.Unlock()
	for _, ev := range expired {
		h.dispatchLocal(ev)
	}
}

// IsClosed reports whether Close has been called on the Hub.
func (h *Hub) IsClosed() bool {
	if h == nil {
		return true
	}
	h.mu.RLock()
	closed := h.closed
	h.mu.RUnlock()
	return closed
}

// Close shuts down the background sweep loop, unsubscribes from the bus, and
// closes all active local subscriber channels.
func (h *Hub) Close() {
	if h == nil {
		return
	}
	h.mu.Lock()
	if h.closed {
		h.mu.Unlock()
		return
	}
	h.closed = true
	close(h.closeCh)
	h.mu.Unlock()

	if h.unsubBus != nil {
		h.unsubBus()
	}
	h.wg.Wait()

	h.mu.Lock()
	defer h.mu.Unlock()
	for key, subs := range h.subscribers {
		for _, sub := range subs {
			sub.close()
		}
		delete(h.subscribers, key)
	}
	for kind := range h.kindSubs {
		delete(h.kindSubs, kind)
	}
}

// SubscribeKind invokes fn synchronously whenever an upsert or remove event
// occurs for any resource of kind (local or cross-replica).
func (h *Hub) SubscribeKind(kind string, fn func(Event)) func() {
	if h == nil || kind == "" || fn == nil {
		return func() {}
	}
	h.mu.Lock()
	if h.closed {
		h.mu.Unlock()
		return func() {}
	}
	h.nextSubID++
	id := h.nextSubID
	if h.kindSubs[kind] == nil {
		h.kindSubs[kind] = map[uint64]func(Event){}
	}
	h.kindSubs[kind][id] = fn
	h.mu.Unlock()
	return func() {
		h.mu.Lock()
		if m := h.kindSubs[kind]; m != nil {
			delete(m, id)
			if len(m) == 0 {
				delete(h.kindSubs, kind)
			}
		}
		h.mu.Unlock()
	}
}

// Subscribe registers a local receiver for presence events on (cluster, kind, uid).
func (h *Hub) Subscribe(cluster, kind, uid string) (<-chan Event, func()) {
	return h.subscribe(cluster, kind, uid, "", "", "")
}

// SubscribeStream registers a local receiver bound to a specific stream-owned
// peer tab so cap eviction or same-peerId supersession immediately closes the
// displaced subscriber channel and terminates its SSE handler goroutine.
func (h *Hub) SubscribeStream(cluster, kind, uid, actor, peerID, streamID string) (<-chan Event, func()) {
	return h.subscribe(cluster, kind, uid, actor, trimMax(peerID, MaxPeerIDLen), strings.TrimSpace(streamID))
}

func (h *Hub) subscribe(cluster, kind, uid, actor, peerID, streamID string) (<-chan Event, func()) {
	if h == nil {
		ch := make(chan Event)
		close(ch)
		return ch, func() {}
	}
	key := resourceKey{cluster: cluster, kind: kind, uid: uid}
	sub := &subscriber{
		ch:       make(chan Event, 64),
		actor:    actor,
		peerID:   peerID,
		streamID: streamID,
	}

	h.mu.Lock()
	if h.closed {
		h.mu.Unlock()
		sub.close()
		return sub.ch, func() {}
	}
	h.nextSubID++
	subID := h.nextSubID
	if h.subscribers[key] == nil {
		h.subscribers[key] = map[uint64]*subscriber{}
	}
	h.subscribers[key][subID] = sub
	h.mu.Unlock()

	var once sync.Once
	cancel := func() {
		once.Do(func() {
			h.mu.Lock()
			if subs := h.subscribers[key]; subs != nil {
				delete(subs, subID)
				if len(subs) == 0 {
					delete(h.subscribers, key)
				}
			}
			h.mu.Unlock()
			sub.close()
		})
	}
	return sub.ch, cancel
}

func (h *Hub) peerVersion(cluster, kind, uid, peerID string) uint64 {
	if h == nil || cluster == "" || kind == "" || uid == "" {
		return 0
	}
	cleanID := trimMax(peerID, MaxPeerIDLen)
	key := resourceKey{cluster: cluster, kind: kind, uid: uid}
	h.mu.RLock()
	var ver uint64
	if m := h.peers[key]; m != nil {
		ver = m[cleanID].version
	}
	h.mu.RUnlock()
	return ver
}

// Set records or updates one peer tab, enforces per-actor and per-resource caps,
// and broadcasts the update locally and across replicas. Returns false if the
// peerID is actively owned by another actor.
func (h *Hub) Set(ctx context.Context, cluster, kind, uid string, peer Peer) bool {
	return h.set(ctx, cluster, kind, uid, peer, "")
}

// SetStream records or updates one stream-owned peer tab, binding it to
// streamID so closing an older superseded stream cannot evict a newer reconnect.
func (h *Hub) SetStream(ctx context.Context, cluster, kind, uid string, peer Peer, streamID string) bool {
	return h.set(ctx, cluster, kind, uid, peer, strings.TrimSpace(streamID))
}

func (h *Hub) set(ctx context.Context, cluster, kind, uid string, peer Peer, streamID string) bool {
	if h == nil || cluster == "" || kind == "" || uid == "" || strings.TrimSpace(peer.PeerID) == "" || strings.TrimSpace(peer.Actor) == "" {
		return false
	}
	now := h.nowFn().UTC()
	peer = sanitizePeer(peer, now)
	peer.Actor = strings.TrimSpace(peer.Actor)
	peer.streamID = streamID
	peer.lastSeenAt = now
	peer.originID = h.replicaID
	key := resourceKey{cluster: cluster, kind: kind, uid: uid}

	h.mu.Lock()
	if h.closed {
		h.mu.Unlock()
		return false
	}
	accepted, stored, expired, capEvicted, closedSubs := h.upsertLocked(key, peer, now, false)
	h.mu.Unlock()
	for _, sub := range closedSubs {
		sub.close()
	}
	h.dispatchRemovals(cluster, kind, uid, expired)
	if !accepted {
		return false
	}

	for _, evPeer := range capEvicted {
		h.publish(ctx, Event{
			Cluster:     cluster,
			Kind:        kind,
			ResourceUID: uid,
			Action:      ActionRemove,
			PeerID:      evPeer.PeerID,
			Actor:       evPeer.Actor,
			StreamID:    evPeer.streamID,
			Version:     evPeer.version,
		}, true)
	}
	peerCopy := stored
	h.publish(ctx, Event{
		Cluster:     cluster,
		Kind:        kind,
		ResourceUID: uid,
		Action:      ActionUpsert,
		PeerID:      stored.PeerID,
		Actor:       stored.Actor,
		StreamID:    stored.streamID,
		Version:     stored.version,
		Peer:        &peerCopy,
	}, true)
	return true
}

// ClearFocus clears Focus on every active tab belonging to actor for
// (cluster, kind, uid), preserving stream ownership, advances a per-actor
// watermark so older in-flight upserts cannot resurrect cleared typing, and
// broadcasts upsert events locally and across replicas. Returns tabs cleared.
func (h *Hub) ClearFocus(ctx context.Context, cluster, kind, uid, actor string) int {
	if h == nil || cluster == "" || kind == "" || uid == "" || actor == "" {
		return 0
	}
	now := h.nowFn().UTC()
	key := resourceKey{cluster: cluster, kind: kind, uid: uid}

	h.mu.Lock()
	if h.closed {
		h.mu.Unlock()
		return 0
	}
	cleared, wmVersion := h.clearActorFocusLocked(key, actor, h.replicaID, 0, now)
	// Always broadcast an actor-level clear_focus event carrying our watermark
	// version so sibling replicas that have not yet observed non-empty Focus
	// (or receive delayed pre-clear upserts) still clear the actor's typing.
	h.publish(ctx, Event{
		Cluster:     cluster,
		Kind:        kind,
		ResourceUID: uid,
		Action:      actionClearFocus,
		Actor:       actor,
		Version:     wmVersion,
	}, false)
	return cleared
}

// Touch refreshes an active peer's TTL without altering its focus, UpdatedAt,
// version, or emitting redundant local frames, and propagates the snapshot
// across replicas so late-starting replicas self-heal on the next heartbeat.
// A removed peer is never resurrected by Touch.
func (h *Hub) Touch(ctx context.Context, cluster, kind, uid, peerID, actor string) bool {
	return h.touch(ctx, cluster, kind, uid, peerID, actor, "", false)
}

// TouchStream refreshes an active stream-owned peer's TTL only if it is still
// owned by streamID, preventing a half-open superseded stream from refreshing
// or broadcasting stale focus on top of a newer reconnect stream.
func (h *Hub) TouchStream(ctx context.Context, cluster, kind, uid, peerID, actor, streamID string) bool {
	return h.touch(ctx, cluster, kind, uid, peerID, actor, strings.TrimSpace(streamID), false)
}

// RefreshAuthoritative refreshes an active peer's TTL for stateless polling
// callers (such as addon-chat POST /presence), advancing its Lamport version
// without waking local watchers so dropped cross-replica NOTIFY transitions
// self-heal on the next heartbeat.
func (h *Hub) RefreshAuthoritative(ctx context.Context, cluster, kind, uid, peerID, actor string) bool {
	return h.touch(ctx, cluster, kind, uid, peerID, actor, "", true)
}

func (h *Hub) touch(ctx context.Context, cluster, kind, uid, peerID, actor, expectedStreamID string, bumpVersion bool) bool {
	if h == nil || cluster == "" || kind == "" || uid == "" {
		return false
	}
	cleanID := trimMax(peerID, MaxPeerIDLen)
	if cleanID == "" {
		return false
	}
	now := h.nowFn().UTC()
	key := resourceKey{cluster: cluster, kind: kind, uid: uid}

	h.mu.Lock()
	if h.closed {
		h.mu.Unlock()
		return false
	}
	m := h.peers[key]
	if m == nil {
		h.mu.Unlock()
		return false
	}
	existing, ok := m[cleanID]
	if !ok {
		h.mu.Unlock()
		return false
	}
	if actor != "" && existing.Actor != "" && existing.Actor != actor {
		h.mu.Unlock()
		return false
	}
	if expectedStreamID != "" && existing.streamID != "" && existing.streamID != expectedStreamID {
		h.mu.Unlock()
		return false
	}
	existing.lastSeenAt = now
	if bumpVersion {
		existing.version = nextVersion(existing.version, now)
		existing.originID = h.replicaID
	}
	m[cleanID] = existing
	peerCopy := existing
	h.mu.Unlock()

	// Cross-replica only so sibling replicas keep the peer alive (and resync
	// if they missed the initial upsert) without waking existing local browsers
	// with redundant presence frames on every heartbeat.
	h.publish(ctx, Event{
		Cluster:     cluster,
		Kind:        kind,
		ResourceUID: uid,
		Action:      actionTouch,
		PeerID:      cleanID,
		Actor:       existing.Actor,
		StreamID:    existing.streamID,
		Version:     existing.version,
		Peer:        &peerCopy,
	}, false)
	return true
}

// Remove deletes one peer tab (if present and owned by ownerActor) and
// broadcasts a remove event locally and across replicas.
func (h *Hub) Remove(ctx context.Context, cluster, kind, uid, peerID string, ownerActor ...string) bool {
	expectedActor := ""
	if len(ownerActor) > 0 {
		expectedActor = ownerActor[0]
	}
	return h.remove(ctx, cluster, kind, uid, peerID, expectedActor, "")
}

// RemoveStream deletes one peer tab only if it is still owned by ownerActor and
// the given streamID, preventing an exiting superseded stream from evicting a reconnect.
func (h *Hub) RemoveStream(ctx context.Context, cluster, kind, uid, peerID, ownerActor, streamID string) bool {
	return h.remove(ctx, cluster, kind, uid, peerID, ownerActor, strings.TrimSpace(streamID))
}

func (h *Hub) remove(ctx context.Context, cluster, kind, uid, peerID, expectedActor, expectedStreamID string) bool {
	if h == nil || cluster == "" || kind == "" || uid == "" {
		return false
	}
	cleanID := trimMax(peerID, MaxPeerIDLen)
	if cleanID == "" {
		return false
	}
	key := resourceKey{cluster: cluster, kind: kind, uid: uid}

	h.mu.Lock()
	existed := false
	var removedActor string
	var removedVersion uint64
	removedStreamID := expectedStreamID
	if m := h.peers[key]; m != nil {
		if existing, ok := m[cleanID]; ok &&
			(expectedActor == "" || existing.Actor == "" || existing.Actor == expectedActor) &&
			(expectedStreamID == "" || existing.streamID == "" || existing.streamID == expectedStreamID) {
			removedActor = existing.Actor
			removedVersion = existing.version
			if expectedStreamID == "" {
				removedVersion = nextVersion(existing.version, h.nowFn().UTC())
			}
			if removedStreamID == "" {
				removedStreamID = existing.streamID
			}
			delete(m, cleanID)
			existed = true
		}
		if len(m) == 0 {
			delete(h.peers, key)
		}
	}
	h.mu.Unlock()

	if !existed {
		// Explicit stateless Remove (e.g. POST /presence {remove: true}) still
		// propagates cross-replica when absent locally so a sibling holding the
		// peer removes it instead of waiting for TTL expiry.
		if expectedStreamID == "" && expectedActor != "" {
			h.publish(ctx, Event{
				Cluster:     cluster,
				Kind:        kind,
				ResourceUID: uid,
				Action:      ActionRemove,
				PeerID:      cleanID,
				Actor:       expectedActor,
			}, false)
		}
		return false
	}
	h.publish(ctx, Event{
		Cluster:     cluster,
		Kind:        kind,
		ResourceUID: uid,
		Action:      ActionRemove,
		PeerID:      cleanID,
		Actor:       removedActor,
		StreamID:    removedStreamID,
		Version:     removedVersion,
	}, true)
	return true
}

// Snapshot returns all non-expired peers for (cluster, kind, uid), pruning any
// expired peers and broadcasting their removals locally.
func (h *Hub) Snapshot(cluster, kind, uid string) []Peer {
	if h == nil || cluster == "" || kind == "" || uid == "" {
		return nil
	}
	now := h.nowFn().UTC()
	key := resourceKey{cluster: cluster, kind: kind, uid: uid}

	h.mu.Lock()
	expired := h.pruneExpiredLocked(key, now)
	m := h.peers[key]
	var out []Peer
	if len(m) > 0 {
		out = make([]Peer, 0, len(m))
		for _, peer := range m {
			out = append(out, peer)
		}
	}
	h.mu.Unlock()

	h.dispatchRemovals(cluster, kind, uid, expired)
	if len(out) == 0 {
		return nil
	}
	sort.Slice(out, func(i, j int) bool {
		if !out[i].UpdatedAt.Equal(out[j].UpdatedAt) {
			return out[i].UpdatedAt.Before(out[j].UpdatedAt)
		}
		return out[i].PeerID < out[j].PeerID
	})
	return out
}

func (h *Hub) upsertLocked(key resourceKey, peer Peer, now time.Time, remote bool) (bool, Peer, []Peer, []Peer, []*subscriber) {
	expired := h.pruneExpiredLocked(key, now)
	var expiredSelfVer uint64
	for _, exp := range expired {
		if exp.PeerID == peer.PeerID && exp.version > expiredSelfVer {
			expiredSelfVer = exp.version
		}
	}
	var capEvicted []Peer
	var closedSubs []*subscriber
	m := h.peers[key]
	if m == nil {
		m = map[string]Peer{}
		h.peers[key] = m
	}
	if existing, exists := m[peer.PeerID]; exists {
		if existing.Actor != "" && peer.Actor != existing.Actor {
			return false, Peer{}, expired, nil, nil
		}
		if remote && !versionNewer(peer.version, peer.originID, existing.version, existing.originID) {
			return false, Peer{}, expired, nil, nil
		}
		if peer.streamID == "" {
			peer.streamID = existing.streamID
		} else if existing.streamID != "" && existing.streamID != peer.streamID {
			closedSubs = append(closedSubs, h.detachStreamSubscribersLocked(key, existing.Actor, peer.PeerID, existing.streamID)...)
		}
		if !remote {
			baseVer := existing.version
			if peer.Actor != "" {
				if wm, ok := h.clearWatermarks[actorKey{resource: key, actor: peer.Actor}]; ok && wm.version > baseVer {
					baseVer = wm.version
				}
			}
			peer.version = nextVersion(baseVer, now)
			peer.originID = h.replicaID
		}
	} else {
		if !remote {
			baseVer := expiredSelfVer
			if peer.Actor != "" {
				if wm, ok := h.clearWatermarks[actorKey{resource: key, actor: peer.Actor}]; ok && wm.version > baseVer {
					baseVer = wm.version
				}
			}
			peer.version = nextVersion(baseVer, now)
			peer.originID = h.replicaID
		} else if peer.version == 0 {
			peer.version = nextVersion(expiredSelfVer, now)
		}
		if peer.Actor != "" {
			var actorTabs []Peer
			for _, existing := range m {
				if existing.Actor == peer.Actor {
					actorTabs = append(actorTabs, existing)
				}
			}
			for len(actorTabs) >= MaxTabsPerActor {
				oldestIdx := 0
				for i := 1; i < len(actorTabs); i++ {
					if peerOlder(actorTabs[i], actorTabs[oldestIdx]) {
						oldestIdx = i
					}
				}
				victim := actorTabs[oldestIdx]
				delete(m, victim.PeerID)
				capEvicted = append(capEvicted, victim)
				closedSubs = append(closedSubs, h.detachStreamSubscribersLocked(key, victim.Actor, victim.PeerID, victim.streamID)...)
				actorTabs = append(actorTabs[:oldestIdx], actorTabs[oldestIdx+1:]...)
			}
		}
		for len(m) >= MaxPeersPerResource {
			oldestID := ""
			var oldestPeer Peer
			for id, existing := range m {
				if oldestID == "" || peerOlder(existing, oldestPeer) {
					oldestID = id
					oldestPeer = existing
				}
			}
			if oldestID == "" {
				break
			}
			delete(m, oldestID)
			capEvicted = append(capEvicted, oldestPeer)
			closedSubs = append(closedSubs, h.detachStreamSubscribersLocked(key, oldestPeer.Actor, oldestPeer.PeerID, oldestPeer.streamID)...)
		}
	}
	if remote && peer.Actor != "" {
		if wm, ok := h.clearWatermarks[actorKey{resource: key, actor: peer.Actor}]; ok && !versionNewer(peer.version, peer.originID, wm.version, wm.originID) {
			peer.Focus = nil
		}
	}
	if peer.lastSeenAt.IsZero() {
		peer.lastSeenAt = now
	}
	m[peer.PeerID] = peer
	if len(expired) > 0 {
		filtered := expired[:0]
		for _, exp := range expired {
			if exp.PeerID != peer.PeerID {
				filtered = append(filtered, exp)
			}
		}
		expired = filtered
	}
	return true, peer, expired, capEvicted, closedSubs
}

func (h *Hub) detachStreamSubscribersLocked(key resourceKey, actor, peerID, streamID string) []*subscriber {
	subs := h.subscribers[key]
	if len(subs) == 0 {
		return nil
	}
	var detached []*subscriber
	for id, sub := range subs {
		if sub.peerID == peerID &&
			(actor == "" || sub.actor == "" || sub.actor == actor) &&
			(streamID == "" || sub.streamID == "" || sub.streamID == streamID) {
			delete(subs, id)
			detached = append(detached, sub)
		}
	}
	if len(subs) == 0 {
		delete(h.subscribers, key)
	}
	return detached
}

func nextVersion(prev uint64, now time.Time) uint64 {
	var ts uint64
	if micros := now.UnixMicro(); micros > 0 {
		ts = uint64(micros)
	} else {
		ts = 1
	}
	if ts > prev {
		return ts
	}
	return prev + 1
}

func versionNewer(vA uint64, origA string, vB uint64, origB string) bool {
	if vA != vB {
		return vA > vB
	}
	if origA == origB {
		return false
	}
	return origA > origB
}

func peerLastSeen(p Peer) time.Time {
	if !p.lastSeenAt.IsZero() {
		return p.lastSeenAt
	}
	return p.UpdatedAt
}

func peerOlder(a, b Peer) bool {
	aSeen, bSeen := peerLastSeen(a), peerLastSeen(b)
	if !aSeen.Equal(bSeen) {
		return aSeen.Before(bSeen)
	}
	return a.PeerID < b.PeerID
}

func (h *Hub) pruneExpiredLocked(key resourceKey, now time.Time) []Peer {
	m := h.peers[key]
	if len(m) == 0 {
		return nil
	}
	cutoff := now.Add(-h.ttl)
	var expired []Peer
	for peerID, peer := range m {
		if peerLastSeen(peer).Before(cutoff) {
			delete(m, peerID)
			expired = append(expired, peer)
		}
	}
	if len(m) == 0 {
		delete(h.peers, key)
	}
	return expired
}

func (h *Hub) publish(ctx context.Context, ev Event, dispatchLocal bool) {
	ev.OriginID = h.replicaID
	if dispatchLocal {
		h.dispatchLocal(ev)
	}
	if h.bus == nil {
		return
	}
	encoded, err := json.Marshal(ev)
	if err != nil {
		return
	}
	if len(encoded) > maxNotifyEnvelopeBytes && ev.Peer != nil {
		trimmed := *ev.Peer
		trimmed.Focus = nil
		ev.Peer = &trimmed
		encoded, err = json.Marshal(ev)
		if err != nil || len(encoded) > maxNotifyEnvelopeBytes {
			return
		}
	}
	if ctx == nil {
		ctx = context.Background()
	}
	h.bus.Publish(ctx, ev.Cluster, string(encoded))
}

func (h *Hub) handleBusPayload(payload string) {
	var ev Event
	if err := json.Unmarshal([]byte(payload), &ev); err != nil {
		return
	}
	if ev.OriginID == h.replicaID || ev.Cluster == "" || ev.Kind == "" || ev.ResourceUID == "" {
		return
	}
	if ev.Action != actionClearFocus && ev.PeerID == "" {
		return
	}
	now := h.nowFn().UTC()
	key := resourceKey{cluster: ev.Cluster, kind: ev.Kind, uid: ev.ResourceUID}

	h.mu.Lock()
	if h.closed {
		h.mu.Unlock()
		return
	}
	switch ev.Action {
	case actionClearFocus:
		if ev.Actor == "" {
			h.mu.Unlock()
			return
		}
		h.clearActorFocusLocked(key, ev.Actor, ev.OriginID, ev.Version, now)
	case ActionRemove:
		removed := false
		var removedStreamID string
		var removedVersion uint64
		expectedStreamID := strings.TrimSpace(ev.StreamID)
		if m := h.peers[key]; m != nil {
			if existing, ok := m[ev.PeerID]; ok &&
				(ev.Actor == "" || existing.Actor == "" || existing.Actor == ev.Actor) &&
				(expectedStreamID == "" || existing.streamID == "" || existing.streamID == expectedStreamID) &&
				(ev.Version == 0 || (expectedStreamID != "" && existing.streamID == expectedStreamID) || ev.Version >= existing.version) {
				removedStreamID = existing.streamID
				removedVersion = existing.version
				delete(m, ev.PeerID)
				removed = true
			}
			if len(m) == 0 {
				delete(h.peers, key)
			}
		}
		h.mu.Unlock()
		if removed {
			if ev.StreamID == "" {
				ev.StreamID = removedStreamID
			}
			if ev.Version < removedVersion {
				ev.Version = removedVersion
			}
			h.dispatchLocal(ev)
		}
	case actionTouch:
		expectedStreamID := strings.TrimSpace(ev.StreamID)
		if m := h.peers[key]; m != nil {
			if existing, ok := m[ev.PeerID]; ok {
				var reconciled *Peer
				var closedSubs []*subscriber
				actorOK := ev.Actor == "" || existing.Actor == "" || existing.Actor == ev.Actor
				isNewer := ev.Peer != nil && (versionNewer(ev.Version, ev.OriginID, existing.version, existing.originID) || (ev.Version == 0 && existing.version == 0))
				olderTouch := ev.Version > 0 && existing.version > 0 && ev.Version < existing.version
				streamOK := expectedStreamID == "" || existing.streamID == "" || existing.streamID == expectedStreamID || isNewer
				if actorOK && streamOK {
					if !olderTouch {
						existing.lastSeenAt = now
					}
					if expectedStreamID != "" && existing.streamID != "" && existing.streamID != expectedStreamID && isNewer {
						closedSubs = h.detachStreamSubscribersLocked(key, existing.Actor, ev.PeerID, existing.streamID)
						existing.streamID = expectedStreamID
					} else if existing.streamID == "" && !olderTouch {
						existing.streamID = expectedStreamID
					}
					if isNewer {
						updatedAt := ev.Peer.UpdatedAt
						if updatedAt.IsZero() {
							updatedAt = existing.UpdatedAt
						}
						p := sanitizePeer(*ev.Peer, updatedAt)
						if wm, hasWM := h.clearWatermarks[actorKey{resource: key, actor: existing.Actor}]; hasWM && !versionNewer(ev.Version, ev.OriginID, wm.version, wm.originID) {
							p.Focus = nil
						}
						existing.version = ev.Version
						existing.originID = ev.OriginID
						if p.DisplayName != existing.DisplayName || p.Color != existing.Color || !bytes.Equal(existing.Focus, p.Focus) {
							existing.DisplayName = p.DisplayName
							existing.Color = p.Color
							existing.Focus = p.Focus
							if !ev.Peer.UpdatedAt.IsZero() {
								existing.UpdatedAt = ev.Peer.UpdatedAt
							}
							peerCopy := existing
							reconciled = &peerCopy
						}
					}
					m[ev.PeerID] = existing
				}
				h.mu.Unlock()
				for _, sub := range closedSubs {
					sub.close()
				}
				if reconciled != nil {
					ev.Action = ActionUpsert
					ev.StreamID = reconciled.streamID
					ev.Version = reconciled.version
					ev.Peer = reconciled
					h.dispatchLocal(ev)
				}
				return
			}
		}
		h.applyRemoteUpsertLocked(key, ev, now)
	case ActionUpsert:
		h.applyRemoteUpsertLocked(key, ev, now)
	default:
		h.mu.Unlock()
	}
}

func (h *Hub) dispatchRemovals(cluster, kind, uid string, peers []Peer) {
	for _, peer := range peers {
		h.dispatchLocal(Event{
			Cluster:     cluster,
			Kind:        kind,
			ResourceUID: uid,
			Action:      ActionRemove,
			PeerID:      peer.PeerID,
			Actor:       peer.Actor,
			StreamID:    peer.streamID,
			Version:     peer.version,
		})
	}
}

// clearActorFocusLocked expects h.mu held and unlocks it before dispatching.
func (h *Hub) clearActorFocusLocked(key resourceKey, actor, originID string, remoteVersion uint64, now time.Time) (int, uint64) {
	expired := h.pruneExpiredLocked(key, now)
	ak := actorKey{resource: key, actor: actor}
	prevWM := h.clearWatermarks[ak]
	wmVersion := remoteVersion
	if wmVersion == 0 {
		maxVer := prevWM.version
		if m := h.peers[key]; m != nil {
			for _, existing := range m {
				if existing.Actor == actor && existing.version > maxVer {
					maxVer = existing.version
				}
			}
		}
		wmVersion = nextVersion(maxVer, now)
	}
	if h.clearWatermarks == nil {
		h.clearWatermarks = map[actorKey]versionStamp{}
	}
	if versionNewer(wmVersion, originID, prevWM.version, prevWM.originID) {
		h.clearWatermarks[ak] = versionStamp{version: wmVersion, originID: originID, at: now}
	}

	var updated []Peer
	if m := h.peers[key]; m != nil {
		for id, existing := range m {
			if existing.Actor != actor {
				continue
			}
			hadFocus := len(existing.Focus) > 0
			if versionNewer(wmVersion, originID, existing.version, existing.originID) {
				existing.version = wmVersion
				existing.originID = originID
				if hadFocus {
					existing.Focus = nil
					existing.UpdatedAt = now
					existing.lastSeenAt = now
					updated = append(updated, existing)
				}
				m[id] = existing
			}
		}
	}
	h.mu.Unlock()

	h.dispatchRemovals(key.cluster, key.kind, key.uid, expired)
	sort.Slice(updated, func(i, j int) bool {
		return updated[i].PeerID < updated[j].PeerID
	})
	for _, peer := range updated {
		peerCopy := peer
		h.dispatchLocal(Event{
			OriginID:    originID,
			Cluster:     key.cluster,
			Kind:        key.kind,
			ResourceUID: key.uid,
			Action:      ActionUpsert,
			PeerID:      peer.PeerID,
			Actor:       peer.Actor,
			StreamID:    peer.streamID,
			Version:     peer.version,
			Peer:        &peerCopy,
		})
	}
	return len(updated), wmVersion
}

// applyRemoteUpsertLocked expects h.mu held and unlocks it before dispatching.
func (h *Hub) applyRemoteUpsertLocked(key resourceKey, ev Event, now time.Time) {
	if ev.Peer == nil {
		h.mu.Unlock()
		return
	}
	peerTime := ev.Peer.UpdatedAt
	if peerTime.IsZero() {
		peerTime = now
	}
	p := sanitizePeer(*ev.Peer, peerTime)
	if p.PeerID == "" || p.PeerID != trimMax(ev.PeerID, MaxPeerIDLen) || strings.TrimSpace(p.Actor) == "" {
		h.mu.Unlock()
		return
	}
	p.Actor = strings.TrimSpace(p.Actor)
	p.streamID = strings.TrimSpace(ev.StreamID)
	p.lastSeenAt = now
	p.originID = ev.OriginID
	p.version = ev.Version
	accepted, stored, expired, capEvicted, closedSubs := h.upsertLocked(key, p, now, true)
	h.mu.Unlock()
	for _, sub := range closedSubs {
		sub.close()
	}
	h.dispatchRemovals(ev.Cluster, ev.Kind, ev.ResourceUID, expired)
	h.dispatchRemovals(ev.Cluster, ev.Kind, ev.ResourceUID, capEvicted)
	if !accepted {
		return
	}
	ev.Action = ActionUpsert
	ev.StreamID = stored.streamID
	ev.Version = stored.version
	ev.Peer = &stored
	h.dispatchLocal(ev)
}

func (h *Hub) dispatchLocal(ev Event) {
	key := resourceKey{cluster: ev.Cluster, kind: ev.Kind, uid: ev.ResourceUID}
	h.mu.RLock()
	subsMap := h.subscribers[key]
	var subs []*subscriber
	if len(subsMap) > 0 {
		subs = make([]*subscriber, 0, len(subsMap))
		for _, s := range subsMap {
			subs = append(subs, s)
		}
	}
	var kindListeners []func(Event)
	if km := h.kindSubs[ev.Kind]; len(km) > 0 {
		kindListeners = make([]func(Event), 0, len(km))
		for _, fn := range km {
			kindListeners = append(kindListeners, fn)
		}
	}
	h.mu.RUnlock()

	for _, s := range subs {
		s.trySend(ev)
	}
	for _, fn := range kindListeners {
		fn(ev)
	}
}

func sanitizePeer(peer Peer, now time.Time) Peer {
	peer.PeerID = trimMax(peer.PeerID, MaxPeerIDLen)
	peer.DisplayName = trimMax(peer.DisplayName, MaxNameLen)
	peer.Color = sanitizeColor(peer.Color)
	trimmedFocus := bytes.TrimSpace(peer.Focus)
	if len(trimmedFocus) == 0 || bytes.Equal(trimmedFocus, []byte("null")) || len(trimmedFocus) > MaxFocusBytes || !json.Valid(trimmedFocus) {
		peer.Focus = nil
	} else {
		var compacted bytes.Buffer
		if err := json.Compact(&compacted, trimmedFocus); err == nil {
			peer.Focus = compacted.Bytes()
		} else {
			peer.Focus = trimmedFocus
		}
	}
	peer.UpdatedAt = now
	return peer
}

func sanitizeColor(raw string) string {
	s := strings.TrimSpace(raw)
	if len(s) != 7 || s[0] != '#' {
		return ""
	}
	for i := 1; i < len(s); i++ {
		c := s[i]
		isHex := (c >= '0' && c <= '9') || (c >= 'a' && c <= 'f') || (c >= 'A' && c <= 'F')
		if !isHex {
			return ""
		}
	}
	return s
}

func trimMax(s string, maxLen int) string {
	s = strings.TrimSpace(s)
	if maxLen <= 0 || s == "" {
		return ""
	}
	if utf8.RuneCountInString(s) <= maxLen {
		return s
	}
	return string([]rune(s)[:maxLen])
}
