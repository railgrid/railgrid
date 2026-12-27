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

// Package acp implements the shared Agent Client Protocol (ACP v1) JSON-RPC 2.0
// stdio client used by Railgrid's coding-harness adapters.
package acp

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"github.com/railgrid/railgrid/pkg/addons/edges/runner/harness"
)

const (
	// MaxWireLine bounds one JSON-RPC line read from an ACP adapter's stdout.
	// Sized above base64-encoded MaxOutputImageBytes (8 MiB raw ≈ 10.7 MiB b64).
	MaxWireLine = 16 << 20
	// MaxEventData bounds serialized event payloads emitted to the runner.
	MaxEventData = 64 << 10
	// MaxMessageText bounds message/tool text emitted to the runner.
	MaxMessageText = 8 << 10
)

// WireMessage is one JSON-RPC 2.0 frame exchanged over ACP stdio.
type WireMessage struct {
	JSONRPC string          `json:"jsonrpc,omitempty"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method,omitempty"`
	Params  json.RawMessage `json:"params,omitempty"`
	Result  json.RawMessage `json:"result,omitempty"`
	Error   *RPCError       `json:"error,omitempty"`
}

// RPCError is a JSON-RPC 2.0 error object returned by an ACP server.
type RPCError struct {
	Code    int             `json:"code"`
	Message string          `json:"message"`
	Data    json.RawMessage `json:"data,omitempty"`
	Label   string          `json:"-"`
}

func (e *RPCError) Error() string {
	if e == nil {
		return ""
	}
	label := e.Label
	if label == "" {
		label = "ACP"
	}
	return fmt.Sprintf("%s error %d: %s", label, e.Code, e.Message)
}

const (
	maxMailboxSize          = 4096
	abandonedPendingCleanup = 30 * time.Second
)

type pendingCall struct {
	ch             chan WireMessage
	createsSession bool
	abandoned      bool
	onLate         func(WireMessage)
	abandonTimer   *time.Timer
}

type msgMailbox struct {
	mu      sync.Mutex
	queue   []WireMessage
	notify  chan struct{}
	closed  bool
	aliases []string
}

func newMsgMailbox() *msgMailbox {
	return &msgMailbox{notify: make(chan struct{}, 1)}
}

func (m *msgMailbox) push(msg WireMessage) {
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return
	}
	if len(m.queue) >= maxMailboxSize && !HasID(msg.ID) {
		// Drop oldest notification without ID when bounded buffer is full so
		// the connection reader never stalls other multiplexed sessions.
		for i, q := range m.queue {
			if !HasID(q.ID) {
				copy(m.queue[i:], m.queue[i+1:])
				m.queue[len(m.queue)-1] = WireMessage{}
				m.queue = m.queue[:len(m.queue)-1]
				break
			}
		}
	}
	m.queue = append(m.queue, msg)
	m.mu.Unlock()
	select {
	case m.notify <- struct{}{}:
	default:
	}
}

func (m *msgMailbox) pop() (WireMessage, bool) {
	m.mu.Lock()
	if len(m.queue) == 0 {
		m.mu.Unlock()
		return WireMessage{}, false
	}
	msg := m.queue[0]
	m.queue[0] = WireMessage{}
	m.queue = m.queue[1:]
	if len(m.queue) == 0 {
		m.queue = nil
	} else {
		select {
		case m.notify <- struct{}{}:
		default:
		}
	}
	m.mu.Unlock()
	return msg, true
}

func (m *msgMailbox) close() {
	m.mu.Lock()
	m.closed = true
	m.mu.Unlock()
	select {
	case m.notify <- struct{}{}:
	default:
	}
}

// Conn manages one bidirectional JSON-RPC 2.0 connection over stdio pipes.
// It demultiplexes JSON-RPC responses by request ID and routes session-scoped
// notifications and server-initiated requests by params.sessionId so multiple
// ACP sessions can safely share one underlying transport.
type Conn struct {
	label                string
	stdin                io.Writer
	closer               io.Closer
	writeMu              sync.Mutex
	nextID               atomic.Uint64
	pendingMu            sync.Mutex
	pending              map[uint64]pendingCall
	supportsCloseSession atomic.Bool
	routeMu              sync.Mutex
	sessions             map[string]*msgMailbox
	unscoped             []*msgMailbox
	done                 chan struct{}
	readMu               sync.Mutex
	readErr              error
	stopCh               chan struct{}
	drainOnce            sync.Once
	closeOnce            sync.Once
}

// NewConn starts reading JSON-RPC frames from stdout and writing to stdin.
// label names the harness in error messages (e.g. "antigravity ACP").
func NewConn(label string, stdin io.Writer, stdout io.Reader) *Conn {
	if label == "" {
		label = "ACP"
	}
	c := &Conn{
		label:    label,
		stdin:    stdin,
		pending:  make(map[uint64]pendingCall),
		sessions: make(map[string]*msgMailbox),
		done:     make(chan struct{}),
		stopCh:   make(chan struct{}),
	}
	if closer, ok := stdout.(io.Closer); ok {
		c.closer = closer
	}
	go c.read(stdout)
	return c
}

// EnsureSession ensures a persistent per-session mailbox exists for sessionID
// so notifications and server-initiated requests addressed to sessionID are
// buffered and isolated from other sessions on the same Conn.
func (c *Conn) EnsureSession(sessionID string) *msgMailbox {
	sessionID = strings.TrimSpace(sessionID)
	if sessionID == "" {
		return nil
	}
	c.routeMu.Lock()
	defer c.routeMu.Unlock()
	if mb, ok := c.sessions[sessionID]; ok {
		return mb
	}
	mb := newMsgMailbox()
	c.sessions[sessionID] = mb
	return mb
}

