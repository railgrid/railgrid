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

// Package tunnel is the reverse tunnels of the edges add-on: the ConnManager
// that holds the dialer of every tunnel this replica terminates, the Registry
// that says which replica holds which, and the relay between replicas. What
// puts tunnels in and what dials through them are agents
// and virtual-workspaces/edges.
//
// Multi-replica: revdial dialers are still process-local (the dialer IS the
// accepted socket), but with a Registry wired (SetRegistry) the ConnManager
// claims, renews and releases a Lease per tunnel in the add-on workspace.
// Those Leases are the only place tunnel liveness is recorded: the edge
// lifecycle reconciler derives Edge status.connected/phase/lastHeartbeatTime
// from them, and the tunnel plane never writes those fields itself. With a
// relay token as well, the ConnManager becomes cluster-aware — Load resolves
// peer-held tunnels to relayed remoteDialers, HasConnection/Keys answer
// fleet-wide, and revdial pickups are forwarded to the owning replica by the
// replica-addressed pickup path. Each agent keeps exactly one control
// connection, to whichever replica the Service handed it.
package tunnel

import (
	"context"
	"net"
	"strings"
	"sync"
	"time"

	"k8s.io/apimachinery/pkg/types"
	"k8s.io/klog/v2"

	"github.com/railgrid/railgrid/pkg/addons/sdk/revdial"
)

// connManagerSweepInterval is how often the ConnManager checks for and evicts
// stale (closed) tunnel entries, and renews this replica's registry leases.
const connManagerSweepInterval = 30 * time.Second

// registryWriteTimeout bounds the lease writes hooked onto Store/Delete so a
// slow kcp cannot stall the agent-ingress handler.
const registryWriteTimeout = 10 * time.Second

// Dialer opens connections down an edge tunnel. Locally held tunnels are
// *revdial.Dialer; tunnels held by a peer replica are relayed remoteDialers.
type Dialer interface {
	Dial(ctx context.Context) (net.Conn, error)
}

// closable is the optional liveness facet of a local entry; *revdial.Dialer
// implements it and the sweeper uses it to evict dead tunnels.
type closable interface {
	IsClosed() bool
}

// ConnManager manages edge tunnels keyed by "{resource}/{cluster}/{name}/{uid}".
// It is shared between the agent endpoint (writes) and the verbs
// handler (reads). Local entries are live revdial dialers; with a Registry
// wired, reads fall through to the fleet-wide ownership map.
type ConnManager struct {
	mu    sync.RWMutex
	dials map[string]Dialer
	// hostnames is what each local tunnel's agent reported as its hostname,
	// which a claim of the tunnel's lease records.
	hostnames map[string]string
	// streams is the connections open through each local tunnel, closed
	// with it by CloseLocal.
	streams streams

	registry   *Registry // nil = no lease registry (tests / no kcp credential)
	relayToken string    // "" = registry without peer relay (single-replica)

	// hooks are invoked, outside the lock, with the edge key after a tunnel is
	// stored or removed on THIS replica. The edge lifecycle reconciler feeds
	// them into a controller source so connect/disconnect reconcile at once
	// rather than on the next Lease watch event.
	hooks []func(key string)
}

// NewConnManager creates a new, empty ConnManager.
func NewConnManager() *ConnManager {
	return &ConnManager{
		dials:     make(map[string]Dialer),
		hostnames: make(map[string]string),
	}
}

// SetRegistry wires the lease registry: Store/Delete claim and release
// registry leases and the sweeper renews them, which is how tunnel liveness
// reaches the edge lifecycle reconciler on every replica. With a non-empty
// relayToken, Load additionally resolves peer-held tunnels to relayed dialers
// authenticated with it (multi-replica routing); with an empty token the
// registry is bookkeeping only and a tunnel held elsewhere reports as absent.
// Call once before serving.
func (c *ConnManager) SetRegistry(reg *Registry, relayToken string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.registry = reg
	c.relayToken = relayToken
}

func (c *ConnManager) getRegistry() (*Registry, string) {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.registry, c.relayToken
}

// OnChange registers fn to be called with the edge key whenever a tunnel is
// stored on, or removed from, this replica. Hooks must not block: they run on
// the agent-ingress and sweeper goroutines.
func (c *ConnManager) OnChange(fn func(key string)) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.hooks = append(c.hooks, fn)
}

func (c *ConnManager) notify(key string) {
	c.mu.RLock()
	hooks := append([]func(string){}, c.hooks...)
	c.mu.RUnlock()
	for _, fn := range hooks {
		fn(key)
	}
}

// StartSweeper starts a background goroutine that periodically evicts closed
// dialers from the connection map and renews this replica's registry leases.
// The renewal is the one thing here on a clock, and it paces what cannot be
// watched: whether the sockets this replica holds are still up. Tunnels
// whose lease asks for them to be closed (their edge is being deleted, or is
// gone) are closed instead of renewed. Call this once after creating the
// ConnManager. The goroutine exits when stop is closed.
func (c *ConnManager) StartSweeper(stop <-chan struct{}) {
	logger := klog.Background().WithName("connman-sweeper")
	go func() {
		ticker := time.NewTicker(connManagerSweepInterval)
		defer ticker.Stop()
		for {
			select {
			case <-stop:
				return
			case <-ticker.C:
				c.sweep(logger)
			}
		}
	}()
}

