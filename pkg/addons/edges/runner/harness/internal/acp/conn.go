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
	"unicode/utf8"

	"github.com/railgrid/railgrid/pkg/addons/edges/runner/harness"
)

const (
	// MaxWireLine bounds one JSON-RPC line read from an ACP adapter's stdout.
	MaxWireLine = 2 << 20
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

// Conn manages one bidirectional JSON-RPC 2.0 connection over stdio pipes.
type Conn struct {
	label     string
	stdin     io.Writer
	closer    io.Closer
	writeMu   sync.Mutex
	nextID    atomic.Uint64
	messages  chan WireMessage
	done      chan struct{}
	readMu    sync.Mutex
	readErr   error
	stopCh    chan struct{}
	drainOnce sync.Once
	closeOnce sync.Once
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
		messages: make(chan WireMessage, 64),
		done:     make(chan struct{}),
		stopCh:   make(chan struct{}),
	}
	if closer, ok := stdout.(io.Closer); ok {
		c.closer = closer
	}
	go c.read(stdout)
	return c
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

// EnterIdle starts draining incoming JSON-RPC frames while no RPC call is
// active on the connection, forwarding them to handler (or replying -32601 to
// unexpected server-initiated requests when handler is nil). Calling the
// returned leave function stops the idle loop and waits for it to exit so no
// concurrent reader touches c.messages after leave returns.
func (c *Conn) EnterIdle(handler func(WireMessage)) (leave func()) {
	stopCh := make(chan struct{})
	doneCh := make(chan struct{})
	go func() {
		defer close(doneCh)
		for {
			select {
			case <-stopCh:
				return
			case msg, ok := <-c.messages:
				if !ok {
					return
				}
				if handler != nil {
					handler(msg)
				} else if msg.Method != "" && HasID(msg.ID) {
					_ = c.RespondError(msg.ID, -32601, fmt.Sprintf("method %q is not supported while session is idle", msg.Method))
				}
			}
		}
	}()
	var once sync.Once
	return func() {
		once.Do(func() {
			close(stopCh)
			<-doneCh
		})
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

func (c *Conn) read(stdout io.Reader) {
	defer func() {
		close(c.messages)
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
		select {
		case c.messages <- msg:
		case <-c.stopCh:
			_, _ = io.Copy(io.Discard, stdout)
			return
		}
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
	id := c.nextID.Add(1)
	if err := c.send(map[string]any{"jsonrpc": "2.0", "id": id, "method": method, "params": params}); err != nil {
		return WireMessage{}, err
	}
	want := strconv.FormatUint(id, 10)
	for {
		select {
		case <-ctx.Done():
			if onCancel != nil {
				onCancel()
			}
			return WireMessage{}, ctx.Err()
		case msg, ok := <-c.messages:
			if !ok {
				return WireMessage{}, c.getReadErr()
			}
			if msg.Method != "" {
				if handle != nil {
					if err := handle(msg); err != nil {
						if ctx.Err() != nil && onCancel != nil {
							onCancel()
						}
						return WireMessage{}, err
					}
				} else if HasID(msg.ID) {
					_ = c.RespondError(msg.ID, -32601, fmt.Sprintf("method %q is not supported by this ACP client", msg.Method))
				}
				continue
			}
			if HasID(msg.ID) && string(bytes.TrimSpace(msg.ID)) == want {
				if msg.Error != nil {
					return msg, msg.Error
				}
				return msg, nil
			}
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
	activeID := c.nextID.Add(1)
	if err := c.send(map[string]any{"jsonrpc": "2.0", "id": activeID, "method": "session/prompt", "params": initialParams}); err != nil {
		return WireMessage{}, err
	}

	var pendingSteer *pendingSteerState

	processMsg := func(msg WireMessage) (bool, WireMessage, error) {
		if msg.Method != "" {
			if handle != nil {
				if err := handle(msg); err != nil {
					if pendingSteer != nil {
						if NeedsInput(err) {
							pendingSteer.finish(harness.ErrSteerWaitingForInput)
						} else {
							pendingSteer.finish(err)
						}
						pendingSteer = nil
					}
					if ctx.Err() != nil && onCancel != nil {
						onCancel()
					}
					return true, WireMessage{}, err
				}
			}
			return false, WireMessage{}, nil
		}
		respID, ok := parseUintID(msg.ID)
		if !ok {
			return false, WireMessage{}, nil
		}
		if pendingSteer != nil {
			if respID == pendingSteer.id {
				if msg.Error != nil {
					if isSteerWaitingRPCError(msg.Error) {
						pendingSteer.finish(harness.ErrSteerWaitingForInput)
					} else {
						pendingSteer.finish(msg.Error)
					}
					pendingSteer = nil
					return false, WireMessage{}, nil
				}
				pendingSteer.finish(nil)
				pendingSteer = nil
				return true, msg, nil
			}
			if respID == pendingSteer.prevID {
				if msg.Error != nil {
					pendingSteer.finish(msg.Error)
					pendingSteer = nil
					return true, msg, msg.Error
				}
				if onSteerAccepted != nil {
					if err := onSteerAccepted(msg.Result); err != nil {
						pendingSteer.finish(err)
						pendingSteer = nil
						return true, WireMessage{}, err
					}
				}
				activeID = pendingSteer.id
				pendingSteer.finish(nil)
				pendingSteer = nil
				return false, WireMessage{}, nil
			}
			return false, WireMessage{}, nil
		}
		if respID == activeID {
			if msg.Error != nil {
				return true, msg, msg.Error
			}
			return true, msg, nil
		}
		return false, WireMessage{}, nil
	}

	for {
		// Prioritize cancellation, incoming RPC messages, and transport errors
		// before accepting another steer so a queued permission prompt or final
		// response is never raced by a new steer.
		select {
		case <-ctx.Done():
			pendingSteer.finish(ctx.Err())
			pendingSteer = nil
			if onCancel != nil {
				onCancel()
			}
			return WireMessage{}, ctx.Err()
		case msg, ok := <-c.messages:
			if !ok {
				err := c.getReadErr()
				pendingSteer.finish(err)
				pendingSteer = nil
				return WireMessage{}, err
			}
			if done, resp, err := processMsg(msg); done {
				return resp, err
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
			pendingSteer = nil
			if onCancel != nil {
				onCancel()
			}
			return WireMessage{}, ctx.Err()
		case msg, ok := <-c.messages:
			if !ok {
				err := c.getReadErr()
				pendingSteer.finish(err)
				pendingSteer = nil
				return WireMessage{}, err
			}
			if done, resp, err := processMsg(msg); done {
				return resp, err
			}
		case req, ok := <-activeSteerCh:
			if !ok {
				steerCh = nil
				continue
			}
			steerID := c.nextID.Add(1)
			params := buildSteerParams(req.Instructions)
			if err := c.send(map[string]any{"jsonrpc": "2.0", "id": steerID, "method": "session/prompt", "params": params}); err != nil {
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
	activeID := c.nextID.Add(1)
	if err := c.send(map[string]any{"jsonrpc": "2.0", "id": activeID, "method": "session/prompt", "params": initialParams}); err != nil {
		return WireMessage{}, err
	}

	var pendingSteer *pendingSteerState

	processMsg := func(msg WireMessage) (bool, WireMessage, error) {
		if msg.Method != "" {
			if handle != nil {
				if err := handle(msg); err != nil {
					if pendingSteer != nil {
						if NeedsInput(err) {
							pendingSteer.finish(harness.ErrSteerWaitingForInput)
						} else {
							pendingSteer.finish(err)
						}
						pendingSteer = nil
					}
					if ctx.Err() != nil && onCancel != nil {
						onCancel()
					}
					return true, WireMessage{}, err
				}
			}
			return false, WireMessage{}, nil
		}
		respID, ok := parseUintID(msg.ID)
		if !ok {
			return false, WireMessage{}, nil
		}
		if pendingSteer != nil && respID == pendingSteer.id {
			if msg.Error != nil {
				if isSteerWaitingRPCError(msg.Error) {
					pendingSteer.finish(harness.ErrSteerWaitingForInput)
				} else {
					pendingSteer.finish(msg.Error)
				}
				pendingSteer = nil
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
						return true, WireMessage{}, err
					}
				}
				pendingSteer.finish(nil)
				pendingSteer = nil
				return false, WireMessage{}, nil
			case "promptRequired":
				pendingSteer.finish(fmt.Errorf("session is not running a steerable turn (%s)", FirstNonEmpty(res.Reason, "promptRequired")))
				pendingSteer = nil
				return false, WireMessage{}, nil
			default:
				pendingSteer.finish(fmt.Errorf("steer rejected with outcome %q", res.Outcome))
				pendingSteer = nil
				return false, WireMessage{}, nil
			}
		}
		if respID == activeID {
			if pendingSteer != nil {
				if msg.Error != nil {
					pendingSteer.finish(msg.Error)
				} else {
					pendingSteer.finish(errors.New("turn finished before steer was accepted"))
				}
				pendingSteer = nil
			}
			if msg.Error != nil {
				return true, msg, msg.Error
			}
			return true, msg, nil
		}
		return false, WireMessage{}, nil
	}

	for {
		select {
		case <-ctx.Done():
			pendingSteer.finish(ctx.Err())
			pendingSteer = nil
			if onCancel != nil {
				onCancel()
			}
			return WireMessage{}, ctx.Err()
		case msg, ok := <-c.messages:
			if !ok {
				err := c.getReadErr()
				pendingSteer.finish(err)
				pendingSteer = nil
				return WireMessage{}, err
			}
			if done, resp, err := processMsg(msg); done {
				return resp, err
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
			pendingSteer = nil
			if onCancel != nil {
				onCancel()
			}
			return WireMessage{}, ctx.Err()
		case msg, ok := <-c.messages:
			if !ok {
				err := c.getReadErr()
				pendingSteer.finish(err)
				pendingSteer = nil
				return WireMessage{}, err
			}
			if done, resp, err := processMsg(msg); done {
				return resp, err
			}
		case req, ok := <-activeSteerCh:
			if !ok {
				steerCh = nil
				continue
			}
			steerID := c.nextID.Add(1)
			params := buildSteerParams(req.Instructions)
			if err := c.send(map[string]any{"jsonrpc": "2.0", "id": steerID, "method": steerMethod, "params": params}); err != nil {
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