// UnregisterSession removes sessionID (and any subagent child aliases routed
// to it) from the connection's demultiplexer and closes its mailbox.
func (c *Conn) UnregisterSession(sessionID string) {
	sessionID = strings.TrimSpace(sessionID)
	if sessionID == "" {
		return
	}
	c.routeMu.Lock()
	mb, ok := c.sessions[sessionID]
	if ok {
		delete(c.sessions, sessionID)
		for _, alias := range mb.aliases {
			if c.sessions[alias] == mb {
				delete(c.sessions, alias)
			}
		}
		mb.aliases = nil
	}
	c.routeMu.Unlock()
	if ok && mb != nil {
		mb.close()
	}
}

func (c *Conn) subscribeUnscoped() (*msgMailbox, func()) {
	mb := newMsgMailbox()
	c.routeMu.Lock()
	c.unscoped = append(c.unscoped, mb)
	c.routeMu.Unlock()
	var once sync.Once
	return mb, func() {
		once.Do(func() {
			c.routeMu.Lock()
			for i, cur := range c.unscoped {
				if cur == mb {
					copy(c.unscoped[i:], c.unscoped[i+1:])
					c.unscoped[len(c.unscoped)-1] = nil
					c.unscoped = c.unscoped[:len(c.unscoped)-1]
					break
				}
			}
			c.routeMu.Unlock()
			mb.close()
		})
	}
}

func (c *Conn) registerPending(id uint64, createsSession bool) chan WireMessage {
	ch := make(chan WireMessage, 1)
	c.pendingMu.Lock()
	c.pending[id] = pendingCall{ch: ch, createsSession: createsSession}
	c.pendingMu.Unlock()
	return ch
}

// SetSupportsCloseSession records whether the remote ACP server advertises
// session/close so abandoned session/new calls on a shared connection can
// close late-arriving sessions automatically.
func (c *Conn) SetSupportsCloseSession(supported bool) {
	c.supportsCloseSession.Store(supported)
}

func (c *Conn) unregisterPending(id uint64) {
	c.pendingMu.Lock()
	if call, ok := c.pending[id]; ok {
		if call.abandonTimer != nil {
			call.abandonTimer.Stop()
		}
		delete(c.pending, id)
	}
	c.pendingMu.Unlock()
}

func (c *Conn) abandonPending(id uint64, respCh chan WireMessage, onLate func(WireMessage)) {
	c.pendingMu.Lock()
	call, ok := c.pending[id]
	if ok {
		call.abandoned = true
		call.onLate = onLate
		call.abandonTimer = time.AfterFunc(abandonedPendingCleanup, func() {
			c.unregisterPending(id)
		})
		c.pending[id] = call
		c.pendingMu.Unlock()
		return
	}
	c.pendingMu.Unlock()
	// The response raced into respCh just before we marked it abandoned.
	select {
	case msg := <-respCh:
		if onLate != nil {
			go onLate(msg)
		}
	default:
	}
}

func (c *Conn) takePending(id uint64) (pendingCall, bool) {
	c.pendingMu.Lock()
	call, ok := c.pending[id]
	if ok {
		if call.abandonTimer != nil {
			call.abandonTimer.Stop()
		}
		delete(c.pending, id)
	}
	c.pendingMu.Unlock()
	return call, ok
}

// Done is closed once the stdout reader loop exits (EOF, decode error, or Drain).
func (c *Conn) Done() <-chan struct{} {
	return c.done
}

// Alive reports whether the underlying stdout reader loop is still running.
func (c *Conn) Alive() bool {
	select {
	case <-c.done:
		return false
	default:
		return true
	}
}

// EnterIdle starts draining unscoped incoming JSON-RPC frames while no RPC
// call is active on the connection, forwarding them to handler (or replying
// -32601 to unexpected server-initiated requests when handler is nil).
func (c *Conn) EnterIdle(handler func(WireMessage)) (leave func()) {
	mb, unsub := c.subscribeUnscoped()
	return c.runIdleLoop(mb, unsub, handler)
}

// EnterIdleSession starts draining incoming JSON-RPC frames addressed to
// sessionID while no RPC call is active for that session. Calling leave stops
// the idle loop without unregistering sessionID so notifications arriving
// before the next turn remain queued in the session's mailbox.
func (c *Conn) EnterIdleSession(sessionID string, handler func(WireMessage)) (leave func()) {
	mb := c.EnsureSession(sessionID)
	if mb == nil {
		return c.EnterIdle(handler)
	}
	return c.runIdleLoop(mb, nil, handler)
}

func (c *Conn) runIdleLoop(mb *msgMailbox, cleanup func(), handler func(WireMessage)) (leave func()) {
	stopCh := make(chan struct{})
	doneCh := make(chan struct{})
	go func() {
		defer close(doneCh)
		drain := func() bool {
			for {
				select {
				case <-stopCh:
					return false
				default:
				}
				msg, ok := mb.pop()
				if !ok {
					return true
				}
				if handler != nil {
					handler(msg)
				} else if msg.Method != "" && HasID(msg.ID) {
					_ = c.RespondError(msg.ID, -32601, fmt.Sprintf("method %q is not supported while session is idle", msg.Method))
				}
			}
		}
		for {
			if !drain() {
				return
			}
			select {
			case <-stopCh:
				return
			case <-c.done:
				drain()
				return
			case <-mb.notify:
			}
		}
	}()
	var once sync.Once
	return func() {
		once.Do(func() {
			close(stopCh)
			<-doneCh
			if cleanup != nil {
				cleanup()
			}
		})
	}
}