// sweep is one pass of the sweeper.
func (c *ConnManager) sweep(logger klog.Logger) {
	c.sweepClosed(logger)
	reg, _ := c.getRegistry()
	if reg == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), registryWriteTimeout)
	defer cancel()
	for _, key := range reg.RenewOwned(ctx, c.localClaims(), c.holds) {
		if c.CloseLocal(key) {
			logger.Info("Closed a tunnel its lease asked to be closed; the edge is being deleted or is gone", "key", key)
		}
	}
}

// sweepClosed removes entries whose Dialer has been closed but whose cleanup
// goroutine (waiting on <-dialer.Done()) may not have run yet, and releases
// their registry claim as that goroutine would have.
func (c *ConnManager) sweepClosed(logger klog.Logger) {
	var evicted []string
	c.mu.Lock()
	for key, d := range c.dials {
		if cl, ok := d.(closable); ok && cl.IsClosed() {
			logger.Info("Evicting stale tunnel entry", "key", key)
			delete(c.dials, key)
			delete(c.hostnames, key)
			evicted = append(evicted, key)
		}
	}
	c.mu.Unlock()
	reg, _ := c.getRegistry()
	for _, key := range evicted {
		if reg != nil {
			ctx, cancel := context.WithTimeout(context.Background(), registryWriteTimeout)
			reg.ReleaseTunnel(ctx, key)
			cancel()
		}
		c.notify(key)
	}
}

// localClaims is key → reported hostname for every tunnel this replica
// terminates: what the sweeper renews, or claims again.
func (c *ConnManager) localClaims() map[string]string {
	c.mu.RLock()
	defer c.mu.RUnlock()
	out := make(map[string]string, len(c.dials))
	for key := range c.dials {
		out[key] = c.hostnames[key]
	}
	return out
}

// holds reports whether this replica still terminates a live tunnel for
// key. Unlike LoadLocal it evicts nothing: it is the sweeper's check that a
// lease it just claimed still has a socket behind it.
func (c *ConnManager) holds(key string) bool {
	c.mu.RLock()
	d, ok := c.dials[key]
	c.mu.RUnlock()
	if !ok {
		return false
	}
	cl, isClosable := d.(closable)
	return !isClosable || !cl.IsClosed()
}

// CloseLocal closes the tunnel this replica terminates for key, and every
// connection open through it (an SSH session, a kubectl stream, a peer's
// relay), and reports whether there was a tunnel. The handler parked on the
// tunnel then removes it and releases its lease. A tunnel held by a peer is
// not closed here: its lease carries the request to the holder
// (RequestClose).
func (c *ConnManager) CloseLocal(key string) bool {
	c.mu.RLock()
	d, ok := c.dials[key]
	c.mu.RUnlock()
	if ok {
		if closer, isCloser := d.(interface{ Close() error }); isCloser {
			_ = closer.Close()
		}
	}
	c.streams.closeAll(key)
	return ok
}

// Store saves d under key, replacing any existing entry, and claims the
// edge's registry lease so peers route to this replica. hostname is what the
// agent reported, recorded on the lease.
//
// An agent that reconnects — pod restart, chart upgrade, network blip — dials a
// fresh tunnel under the SAME key while the superseded handler is still parked
// on <-dialer.Done(). Store therefore closes the dialer it displaces, so that
// handler wakes now instead of whenever its half-open socket happens to die.
// Paired with DeleteIf, that keeps a stale handler's cleanup from tearing down
// the live tunnel that replaced it.
func (c *ConnManager) Store(key string, d *revdial.Dialer, hostname string) {
	c.mu.Lock()
	prev := c.dials[key]
	c.dials[key] = d
	c.hostnames[key] = hostname
	c.mu.Unlock()

	// Only local entries are ever stored, so this assertion holds; relayed
	// remoteDialers are built per-Load and belong to a peer, never to us.
	if old, ok := prev.(*revdial.Dialer); ok && old != d {
		_ = old.Close()
	}

	if reg, _ := c.getRegistry(); reg != nil {
		ctx, cancel := context.WithTimeout(context.Background(), registryWriteTimeout)
		defer cancel()
		if err := reg.ClaimTunnel(ctx, key, hostname); err != nil {
			klog.Background().Error(err, "claiming tunnel lease; the edge stays Disconnected and peers cannot route to it until the sweeper claims it again", "key", key)
		}
	}
	// After the claim, so a hook-driven reconcile that reads the lease sees it.
	c.notify(key)
}

