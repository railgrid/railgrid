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

package antigravity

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
	"unicode/utf8"

	"github.com/railgrid/railgrid/pkg/addons/edges/runner/harness"
)

type wireMessage struct {
	JSONRPC string          `json:"jsonrpc,omitempty"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method,omitempty"`
	Params  json.RawMessage `json:"params,omitempty"`
	Result  json.RawMessage `json:"result,omitempty"`
	Error   *rpcError       `json:"error,omitempty"`
}

type rpcError struct {
	Code    int             `json:"code"`
	Message string          `json:"message"`
	Data    json.RawMessage `json:"data,omitempty"`
}

func (e *rpcError) Error() string {
	if e == nil {
		return ""
	}
	return fmt.Sprintf("antigravity ACP error %d: %s", e.Code, e.Message)
}

type rpcConn struct {
	stdin     io.Writer
	closer    io.Closer
	writeMu   sync.Mutex
	nextID    uint64
	messages  chan wireMessage
	errors    chan error
	stopCh    chan struct{}
	drainOnce sync.Once
	closeOnce sync.Once
}

func newRPCConn(stdin io.Writer, stdout io.Reader) *rpcConn {
	c := &rpcConn{
		stdin:    stdin,
		messages: make(chan wireMessage, 64),
		errors:   make(chan error, 1),
		stopCh:   make(chan struct{}),
	}
	if closer, ok := stdout.(io.Closer); ok {
		c.closer = closer
	}
	go c.read(stdout)
	return c
}

// drain stops delivering messages to callers while keeping stdout open so a
// terminating child can finish writing without hitting SIGPIPE or blocking on
// a full pipe buffer.
func (c *rpcConn) drain() {
	c.drainOnce.Do(func() {
		close(c.stopCh)
	})
}

func (c *rpcConn) close() {
	c.drain()
	c.closeOnce.Do(func() {
		if c.closer != nil {
			_ = c.closer.Close()
		}
	})
}

func (c *rpcConn) read(stdout io.Reader) {
	scanner := bufio.NewScanner(stdout)
	scanner.Buffer(make([]byte, 4096), maxWireLine)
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
		var msg wireMessage
		if err := json.Unmarshal(line, &msg); err != nil {
			select {
			case c.errors <- fmt.Errorf("decoding antigravity ACP message: %w", err):
			case <-c.stopCh:
				_, _ = io.Copy(io.Discard, stdout)
			}
			return
		}
		select {
		case c.messages <- msg:
		case <-c.stopCh:
			_, _ = io.Copy(io.Discard, stdout)
			return
		}
	}
	if err := scanner.Err(); err != nil {
		select {
		case c.errors <- err:
		case <-c.stopCh:
		}
		return
	}
	select {
	case c.errors <- io.EOF:
	case <-c.stopCh:
	}
}

func (c *rpcConn) notify(method string, params any) error {
	return c.send(map[string]any{"jsonrpc": "2.0", "method": method, "params": params})
}

func (c *rpcConn) respond(id json.RawMessage, result any) error {
	if !hasID(id) {
		return errors.New("antigravity ACP request has no JSON-RPC id")
	}
	return c.send(map[string]any{"jsonrpc": "2.0", "id": id, "result": result})
}

func (c *rpcConn) respondError(id json.RawMessage, code int, message string) error {
	if !hasID(id) {
		return errors.New("antigravity ACP request has no JSON-RPC id")
	}
	return c.send(map[string]any{"jsonrpc": "2.0", "id": id, "error": map[string]any{"code": code, "message": message}})
}

func (c *rpcConn) call(ctx context.Context, method string, params any, handle func(wireMessage) error) (wireMessage, error) {
	return c.callWithCancel(ctx, method, params, handle, nil)
}

func (c *rpcConn) callWithCancel(ctx context.Context, method string, params any, handle func(wireMessage) error, onCancel func()) (wireMessage, error) {
	c.nextID++
	id := c.nextID
	if err := c.send(map[string]any{"jsonrpc": "2.0", "id": id, "method": method, "params": params}); err != nil {
		return wireMessage{}, err
	}
	for {
		select {
		case <-ctx.Done():
			if onCancel != nil {
				onCancel()
			}
			return wireMessage{}, ctx.Err()
		case msg := <-c.messages:
			if msg.Method != "" {
				if handle != nil {
					if err := handle(msg); err != nil {
						return wireMessage{}, err
					}
				}
				continue
			}
			if hasID(msg.ID) && string(bytes.TrimSpace(msg.ID)) == strconv.FormatUint(id, 10) {
				if msg.Error != nil {
					return msg, msg.Error
				}
				return msg, nil
			}
		case err := <-c.errors:
			if err == nil {
				err = io.EOF
			}
			return wireMessage{}, err
		}
	}
}