// WaitSessionUpdate drains notifications from sessionID's mailbox until handle
// returns true, ctx is done, or the connection closes.
func (c *Conn) WaitSessionUpdate(ctx context.Context, sessionID string, handle func(WireMessage) bool) error {
	mb := c.EnsureSession(sessionID)
	if mb == nil {
		return nil
	}
	for {
		for {
			msg, ok := mb.pop()
			if !ok {
				break
			}
			if handle != nil && handle(msg) {
				return nil
			}
			if msg.Method != "" && HasID(msg.ID) {
				_ = c.RespondError(msg.ID, -32601, fmt.Sprintf("method %q is not supported while probing session", msg.Method))
			}
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-c.done:
			return c.getReadErr()
		case <-mb.notify:
		}
	}
}

func (c *Conn) getReadErr() error {
	c.readMu.Lock()
	err := c.readErr
	c.readMu.Unlock()
	if err == nil {
		return io.EOF
	}
	return err
}

func (c *Conn) setReadErr(err error) {
	c.readMu.Lock()
	if c.readErr == nil {
		c.readErr = err
	}
	c.readMu.Unlock()
}

// Drain stops delivering messages to callers while keeping stdout open so a
// terminating child can finish writing without hitting SIGPIPE or blocking on
// a full pipe buffer.
func (c *Conn) Drain() {
	c.drainOnce.Do(func() {
		close(c.stopCh)
	})
}

// Close drains and closes the underlying stdout reader when it implements io.Closer.
func (c *Conn) Close() {
	c.Drain()
	c.closeOnce.Do(func() {
		if c.closer != nil {
			_ = c.closer.Close()
		}
	})
}

func extractParamsSessionID(raw json.RawMessage) string {
	if len(raw) == 0 {
		return ""
	}
	var p struct {
		SessionID string `json:"sessionId"`
	}
	if json.Unmarshal(raw, &p) != nil {
		return ""
	}
	return strings.TrimSpace(p.SessionID)
}

func extractParamsSessionIDFromAny(params any) string {
	if params == nil {
		return ""
	}
	switch v := params.(type) {
	case map[string]any:
		if sid, ok := v["sessionId"].(string); ok {
			return strings.TrimSpace(sid)
		}
		return ""
	case json.RawMessage:
		return extractParamsSessionID(v)
	case []byte:
		return extractParamsSessionID(v)
	default:
		data, err := json.Marshal(params)
		if err != nil {
			return ""
		}
		return extractParamsSessionID(data)
	}
}

func extractSubagentChildSessionID(raw json.RawMessage) string {
	if len(raw) == 0 {
		return ""
	}
	var p struct {
		Update struct {
			SessionUpdate string `json:"sessionUpdate"`
			Type          string `json:"type"`
			SessionID     string `json:"sessionId"`
		} `json:"update"`
	}
	if json.Unmarshal(raw, &p) != nil {
		return ""
	}
	if FirstNonEmpty(p.Update.SessionUpdate, p.Update.Type) != "subagent_update" {
		return ""
	}
	return strings.TrimSpace(p.Update.SessionID)
}

func (c *Conn) routeIncoming(msg WireMessage) {
	if msg.Method == "" {
		respID, ok := parseUintID(msg.ID)
		if !ok {
			return
		}
		call, found := c.takePending(respID)
		if !found {
			return
		}
		if call.abandoned {
			if call.onLate != nil {
				go call.onLate(msg)
			}
			return
		}
		if call.createsSession && msg.Error == nil {
			if sid := ExtractSessionID(msg.Result); sid != "" {
				c.EnsureSession(sid)
			}
		}
		call.ch <- msg
		return
	}

	sessionID := extractParamsSessionID(msg.Params)
	var targets []*msgMailbox

	c.routeMu.Lock()
	if sessionID != "" {
		if mb, ok := c.sessions[sessionID]; ok {
			if msg.Method == "session/update" {
				if childID := extractSubagentChildSessionID(msg.Params); childID != "" && childID != sessionID && len(mb.aliases) < 256 {
					if _, exists := c.sessions[childID]; !exists {
						c.sessions[childID] = mb
						mb.aliases = append(mb.aliases, childID)
					}
				}
			}
			targets = []*msgMailbox{mb}
		}
	}
	if len(targets) == 0 && len(c.unscoped) > 0 {
		if HasID(msg.ID) {
			// Only route connection-level (no sessionId) server-initiated
			// requests to unscoped waiters; requests carrying a foreign
			// sessionId fall through to the -32601 responder below.
			if sessionID == "" {
				targets = []*msgMailbox{c.unscoped[len(c.unscoped)-1]}
			}
		} else {
			targets = append(targets, c.unscoped...)
		}
	}
	if len(targets) == 0 && sessionID == "" {
		// Legacy single-session fallback for notifications/requests lacking a
		// sessionId field when exactly one distinct session mailbox is registered.
		var sole *msgMailbox
		multiple := false
		for _, mb := range c.sessions {
			if sole == nil {
				sole = mb
			} else if sole != mb {
				multiple = true
				break
			}
		}
		if sole != nil && !multiple {
			targets = []*msgMailbox{sole}
		}
	}
	c.routeMu.Unlock()

	if len(targets) > 0 {
		for _, mb := range targets {
			mb.push(msg)
		}
		return
	}
	if HasID(msg.ID) {
		idCopy := append(json.RawMessage(nil), msg.ID...)
		method := msg.Method
		go func() {
			_ = c.RespondError(idCopy, -32601, fmt.Sprintf("method %q is not supported while session is idle", method))
		}()
	}
}