// Load returns a Dialer for key: the local revdial dialer when this replica
// terminates the tunnel (wrapped so that what it opens is closed with the
// tunnel by CloseLocal), a relayed dialer when a fresh registry lease names a
// peer, or (nil, false) when no replica holds it.
func (c *ConnManager) Load(key string) (Dialer, bool) {
	if d, ok := c.LoadLocal(key); ok {
		return &trackingDialer{Dialer: d, key: key, streams: &c.streams}, true
	}
	reg, token := c.getRegistry()
	if reg == nil || token == "" {
		// No registry, or a registry without peer relay: only local tunnels
		// are dialable from this replica.
		return nil, false
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	addr, ok := reg.LookupTunnel(ctx, key)
	if !ok || addr == reg.SelfAddr() {
		// A self-addressed lease without a local dialer is a stale claim from
		// a tunnel that just died; report unavailable rather than relaying to
		// ourselves.
		return nil, false
	}
	return &remoteDialer{addr: addr, key: key, token: token}, true
}

// LoadLocal returns the locally terminated dialer for key, never a relayed
// one — the relay handler and event-subscriber gating use it to avoid relay
// recursion and duplicate subscribers.
func (c *ConnManager) LoadLocal(key string) (Dialer, bool) {
	c.mu.RLock()
	d, ok := c.dials[key]
	c.mu.RUnlock()
	if !ok {
		return nil, false
	}
	// Fast-path stale entry eviction: if the dialer is already closed,
	// remove it and report not-found so callers get a clean 502 immediately
	// rather than a confusing dial error.
	if cl, isClosable := d.(closable); isClosable && cl.IsClosed() {
		c.mu.Lock()
		// Re-check under write lock in case another goroutine already replaced it.
		if current, exists := c.dials[key]; exists && current == d {
			delete(c.dials, key)
			delete(c.hostnames, key)
		}
		c.mu.Unlock()
		return nil, false
	}
	return d, true
}

// DeleteIf removes the entry for key only if it is still d, releases the
// registry claim when it does, and reports whether it deleted anything.
//
// The delete MUST be identity-checked. Keys are stable across reconnects
// ("{resource}/{cluster}/{name}/{uid}"), so an unconditional delete on the tunnel-
// close path is a use-after-replace: by the time a superseded handler runs its
// cleanup, the agent has often already registered a healthy tunnel under the
// same key, and erasing it strands a connected agent with no route. The failure
// is silent and permanent — a verb answers "no active tunnel found for edge"
// while the agent, whose socket is genuinely fine, sees no error and so never
// reconnects. Only the sweeper's IsClosed check or an agent restart clears it.
func (c *ConnManager) DeleteIf(key string, d Dialer) bool {
	c.mu.Lock()
	current, exists := c.dials[key]
	if !exists || current != d {
		c.mu.Unlock()
		return false
	}
	delete(c.dials, key)
	delete(c.hostnames, key)
	c.mu.Unlock()

	if reg, _ := c.getRegistry(); reg != nil {
		ctx, cancel := context.WithTimeout(context.Background(), registryWriteTimeout)
		defer cancel()
		reg.ReleaseTunnel(ctx, key)
	}
	c.notify(key)
	return true
}

// HasConnection returns true if ANY replica holds an active tunnel for key.
func (c *ConnManager) HasConnection(key string) bool {
	_, ok := c.Load(key)
	return ok
}

// HasLocalConnection returns true only when THIS replica terminates the
// tunnel for key.
func (c *ConnManager) HasLocalConnection(key string) bool {
	_, ok := c.LoadLocal(key)
	return ok
}

// Keys returns the fleet-wide set of connected edge keys: this replica's live
// dialers plus every fresh registry claim.
func (c *ConnManager) Keys() []string {
	seen := map[string]bool{}
	for _, k := range c.LocalKeys() {
		seen[k] = true
	}
	if reg, _ := c.getRegistry(); reg != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		for k := range reg.ListTunnels(ctx) {
			seen[k] = true
		}
	}
	keys := make([]string, 0, len(seen))
	for k := range seen {
		keys = append(keys, k)
	}
	return keys
}

// LocalKeys returns the keys of tunnels terminated by this replica.
func (c *ConnManager) LocalKeys() []string {
	c.mu.RLock()
	defer c.mu.RUnlock()
	keys := make([]string, 0, len(c.dials))
	for k := range c.dials {
		keys = append(keys, k)
	}
	return keys
}

// EdgeConnKey is the key an edge's tunnel is registered under:
// "{resource}/{cluster}/{name}/{uid}". The UID makes it the tunnel of one
// incarnation of the edge: an edge deleted and created again under the same
// name has another key, so it is never routed to, nor reported Connected
// from, its predecessor's tunnel.
func EdgeConnKey(resource, cluster, name string, uid types.UID) string {
	return resource + "/" + cluster + "/" + name + "/" + string(uid)
}

// ParseEdgeConnKey splits a conn key back into (resource, cluster, name, uid).
// ok is false for anything that is not exactly four non-empty "/"-separated
// parts.
func ParseEdgeConnKey(key string) (resource, cluster, name string, uid types.UID, ok bool) {
	parts := strings.Split(key, "/")
	if len(parts) != 4 || parts[0] == "" || parts[1] == "" || parts[2] == "" || parts[3] == "" {
		return "", "", "", "", false
	}
	return parts[0], parts[1], parts[2], types.UID(parts[3]), true
}