func (c *rpcConn) send(value any) error {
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

func hasID(id json.RawMessage) bool {
	id = bytes.TrimSpace(id)
	return len(id) > 0 && !bytes.Equal(id, []byte("null"))
}

type needsInputError struct {
	method        string
	message       string
	clarification *harness.Clarification
}

func (e *needsInputError) Error() string {
	if e.message != "" {
		return e.message
	}
	return "antigravity requires user input"
}

func needsInput(err error) bool {
	var target *needsInputError
	return errors.As(err, &target)
}

type runState struct {
	emit        harness.Emit
	sessionID   string
	attemptID   string
	permissions harness.PermissionAsker
	ctx         context.Context
	conn        *rpcConn
	hostAuth    bool

	text      strings.Builder
	usage     usageCounts
	toolNames map[string]string
}

type usageCounts struct {
	InputTokens  int64 `json:"input_tokens,omitempty"`
	OutputTokens int64 `json:"output_tokens,omitempty"`
}

func (s *runState) handle(msg wireMessage) error {
	if msg.Method == "" {
		return nil
	}
	switch msg.Method {
	case "session/request_permission":
		return s.handlePermissionRequest(msg)
	case "elicitation/create", "session/request_input":
		return s.handleClarificationRequest(msg)
	case "session/update":
		return s.handleSessionUpdate(msg.Params)
	default:
		if hasID(msg.ID) && s.conn != nil {
			_ = s.conn.respondError(msg.ID, -32601, fmt.Sprintf("method %q is not supported by this ACP client", msg.Method))
		}
		return nil
	}
}

func (s *runState) handleSessionUpdate(raw json.RawMessage) error {
	var params struct {
		SessionID string          `json:"sessionId"`
		Update    json.RawMessage `json:"update"`
	}
	if err := json.Unmarshal(raw, &params); err != nil {
		return nil
	}
	if params.SessionID != "" && s.sessionID != "" && params.SessionID != s.sessionID {
		return fmt.Errorf("antigravity ACP update referenced foreign session %q", params.SessionID)
	}
	if len(params.Update) == 0 {
		return nil
	}
	var base struct {
		SessionUpdate string `json:"sessionUpdate"`
		Type          string `json:"type"`
	}
	if err := json.Unmarshal(params.Update, &base); err != nil {
		return nil
	}
	kind := firstNonEmpty(base.SessionUpdate, base.Type)
	switch kind {
	case "agent_message_chunk":
		text := extractUpdateText(params.Update)
		if text == "" {
			return nil
		}
		s.text.WriteString(text)
		data, err := json.Marshal(map[string]any{"delta": text, "threadId": s.sessionID, "turnId": s.attemptID})
		if err != nil {
			return err
		}
		return s.emitEvent(harness.Event{
			Type:      "message",
			SessionID: s.sessionID,
			TurnID:    s.attemptID,
			Message:   text,
			Data:      data,
		})
	case "tool_call", "tool_call_update":
		return s.handleToolCallUpdate(kind, params.Update)
	case "usage_update", "token_usage":
		var u struct {
			InputTokens  int64 `json:"inputTokens"`
			OutputTokens int64 `json:"outputTokens"`
			Usage        *struct {
				InputTokens  int64 `json:"input_tokens"`
				OutputTokens int64 `json:"output_tokens"`
			} `json:"usage"`
		}
		if json.Unmarshal(params.Update, &u) == nil {
			if u.InputTokens > 0 || u.OutputTokens > 0 {
				s.usage.InputTokens = max(s.usage.InputTokens, u.InputTokens)
				s.usage.OutputTokens = max(s.usage.OutputTokens, u.OutputTokens)
			} else if u.Usage != nil {
				s.usage.InputTokens = max(s.usage.InputTokens, u.Usage.InputTokens)
				s.usage.OutputTokens = max(s.usage.OutputTokens, u.Usage.OutputTokens)
			}
		}
		return nil
	default:
		return nil
	}
}

func (s *runState) handleToolCallUpdate(kind string, raw json.RawMessage) error {
	var tc struct {
		ToolCallID string          `json:"toolCallId"`
		Title      string          `json:"title"`
		Kind       string          `json:"kind"`
		Status     string          `json:"status"`
		RawInput   json.RawMessage `json:"rawInput"`
		RawOutput  json.RawMessage `json:"rawOutput"`
	}
	if err := json.Unmarshal(raw, &tc); err != nil {
		return nil
	}
	id := strings.TrimSpace(tc.ToolCallID)
	if id == "" {
		return nil
	}
	if s.toolNames == nil {
		s.toolNames = map[string]string{}
	}
	name := firstNonEmpty(tc.Title, tc.Kind, s.toolNames[id], "tool")
	if kind == "tool_call" && tc.Title != "" {
		s.toolNames[id] = name
	}
	status := strings.ToLower(strings.TrimSpace(tc.Status))
	if status == "" {
		status = "in_progress"
	}
	var output string
	if len(tc.RawOutput) > 0 && string(tc.RawOutput) != "null" {
		output = boundedText(strings.TrimSpace(string(tc.RawOutput)))
	}
	item := map[string]any{
		"id":     id,
		"type":   "tool_call",
		"name":   name,
		"status": status,
	}
	if len(tc.RawInput) > 0 && string(tc.RawInput) != "null" {
		item["command"] = boundedText(strings.TrimSpace(string(tc.RawInput)))
	}
	if output != "" {
		item["output"] = output
	}
	data, err := json.Marshal(map[string]any{"item": item})
	if err != nil {
		return err
	}
	return s.emitEvent(harness.Event{
		Type:      "tool_use",
		SessionID: s.sessionID,
		TurnID:    s.attemptID,
		Message:   name,
		Data:      boundedData(data),
	})
}

func (s *runState) completePrompt(raw json.RawMessage) (harness.Result, error) {
	var resp struct {
		StopReason string `json:"stopReason"`
		Usage      *struct {
			InputTokens  int64 `json:"inputTokens"`
			OutputTokens int64 `json:"outputTokens"`
			InputSnake   int64 `json:"input_tokens"`
			OutputSnake  int64 `json:"output_tokens"`
		} `json:"usage"`
	}
	if len(raw) > 0 {
		_ = json.Unmarshal(raw, &resp)
	}
	if resp.Usage != nil {
		if resp.Usage.InputTokens > 0 || resp.Usage.OutputTokens > 0 {
			s.usage.InputTokens = max(s.usage.InputTokens, resp.Usage.InputTokens)
			s.usage.OutputTokens = max(s.usage.OutputTokens, resp.Usage.OutputTokens)
		}
		if resp.Usage.InputSnake > 0 || resp.Usage.OutputSnake > 0 {
			s.usage.InputTokens = max(s.usage.InputTokens, resp.Usage.InputSnake)
			s.usage.OutputTokens = max(s.usage.OutputTokens, resp.Usage.OutputSnake)
		}
	}

	final := strings.TrimSpace(s.text.String())
	clarification := parseClarificationMarker(s.sessionID, final)

	phase := "completed"
	var blocker string
	if clarification != nil {
		phase = "needs_input"
		blocker = "Antigravity asked a product question"
		if err := s.emitEvent(harness.Event{
			Type:          "needs_input",
			SessionID:     s.sessionID,
			TurnID:        s.attemptID,
			Message:       blocker,
			Clarification: clarification,
		}); err != nil {
			return s.errorResult(err), err
		}
	} else {
		switch strings.ToLower(strings.TrimSpace(resp.StopReason)) {
		case "cancelled":
			phase = "cancelled"
		case "refusal", "error":
			phase = "failed"
			blocker = firstNonEmpty(final, "Antigravity refused or failed the turn")
		}
	}

	resultPayload := map[string]any{
		"type":   "result",
		"result": boundedText(final),
	}
	if s.usage.InputTokens > 0 || s.usage.OutputTokens > 0 {
		resultPayload["usage"] = s.usage
	}
	data, err := json.Marshal(resultPayload)
	if err != nil {
		return s.errorResult(err), err
	}
	if err := s.emitEvent(harness.Event{
		Type:      "result",
		SessionID: s.sessionID,
		TurnID:    s.attemptID,
		Message:   boundedText(final),
		Data:      boundedData(data),
	}); err != nil {
		return s.errorResult(err), err
	}
	return harness.Result{
		Phase:         phase,
		SessionID:     s.sessionID,
		Blocker:       blocker,
		Clarification: clarification,
	}, nil
}

func (s *runState) emitEvent(event harness.Event) error {
	if s.emit == nil {
		return nil
	}
	return s.emit(event)
}

func (s *runState) errorResult(err error) harness.Result {
	return harness.Result{Phase: "failed", SessionID: s.sessionID, Blocker: err.Error()}
}

func (s *runState) authResult(err error) harness.Result {
	blocker := "Antigravity authentication is required or invalid"
	if s.hostAuth {
		blocker = "Antigravity host login expired or missing; run `railgrid-agent harness login antigravity` on this edge"
	}
	if err != nil {
		blocker = blocker + ": " + err.Error()
	}
	_ = s.emitEvent(harness.Event{
		Type:      "auth_failure",
		SessionID: s.sessionID,
		TurnID:    s.attemptID,
		Message:   blocker,
	})
	return harness.Result{Phase: "needs_input", SessionID: s.sessionID, Blocker: blocker}
}

func (s *runState) missingSessionResult(err error) harness.Result {
	msg := fmt.Sprintf("Antigravity session %q could not be resumed: %v", s.sessionID, err)
	return harness.Result{Phase: "failed", SessionID: s.sessionID, Blocker: msg}
}

func needsInputResult(state *runState, err error) harness.Result {
	res := harness.Result{Phase: "needs_input", SessionID: state.sessionID}
	var target *needsInputError
	if errors.As(err, &target) {
		res.Blocker = target.message
		if target.clarification != nil {
			c := *target.clarification
			res.Clarification = &c
		}
	}
	if res.Blocker == "" {
		res.Blocker = "Antigravity requires user input"
	}
	return res
}

func extractSessionID(raw json.RawMessage) string {
	var resp struct {
		SessionID string `json:"sessionId"`
	}
	if json.Unmarshal(raw, &resp) != nil {
		return ""
	}
	return strings.TrimSpace(resp.SessionID)
}

func extractUpdateText(raw json.RawMessage) string {
	var u struct {
		Text    string `json:"text"`
		Content *struct {
			Type string `json:"type"`
			Text string `json:"text"`
		} `json:"content"`
	}
	if json.Unmarshal(raw, &u) != nil {
		return ""
	}
	if u.Content != nil && u.Content.Text != "" {
		return u.Content.Text
	}
	return u.Text
}

func jsonSystemInitPayload() json.RawMessage {
	return json.RawMessage(`{"type":"system","subtype":"init"}`)
}

func isAuthRPCError(err error) bool {
	var target *rpcError
	if !errors.As(err, &target) {
		return false
	}
	if target.Code == -32000 || target.Code == 401 || target.Code == 403 {
		return true
	}
	msg := strings.ToLower(target.Message)
	return strings.Contains(msg, "auth") || strings.Contains(msg, "login") || strings.Contains(msg, "unauthorized")
}

func isMissingSessionError(err error) bool {
	var target *rpcError
	if !errors.As(err, &target) {
		return false
	}
	if target.Code == -32002 {
		return true
	}
	msg := strings.ToLower(target.Message)
	return strings.Contains(msg, "session") && (strings.Contains(msg, "not found") || strings.Contains(msg, "unknown") || strings.Contains(msg, "missing"))
}

func isAuthOutput(out []byte) bool {
	msg := strings.ToLower(string(out))
	return strings.Contains(msg, "auth") || strings.Contains(msg, "sign in") || strings.Contains(msg, "login")
}

func boundedData(data json.RawMessage) json.RawMessage {
	if len(bytes.TrimSpace(data)) == 0 {
		return nil
	}
	if len(data) <= maxEventData {
		return append(json.RawMessage(nil), data...)
	}
	return json.RawMessage(fmt.Sprintf(`{"truncated":true,"bytes":%d}`, len(data)))
}

func boundedText(text string) string {
	if len(text) <= maxMessageText {
		return text
	}
	cut := maxMessageText
	for cut > 0 && !utf8.RuneStart(text[cut]) {
		cut--
	}
	return text[:cut] + "…[truncated]"
}