func (c *Conn) read(stdout io.Reader) {
	defer func() {
		close(c.done)
	}()
	scanner := bufio.NewScanner(stdout)
	scanner.Buffer(make([]byte, 4096), MaxWireLine)
	for scanner.Scan() {
		select {
		case <-c.stopCh:
			_, _ = io.Copy(io.Discard, stdout)
			return
		default:
		}
		line := bytes.TrimSpace(scanner.Bytes())
		if len(line) == 0 {
			continue
		}
		var msg WireMessage
		if err := json.Unmarshal(line, &msg); err != nil {
			c.setReadErr(fmt.Errorf("decoding %s message: %w", c.label, err))
			go func() {
				<-c.stopCh
				_, _ = io.Copy(io.Discard, stdout)
			}()
			return
		}
		if msg.Error != nil && msg.Error.Label == "" {
			msg.Error.Label = c.label
		}
		c.routeIncoming(msg)
	}
	if err := scanner.Err(); err != nil {
		c.setReadErr(err)
		go func() {
			<-c.stopCh
			_, _ = io.Copy(io.Discard, stdout)
		}()
		return
	}
	c.setReadErr(io.EOF)
}

// Notify sends a JSON-RPC 2.0 notification (no id, no response expected).
func (c *Conn) Notify(method string, params any) error {
	return c.send(map[string]any{"jsonrpc": "2.0", "method": method, "params": params})
}

// Respond sends a JSON-RPC 2.0 result for a server-initiated request id.
func (c *Conn) Respond(id json.RawMessage, result any) error {
	if !HasID(id) {
		return fmt.Errorf("%s request has no JSON-RPC id", c.label)
	}
	return c.send(map[string]any{"jsonrpc": "2.0", "id": id, "result": result})
}

// RespondError sends a JSON-RPC 2.0 error for a server-initiated request id.
func (c *Conn) RespondError(id json.RawMessage, code int, message string) error {
	if !HasID(id) {
		return fmt.Errorf("%s request has no JSON-RPC id", c.label)
	}
	return c.send(map[string]any{"jsonrpc": "2.0", "id": id, "error": map[string]any{"code": code, "message": message}})
}

// Call invokes method and waits for its matching response, routing any
// interleaved server requests or notifications to handle.
func (c *Conn) Call(ctx context.Context, method string, params any, handle func(WireMessage) error) (WireMessage, error) {
	return c.CallWithCancel(ctx, method, params, handle, nil)
}

// CallWithCancel invokes method and runs onCancel if ctx is cancelled while waiting.
func (c *Conn) CallWithCancel(ctx context.Context, method string, params any, handle func(WireMessage) error, onCancel func()) (WireMessage, error) {
	sessionID := extractParamsSessionIDFromAny(params)
	var mb *msgMailbox
	if sessionID != "" {
		mb = c.EnsureSession(sessionID)
	} else {
		var unsub func()
		mb, unsub = c.subscribeUnscoped()
		defer unsub()
	}
	id := c.nextID.Add(1)
	createsSession := method == "session/new" || method == "session/resume" || method == "session/load"
	respCh := c.registerPending(id, createsSession)
	sent := false
	completed := false
	defer func() {
		if completed || !sent || method != "session/new" {
			c.unregisterPending(id)
			return
		}
		c.abandonPending(id, respCh, func(msg WireMessage) {
			if msg.Error != nil {
				return
			}
			sid := ExtractSessionID(msg.Result)
			if sid == "" {
				return
			}
			if c.supportsCloseSession.Load() && c.Alive() {
				closeCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
				_, _ = c.Call(closeCtx, "session/close", map[string]any{"sessionId": sid}, nil)
				cancel()
			}
			c.UnregisterSession(sid)
		})
	}()

	if err := c.send(map[string]any{"jsonrpc": "2.0", "id": id, "method": method, "params": params}); err != nil {
		return WireMessage{}, err
	}
	sent = true
	dispatchMsg := func(msg WireMessage) error {
		if handle != nil {
			if err := handle(msg); err != nil {
				if ctx.Err() != nil && onCancel != nil {
					onCancel()
				}
				return err
			}
		} else if HasID(msg.ID) {
			_ = c.RespondError(msg.ID, -32601, fmt.Sprintf("method %q is not supported by this ACP client", msg.Method))
		}
		return nil
	}
	drainMailbox := func() error {
		for {
			msg, ok := mb.pop()
			if !ok {
				return nil
			}
			if err := dispatchMsg(msg); err != nil {
				return err
			}
		}
	}
	for {
		if err := drainMailbox(); err != nil {
			return WireMessage{}, err
		}
		select {
		case <-ctx.Done():
			if onCancel != nil {
				onCancel()
			}
			return WireMessage{}, ctx.Err()
		case <-mb.notify:
			if err := drainMailbox(); err != nil {
				return WireMessage{}, err
			}
		case resp := <-respCh:
			completed = true
			if err := drainMailbox(); err != nil {
				return WireMessage{}, err
			}
			if resp.Error != nil {
				return resp, resp.Error
			}
			return resp, nil
		case <-c.done:
			completed = true
			select {
			case resp := <-respCh:
				if err := drainMailbox(); err != nil {
					return WireMessage{}, err
				}
				if resp.Error != nil {
					return resp, resp.Error
				}
				return resp, nil
			default:
			}
			if err := drainMailbox(); err != nil {
				return WireMessage{}, err
			}
			return WireMessage{}, c.getReadErr()
		}
	}
}

type pendingSteerState struct {
	id      uint64
	prevID  uint64
	reply   chan<- error
	replied bool
}

func (p *pendingSteerState) finish(err error) {
	if p == nil || p.replied {
		return
	}
	p.replied = true
	if p.reply != nil {
		p.reply <- err
	}
}

func parseUintID(raw json.RawMessage) (uint64, bool) {
	if !HasID(raw) {
		return 0, false
	}
	id, err := strconv.ParseUint(strings.TrimSpace(string(raw)), 10, 64)
	if err != nil {
		return 0, false
	}
	return id, true
}

func isTerminalNonYieldResp(msg WireMessage) bool {
	if msg.Error != nil {
		return true
	}
	if len(msg.Result) == 0 {
		return false
	}
	var payload struct {
		StopReason string `json:"stopReason"`
	}
	if json.Unmarshal(msg.Result, &payload) != nil {
		return false
	}
	sr := strings.ToLower(strings.TrimSpace(payload.StopReason))
	return sr != "" && sr != "end_turn"
}

func isSteerWaitingRPCError(err *RPCError) bool {
	if err == nil || err.Code != -32603 {
		return false
	}
	msg := strings.ToLower(err.Message)
	return strings.Contains(msg, "permission") || strings.Contains(msg, "question")
}

// PromptWithSteer sends the initial session/prompt request and accepts
// concurrent steering prompts from steerCh. When the server accepts a steer,
// it yields the earlier prompt with end_turn (without usage) and continues on
// the new prompt; if the active prompt is waiting for permission or input,
// the server rejects the steer with -32603 and the earlier prompt stays alive.
func (c *Conn) PromptWithSteer(
	ctx context.Context,
	initialParams any,
	steerCh <-chan harness.SteerRequest,
	buildSteerParams func(string) map[string]any,
	onSteerAccepted func(json.RawMessage) error,
	handle func(WireMessage) error,
	onCancel func(),
) (WireMessage, error) {
	sessionID := extractParamsSessionIDFromAny(initialParams)
	var mb *msgMailbox
	if sessionID != "" {
		mb = c.EnsureSession(sessionID)
	} else {
		var unsub func()
		mb, unsub = c.subscribeUnscoped()
		defer unsub()
	}

	activeID := c.nextID.Add(1)
	activeRespCh := c.registerPending(activeID, false)
	var (
		pendingSteer *pendingSteerState
		steerRespCh  chan WireMessage
	)
	defer func() {
		c.unregisterPending(activeID)
		if pendingSteer != nil {
			c.unregisterPending(pendingSteer.id)
		}
	}()

	if err := c.send(map[string]any{"jsonrpc": "2.0", "id": activeID, "method": "session/prompt", "params": initialParams}); err != nil {
		return WireMessage{}, err
	}

	drainMailbox := func() error {
		for {
			msg, ok := mb.pop()
			if !ok {
				return nil
			}
			if handle != nil {
				if err := handle(msg); err != nil {
					if pendingSteer != nil {
						if NeedsInput(err) {
							pendingSteer.finish(harness.ErrSteerWaitingForInput)
						} else {
							pendingSteer.finish(err)
						}
						c.unregisterPending(pendingSteer.id)
						pendingSteer = nil
						steerRespCh = nil
					}
					if ctx.Err() != nil && onCancel != nil {
						onCancel()
					}
					return err
				}
			} else if msg.Method != "" && HasID(msg.ID) {
				_ = c.RespondError(msg.ID, -32601, fmt.Sprintf("method %q is not supported by this ACP client", msg.Method))
			}
		}
	}

	handleActiveResp := func(msg WireMessage) (bool, WireMessage, error) {
		if err := drainMailbox(); err != nil {
			return true, WireMessage{}, err
		}
		if pendingSteer != nil {
			if msg.Error != nil {
				pendingSteer.finish(msg.Error)
				c.unregisterPending(pendingSteer.id)
				pendingSteer = nil
				steerRespCh = nil
				return true, msg, msg.Error
			}
			if onSteerAccepted != nil {
				if err := onSteerAccepted(msg.Result); err != nil {
					pendingSteer.finish(err)
					c.unregisterPending(pendingSteer.id)
					pendingSteer = nil
					steerRespCh = nil
					return true, WireMessage{}, err
				}
			}
			activeID = pendingSteer.id
			activeRespCh = steerRespCh
			steerRespCh = nil
			pendingSteer.finish(nil)
			pendingSteer = nil
			return false, WireMessage{}, nil
		}
		if msg.Error != nil {
			return true, msg, msg.Error
		}
		return true, msg, nil
	}

	handleSteerResp := func(msg WireMessage) (bool, WireMessage, error) {
		if err := drainMailbox(); err != nil {
			return true, WireMessage{}, err
		}
		if pendingSteer == nil {
			return false, WireMessage{}, nil
		}
		if msg.Error != nil {
			if isSteerWaitingRPCError(msg.Error) {
				pendingSteer.finish(harness.ErrSteerWaitingForInput)
			} else {
				pendingSteer.finish(msg.Error)
			}
			pendingSteer = nil
			steerRespCh = nil
			return false, WireMessage{}, nil
		}
		// Some ACP adapters (e.g. Antigravity) resolve a concurrent steer
		// session/prompt immediately while the original activeID continues
		// streaming the steered turn. Treat that as an accepted steer and keep
		// waiting for activeRespCh rather than returning an empty reply early.
		if onSteerAccepted != nil {
			if err := onSteerAccepted(msg.Result); err != nil {
				pendingSteer.finish(err)
				pendingSteer = nil
				steerRespCh = nil
				return true, WireMessage{}, err
			}
		}
		pendingSteer.finish(nil)
		pendingSteer = nil
		steerRespCh = nil
		return false, WireMessage{}, nil
	}

	for {
		if err := drainMailbox(); err != nil {
			return WireMessage{}, err
		}
		// Prioritize cancellation, incoming notifications, active responses, steer
		// responses, and transport errors before accepting another steer so a
		// queued permission prompt or final response is never raced by a new steer.
		select {
		case <-ctx.Done():
			pendingSteer.finish(ctx.Err())
			if pendingSteer != nil {
				c.unregisterPending(pendingSteer.id)
				pendingSteer = nil
			}
			if onCancel != nil {
				onCancel()
			}
			return WireMessage{}, ctx.Err()
		case <-mb.notify:
			if err := drainMailbox(); err != nil {
				return WireMessage{}, err
			}
			continue
		case msg := <-activeRespCh:
			if done, resp, err := handleActiveResp(msg); done {
				return resp, err
			}
			continue
		case <-c.done:
			if err := drainMailbox(); err != nil {
				return WireMessage{}, err
			}
			for {
				select {
				case msg := <-activeRespCh:
					if done, resp, err := handleActiveResp(msg); done {
						return resp, err
					}
					continue
				default:
				}
				break
			}
			for {
				select {
				case msg := <-steerRespCh:
					if done, resp, err := handleSteerResp(msg); done {
						return resp, err
					}
					continue
				default:
				}
				break
			}
			err := c.getReadErr()
			pendingSteer.finish(err)
			if pendingSteer != nil {
				c.unregisterPending(pendingSteer.id)
				pendingSteer = nil
			}
			return WireMessage{}, err
		default:
		}
		// Prioritize activeRespCh ahead of steerRespCh when both are ready,
		// except when activeMsg carries an error or non-end_turn stopReason
		// (preserve terminal stopReason on concurrent steer adapters).
		select {
		case msg := <-steerRespCh:
			select {
			case activeMsg := <-activeRespCh:
				if isTerminalNonYieldResp(activeMsg) {
					if pendingSteer != nil {
						if activeMsg.Error != nil {
							pendingSteer.finish(activeMsg.Error)
						} else {
							pendingSteer.finish(harness.ErrSteerWaitingForInput)
						}
						c.unregisterPending(pendingSteer.id)
						pendingSteer = nil
						steerRespCh = nil
					}
					return activeMsg, activeMsg.Error
				}
				done, resp, err := handleActiveResp(activeMsg)
				if done {
					return resp, err
				}
				// activeMsg promoted pendingSteer into activeID/activeRespCh;
				// dispatch the already-received steer response as the new active response.
				if done, resp, err := handleActiveResp(msg); done {
					return resp, err
				}
			default:
				if done, resp, err := handleSteerResp(msg); done {
					return resp, err
				}
			}
			continue
		default:
		}

		activeSteerCh := steerCh
		if pendingSteer != nil {
			activeSteerCh = nil
		}
		select {
		case <-ctx.Done():
			pendingSteer.finish(ctx.Err())
			if pendingSteer != nil {
				c.unregisterPending(pendingSteer.id)
				pendingSteer = nil
			}
			if onCancel != nil {
				onCancel()
			}
			return WireMessage{}, ctx.Err()
		case <-mb.notify:
			if err := drainMailbox(); err != nil {
				return WireMessage{}, err
			}
		case msg := <-activeRespCh:
			if done, resp, err := handleActiveResp(msg); done {
				return resp, err
			}
		case msg := <-steerRespCh:
			select {
			case activeMsg := <-activeRespCh:
				if isTerminalNonYieldResp(activeMsg) {
					if pendingSteer != nil {
						if activeMsg.Error != nil {
							pendingSteer.finish(activeMsg.Error)
						} else {
							pendingSteer.finish(harness.ErrSteerWaitingForInput)
						}
						c.unregisterPending(pendingSteer.id)
						pendingSteer = nil
						steerRespCh = nil
					}
					return activeMsg, activeMsg.Error
				}
				done, resp, err := handleActiveResp(activeMsg)
				if done {
					return resp, err
				}
				if done, resp, err := handleActiveResp(msg); done {
					return resp, err
				}
			default:
				if done, resp, err := handleSteerResp(msg); done {
					return resp, err
				}
			}
		case <-c.done:
			if err := drainMailbox(); err != nil {
				return WireMessage{}, err
			}
			for {
				select {
				case msg := <-activeRespCh:
					if done, resp, err := handleActiveResp(msg); done {
						return resp, err
					}
					continue
				default:
				}
				break
			}
			for {
				select {
				case msg := <-steerRespCh:
					if done, resp, err := handleSteerResp(msg); done {
						return resp, err
					}
					continue
				default:
				}
				break
			}
			err := c.getReadErr()
			pendingSteer.finish(err)
			if pendingSteer != nil {
				c.unregisterPending(pendingSteer.id)
				pendingSteer = nil
			}
			return WireMessage{}, err
		case req, ok := <-activeSteerCh:
			if !ok {
				steerCh = nil
				continue
			}
			steerID := c.nextID.Add(1)
			steerRespCh = c.registerPending(steerID, false)
			params := buildSteerParams(req.Instructions)
			if err := c.send(map[string]any{"jsonrpc": "2.0", "id": steerID, "method": "session/prompt", "params": params}); err != nil {
				c.unregisterPending(steerID)
				steerRespCh = nil
				if req.Reply != nil {
					req.Reply <- err
				}
				return WireMessage{}, err
			}
			pendingSteer = &pendingSteerState{
				id:     steerID,
				prevID: activeID,
				reply:  req.Reply,
			}
		}
	}
}

// SteerExtMethod is the pre-standard ACP steering extension method implemented
// by claude-agent-acp and codex-acp.
const SteerExtMethod = "_session/steering"

// ExtSteerParams builds the ACP _session/steering request payload with
// idleBehavior=promptRequired so a steer racing turn completion never
// starts an untracked follow-up turn.
func ExtSteerParams(sessionID, instructions string) map[string]any {
	return map[string]any{
		"sessionId": sessionID,
		"prompt": []map[string]any{{
			"type": "text",
			"text": instructions,
		}},
		"_meta": map[string]any{
			"steering": map[string]any{
				"idleBehavior": "promptRequired",
			},
		},
	}
}

// PromptWithExtSteer sends the initial session/prompt request and injects
// mid-turn steering messages via steerMethod (e.g. "_session/steering").
// Unlike PromptWithSteer, the original session/prompt stays active while the
// extension injects into the running turn.
func (c *Conn) PromptWithExtSteer(
	ctx context.Context,
	initialParams any,
	steerCh <-chan harness.SteerRequest,
	steerMethod string,
	buildSteerParams func(string) map[string]any,
	onSteerAccepted func(json.RawMessage) error,
	handle func(WireMessage) error,
	onCancel func(),
) (WireMessage, error) {
	sessionID := extractParamsSessionIDFromAny(initialParams)
	var mb *msgMailbox
	if sessionID != "" {
		mb = c.EnsureSession(sessionID)
	} else {
		var unsub func()
		mb, unsub = c.subscribeUnscoped()
		defer unsub()
	}

	activeID := c.nextID.Add(1)
	activeRespCh := c.registerPending(activeID, false)
	var (
		pendingSteer *pendingSteerState
		steerRespCh  chan WireMessage
	)
	defer func() {
		c.unregisterPending(activeID)
		if pendingSteer != nil {
			c.unregisterPending(pendingSteer.id)
		}
	}()

	if err := c.send(map[string]any{"jsonrpc": "2.0", "id": activeID, "method": "session/prompt", "params": initialParams}); err != nil {
		return WireMessage{}, err
	}

	drainMailbox := func() error {
		for {
			msg, ok := mb.pop()
			if !ok {
				return nil
			}
			if handle != nil {
				if err := handle(msg); err != nil {
					if pendingSteer != nil {
						if NeedsInput(err) {
							pendingSteer.finish(harness.ErrSteerWaitingForInput)
						} else {
							pendingSteer.finish(err)
						}
						c.unregisterPending(pendingSteer.id)
						pendingSteer = nil
						steerRespCh = nil
					}
					if ctx.Err() != nil && onCancel != nil {
						onCancel()
					}
					return err
				}
			} else if msg.Method != "" && HasID(msg.ID) {
				_ = c.RespondError(msg.ID, -32601, fmt.Sprintf("method %q is not supported by this ACP client", msg.Method))
			}
		}
	}

	handleSteerResp := func(msg WireMessage) (bool, WireMessage, error) {
		if err := drainMailbox(); err != nil {
			return true, WireMessage{}, err
		}
		if pendingSteer == nil {
			return false, WireMessage{}, nil
		}
		if msg.Error != nil {
			if isSteerWaitingRPCError(msg.Error) {
				pendingSteer.finish(harness.ErrSteerWaitingForInput)
			} else {
				pendingSteer.finish(msg.Error)
			}
			pendingSteer = nil
			steerRespCh = nil
			return false, WireMessage{}, nil
		}
		var res struct {
			Outcome string `json:"outcome"`
			Reason  string `json:"reason"`
		}
		if len(msg.Result) > 0 {
			_ = json.Unmarshal(msg.Result, &res)
		}
		switch res.Outcome {
		case "", "injected":
			if onSteerAccepted != nil {
				if err := onSteerAccepted(msg.Result); err != nil {
					pendingSteer.finish(err)
					pendingSteer = nil
					steerRespCh = nil
					return true, WireMessage{}, err
				}
			}
			pendingSteer.finish(nil)
			pendingSteer = nil
			steerRespCh = nil
			return false, WireMessage{}, nil
		case "promptRequired":
			pendingSteer.finish(fmt.Errorf("session is not running a steerable turn (%s)", FirstNonEmpty(res.Reason, "promptRequired")))
			pendingSteer = nil
			steerRespCh = nil
			return false, WireMessage{}, nil
		default:
			pendingSteer.finish(fmt.Errorf("steer rejected with outcome %q", res.Outcome))
			pendingSteer = nil
			steerRespCh = nil
			return false, WireMessage{}, nil
		}
	}

	handleActiveResp := func(msg WireMessage) (bool, WireMessage, error) {
		if err := drainMailbox(); err != nil {
			return true, WireMessage{}, err
		}
		if pendingSteer != nil {
			if msg.Error != nil {
				pendingSteer.finish(msg.Error)
			} else {
				pendingSteer.finish(errors.New("turn finished before steer was accepted"))
			}
			c.unregisterPending(pendingSteer.id)
			pendingSteer = nil
			steerRespCh = nil
		}
		if msg.Error != nil {
			return true, msg, msg.Error
		}
		return true, msg, nil
	}

	for {
		if err := drainMailbox(); err != nil {
			return WireMessage{}, err
		}
		select {
		case <-ctx.Done():
			pendingSteer.finish(ctx.Err())
			if pendingSteer != nil {
				c.unregisterPending(pendingSteer.id)
				pendingSteer = nil
			}
			if onCancel != nil {
				onCancel()
			}
			return WireMessage{}, ctx.Err()
		case <-mb.notify:
			if err := drainMailbox(); err != nil {
				return WireMessage{}, err
			}
			continue
		case msg := <-steerRespCh:
			if done, resp, err := handleSteerResp(msg); done {
				return resp, err
			}
			continue
		case msg := <-activeRespCh:
			if done, resp, err := handleActiveResp(msg); done {
				return resp, err
			}
			continue
		case <-c.done:
			if err := drainMailbox(); err != nil {
				return WireMessage{}, err
			}
			for {
				select {
				case msg := <-activeRespCh:
					if done, resp, err := handleActiveResp(msg); done {
						return resp, err
					}
					continue
				case msg := <-steerRespCh:
					if done, resp, err := handleSteerResp(msg); done {
						return resp, err
					}
					continue
				default:
				}
				break
			}
			err := c.getReadErr()
			if pendingSteer != nil {
				c.unregisterPending(pendingSteer.id)
				pendingSteer.finish(err)
				pendingSteer = nil
			}
			return WireMessage{}, err
		default:
		}

		activeSteerCh := steerCh
		if pendingSteer != nil {
			activeSteerCh = nil
		}
		select {
		case <-ctx.Done():
			if pendingSteer != nil {
				c.unregisterPending(pendingSteer.id)
				pendingSteer.finish(ctx.Err())
				pendingSteer = nil
			}
			if onCancel != nil {
				onCancel()
			}
			return WireMessage{}, ctx.Err()
		case <-mb.notify:
			if err := drainMailbox(); err != nil {
				return WireMessage{}, err
			}
		case msg := <-steerRespCh:
			if done, resp, err := handleSteerResp(msg); done {
				return resp, err
			}
		case msg := <-activeRespCh:
			if done, resp, err := handleActiveResp(msg); done {
				return resp, err
			}
		case <-c.done:
			if err := drainMailbox(); err != nil {
				return WireMessage{}, err
			}
			for {
				select {
				case msg := <-activeRespCh:
					if done, resp, err := handleActiveResp(msg); done {
						return resp, err
					}
					continue
				case msg := <-steerRespCh:
					if done, resp, err := handleSteerResp(msg); done {
						return resp, err
					}
					continue
				default:
				}
				break
			}
			err := c.getReadErr()
			if pendingSteer != nil {
				c.unregisterPending(pendingSteer.id)
				pendingSteer.finish(err)
				pendingSteer = nil
			}
			return WireMessage{}, err
		case req, ok := <-activeSteerCh:
			if !ok {
				steerCh = nil
				continue
			}
			steerID := c.nextID.Add(1)
			steerRespCh = c.registerPending(steerID, false)
			params := buildSteerParams(req.Instructions)
			if err := c.send(map[string]any{"jsonrpc": "2.0", "id": steerID, "method": steerMethod, "params": params}); err != nil {
				c.unregisterPending(steerID)
				steerRespCh = nil
				if req.Reply != nil {
					req.Reply <- err
				}
				return WireMessage{}, err
			}
			pendingSteer = &pendingSteerState{
				id:     steerID,
				prevID: activeID,
				reply:  req.Reply,
			}
		}
	}
}

func (c *Conn) send(value any) error {
	data, err := json.Marshal(value)
	if err != nil {
		return err
	}
	data = append(data, '\n')
	c.writeMu.Lock()
	defer c.writeMu.Unlock()
	_, err = c.stdin.Write(data)
	return err
}

// HasID reports whether a JSON-RPC id field is present and non-null.
func HasID(id json.RawMessage) bool {
	id = bytes.TrimSpace(id)
	return len(id) > 0 && !bytes.Equal(id, []byte("null"))
}

// LimitedBuffer retains up to limit bytes written to it safely across goroutines.
type LimitedBuffer struct {
	mu    sync.Mutex
	buf   bytes.Buffer
	limit int
}

// NewLimitedBuffer creates a LimitedBuffer retaining at most limit bytes.
func NewLimitedBuffer(limit int) *LimitedBuffer {
	return &LimitedBuffer{limit: limit}
}

func (b *LimitedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	remaining := b.limit - b.buf.Len()
	if remaining > 0 {
		_, _ = b.buf.Write(p[:min(len(p), remaining)])
	}
	return len(p), nil
}

func (b *LimitedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// WithStderr appends bounded stderr output to err when present and not redundant.
func WithStderr(err error, stderr *LimitedBuffer) error {
	return WithRedactedStderr(err, stderr, nil)
}

// WithRedactedStderr redacts secrets from both err and stderr before appending
// bounded diagnostic stderr output.
func WithRedactedStderr(err error, stderr *LimitedBuffer, secrets []string) error {
	if err == nil {
		return nil
	}
	if len(secrets) > 0 {
		_, err = RedactResult(harness.Result{}, err, secrets)
	}
	if stderr == nil {
		return err
	}
	raw := stderr.String()
	if len(secrets) > 0 {
		raw = RedactSecrets(raw, ExpandSecrets(secrets))
	}
	text := TrimOutput([]byte(raw))
	if text == "" || strings.Contains(err.Error(), text) {
		return err
	}
	return fmt.Errorf("%w: %s", err, text)
}

// TrimOutput trims whitespace and caps diagnostic output at 512 bytes on a UTF-8 rune boundary.
func TrimOutput(data []byte) string {
	text := strings.TrimSpace(string(data))
	if len(text) <= 512 {
		return text
	}
	cut := 512
	for cut > 0 && !utf8.RuneStart(text[cut]) {
		cut--
	}
	return text[:cut]
}

// IsRPCMethodNotFound reports whether err is a JSON-RPC -32601 error.
func IsRPCMethodNotFound(err error) bool {
	var target *RPCError
	return errors.As(err, &target) && target.Code == -32601
}
