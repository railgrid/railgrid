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
	"time"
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
	if !hasID(raw) {
		return 0, false
	}
	id, err := strconv.ParseUint(strings.TrimSpace(string(raw)), 10, 64)
	if err != nil {
		return 0, false
	}
	return id, true
}

func isSteerWaitingRPCError(err *rpcError) bool {
	if err == nil || err.Code != -32603 {
		return false
	}
	msg := strings.ToLower(err.Message)
	return strings.Contains(msg, "permission") || strings.Contains(msg, "question")
}

// promptWithSteer sends the initial session/prompt request and accepts
// concurrent steering prompts from steerCh. When Antigravity accepts a steer,
// it yields the earlier prompt with end_turn (without usage) and continues on
// the new prompt; if the active prompt is waiting for permission or input,
// Antigravity rejects the steer with -32603 and the earlier prompt stays alive.
func (c *rpcConn) promptWithSteer(
	ctx context.Context,
	initialParams any,
	steerCh <-chan harness.SteerRequest,
	buildSteerParams func(string) map[string]any,
	onSteerAccepted func(json.RawMessage) error,
	handle func(wireMessage) error,
	onCancel func(),
) (wireMessage, error) {
	c.nextID++
	activeID := c.nextID
	if err := c.send(map[string]any{"jsonrpc": "2.0", "id": activeID, "method": "session/prompt", "params": initialParams}); err != nil {
		return wireMessage{}, err
	}

	var pendingSteer *pendingSteerState
	rejectedIDs := map[uint64]struct{}{}

	processMsg := func(msg wireMessage) (bool, wireMessage, error) {
		if msg.Method != "" {
			if pendingSteer != nil && !pendingSteer.replied && msg.Method == "session/request_permission" {
				pendingSteer.finish(harness.ErrSteerWaitingForInput)
				rejectedIDs[pendingSteer.id] = struct{}{}
				pendingSteer = nil
			}
			if handle != nil {
				if err := handle(msg); err != nil {
					if pendingSteer != nil {
						if needsInput(err) {
							pendingSteer.finish(harness.ErrSteerWaitingForInput)
						} else {
							pendingSteer.finish(err)
						}
						pendingSteer = nil
					}
					return true, wireMessage{}, err
				}
			}
			return false, wireMessage{}, nil
		}
		respID, ok := parseUintID(msg.ID)
		if !ok {
			return false, wireMessage{}, nil
		}
		if _, rejected := rejectedIDs[respID]; rejected {
			delete(rejectedIDs, respID)
			return false, wireMessage{}, nil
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
					return false, wireMessage{}, nil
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
						return true, wireMessage{}, err
					}
				}
				activeID = pendingSteer.id
				pendingSteer.finish(nil)
				pendingSteer = nil
				return false, wireMessage{}, nil
			}
			return false, wireMessage{}, nil
		}
		if respID == activeID {
			if msg.Error != nil {
				return true, msg, msg.Error
			}
			return true, msg, nil
		}
		return false, wireMessage{}, nil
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
			return wireMessage{}, ctx.Err()
		case msg := <-c.messages:
			if done, resp, err := processMsg(msg); done {
				return resp, err
			}
			continue
		case err := <-c.errors:
			if err == nil {
				err = io.EOF
			}
			pendingSteer.finish(err)
			pendingSteer = nil
			return wireMessage{}, err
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
			return wireMessage{}, ctx.Err()
		case msg := <-c.messages:
			if done, resp, err := processMsg(msg); done {
				return resp, err
			}
		case req := <-activeSteerCh:
			c.nextID++
			steerID := c.nextID
			params := buildSteerParams(req.Instructions)
			if err := c.send(map[string]any{"jsonrpc": "2.0", "id": steerID, "method": "session/prompt", "params": params}); err != nil {
				if req.Reply != nil {
					req.Reply <- err
				}
				return wireMessage{}, err
			}
			pendingSteer = &pendingSteerState{
				id:     steerID,
				prevID: activeID,
				reply:  req.Reply,
			}
		case err := <-c.errors:
			if err == nil {
				err = io.EOF
			}
			pendingSteer.finish(err)
			pendingSteer = nil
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

type antigravitySubagent struct {
	id               string
	parentSubagentID string
	callID           string
	conversationID   string
	aliasID          string
	role             string
	agentType        string
	model            string
	prompt           string
	startedAt        time.Time
	closed           bool
	closedAction     string
	closedText       string
	toolNames        map[string]string
	pendingText      strings.Builder
	lastMessageText  string
	pendingDirty     bool
	lastDeltaEmit    time.Time
	activeMsgID      string
	msgSeq           int
	pendingThought   strings.Builder
	thoughtDirty     bool
	lastThoughtEmit  time.Time
	activeThoughtID  string
	thoughtSeq       int
}

type runState struct {
	emit        harness.Emit
	sessionID   string
	attemptID   string
	permissions harness.PermissionAsker
	ctx         context.Context
	conn        *rpcConn
	hostAuth    bool

	text                 strings.Builder
	pendingText          strings.Builder
	lastMessageText      string
	msgSeq               int
	activeMsgID          string
	thoughtSeq           int
	activeThoughtID      string
	usage                usageCounts
	toolNames            map[string]string
	toolKinds            map[string]string
	toolLocations        map[string][]acpToolLocation
	toolInputs           map[string]string
	seenTools            map[string]struct{}
	manageSubagentInputs map[string]json.RawMessage
	subagents            map[string]*antigravitySubagent
	subagentOrder        []string
	subagentByConv       map[string]string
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
		sub, knownChild, err := s.resolveChildSession(params.SessionID, params.Update)
		if err != nil {
			return err
		}
		if !knownChild {
			return fmt.Errorf("antigravity ACP update referenced foreign session %q", params.SessionID)
		}
		if sub == nil {
			return nil
		}
		return s.handleChildSessionUpdate(sub, params.Update)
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
		s.activeThoughtID = ""
		if s.activeMsgID == "" {
			s.msgSeq++
			s.activeMsgID = fmt.Sprintf("agy-msg-%d", s.msgSeq)
		}
		s.text.WriteString(text)
		s.pendingText.WriteString(text)
		data, err := json.Marshal(map[string]any{
			"delta":    text,
			"itemId":   s.activeMsgID,
			"threadId": s.sessionID,
			"turnId":   s.attemptID,
		})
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
	case "agent_thought_chunk":
		text := extractUpdateText(params.Update)
		if text == "" {
			return nil
		}
		if s.activeMsgID != "" || s.pendingText.Len() > 0 {
			if t := strings.TrimSpace(s.pendingText.String()); t != "" {
				s.lastMessageText = t
			}
			if err := s.flushCommentary(); err != nil {
				return err
			}
		}
		if s.activeThoughtID == "" {
			s.thoughtSeq++
			s.activeThoughtID = fmt.Sprintf("agy-thought-%d", s.thoughtSeq)
		}
		data, err := json.Marshal(map[string]any{
			"type":     "railgrid.reasoning",
			"delta":    boundedText(text),
			"itemId":   s.activeThoughtID,
			"threadId": s.sessionID,
			"turnId":   s.attemptID,
		})
		if err != nil {
			return err
		}
		return s.emitEvent(harness.Event{
			Type:      "reasoning",
			SessionID: s.sessionID,
			TurnID:    s.attemptID,
			// Leave Message empty so older dispatchers that fall back to
			// event.Message never mistake reasoning for assistant prose.
			Data: boundedData(data),
		})
	case "tool_call", "tool_call_update":
		return s.handleToolCallUpdate(kind, params.Update)
	case "plan":
		return s.handlePlanUpdate(params.Update)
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

func (s *runState) flushCommentary() error {
	text := strings.TrimSpace(s.pendingText.String())
	if text == "" {
		s.pendingText.Reset()
		s.activeMsgID = ""
		return nil
	}
	id := s.activeMsgID
	if id == "" {
		s.msgSeq++
		id = fmt.Sprintf("agy-msg-%d", s.msgSeq)
	}
	s.pendingText.Reset()
	s.activeMsgID = ""
	payload, err := json.Marshal(map[string]any{
		"_railgridEvent": "item/completed",
		"item": map[string]any{
			"id":     id,
			"type":   "agentMessage",
			"phase":  "commentary",
			"status": "completed",
			"text":   boundedText(text),
		},
	})
	if err != nil {
		return err
	}
	return s.emitEvent(harness.Event{
		Type:      "message",
		SessionID: s.sessionID,
		TurnID:    s.attemptID,
		Data:      boundedData(payload),
	})
}

func (s *runState) handlePlanUpdate(raw json.RawMessage) error {
	steps := parseACPPlan(raw)
	if len(steps) == 0 {
		return nil
	}
	data, err := json.Marshal(map[string]any{
		"type":  "railgrid.plan",
		"steps": steps,
	})
	if err != nil {
		return err
	}
	return s.emitEvent(harness.Event{
		Type:      "plan",
		SessionID: s.sessionID,
		TurnID:    s.attemptID,
		Data:      boundedData(data),
	})
}

const (
	maxPlanSteps     = 32
	maxPlanStepRunes = 200
)

type acpPlanStep struct {
	Content    string `json:"content"`
	ActiveForm string `json:"activeForm,omitempty"`
	Status     string `json:"status"`
}

func parseACPPlan(raw json.RawMessage) []acpPlanStep {
	var payload struct {
		Entries []struct {
			Content    string `json:"content"`
			Title      string `json:"title"`
			ActiveForm string `json:"activeForm"`
			Priority   string `json:"priority"`
			Status     string `json:"status"`
		} `json:"entries"`
		Steps []struct {
			Content    string `json:"content"`
			Title      string `json:"title"`
			ActiveForm string `json:"activeForm"`
			Status     string `json:"status"`
		} `json:"steps"`
	}
	if json.Unmarshal(raw, &payload) != nil {
		return nil
	}
	out := make([]acpPlanStep, 0, min(maxPlanSteps, len(payload.Entries)+len(payload.Steps)))
	add := func(content, title, activeForm, status string) {
		if len(out) >= maxPlanSteps {
			return
		}
		text := planLabel(firstNonEmpty(content, title))
		if text == "" {
			return
		}
		out = append(out, acpPlanStep{
			Content:    text,
			ActiveForm: planLabel(activeForm),
			Status:     normalizePlanStatus(status),
		})
	}
	if len(payload.Entries) > 0 {
		for _, entry := range payload.Entries {
			add(entry.Content, entry.Title, entry.ActiveForm, entry.Status)
		}
		return out
	}
	for _, step := range payload.Steps {
		add(step.Content, step.Title, step.ActiveForm, step.Status)
	}
	return out
}

func normalizePlanStatus(status string) string {
	switch strings.ToLower(strings.TrimSpace(status)) {
	case "completed", "done":
		return "completed"
	case "in_progress", "inprogress":
		return "in_progress"
	default:
		return "pending"
	}
}

func planLabel(s string) string {
	s = strings.Join(strings.Fields(s), " ")
	if utf8.RuneCountInString(s) <= maxPlanStepRunes {
		return s
	}
	return string([]rune(s)[:maxPlanStepRunes-1]) + "…"
}

type acpToolLocation struct {
	Path string `json:"path"`
	Line *int   `json:"line,omitempty"`
}

const (
	maxToolLocations    = 16
	maxToolLocationPath = 1024
)

func boundedLocationPath(path string) string {
	p := strings.TrimSpace(path)
	if len(p) <= maxToolLocationPath {
		return p
	}
	cut := maxToolLocationPath
	for cut > 0 && !utf8.RuneStart(p[cut]) {
		cut--
	}
	return p[:cut]
}

func parseRawToolLocations(raw json.RawMessage) []acpToolLocation {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return nil
	}
	var entries []json.RawMessage
	if json.Unmarshal(trimmed, &entries) != nil || len(entries) == 0 {
		return nil
	}
	out := make([]acpToolLocation, 0, min(len(entries), maxToolLocations))
	for _, entry := range entries {
		if len(out) >= maxToolLocations {
			break
		}
		var loc struct {
			Path string          `json:"path"`
			Line json.RawMessage `json:"line"`
		}
		if json.Unmarshal(entry, &loc) != nil {
			continue
		}
		p := boundedLocationPath(loc.Path)
		if p == "" {
			continue
		}
		item := acpToolLocation{Path: p}
		if lineRaw := bytes.TrimSpace(loc.Line); len(lineRaw) > 0 && !bytes.Equal(lineRaw, []byte("null")) {
			var lineInt int
			if json.Unmarshal(lineRaw, &lineInt) == nil && lineInt > 0 {
				v := lineInt
				item.Line = &v
			}
		}
		out = append(out, item)
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func isMeaningfulRawInput(raw json.RawMessage) (string, bool) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) || bytes.Equal(trimmed, []byte("{}")) {
		return "", false
	}
	return boundedText(string(trimmed)), true
}

func isTerminalToolStatus(status string) bool {
	switch status {
	case "completed", "success", "succeeded", "done", "failed", "error", "aborted", "cancelled", "canceled":
		return true
	default:
		return false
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
		Content    json.RawMessage `json:"content"`
		Locations  json.RawMessage `json:"locations"`
		Meta       map[string]any  `json:"_meta"`
	}
	if err := json.Unmarshal(raw, &tc); err != nil {
		return nil
	}
	id := strings.TrimSpace(tc.ToolCallID)
	if id == "" {
		return nil
	}
	if s.seenTools == nil {
		s.seenTools = map[string]struct{}{}
	}
	_, alreadySeen := s.seenTools[id]
	if kind == "tool_call" || !alreadySeen {
		s.activeThoughtID = ""
		s.lastMessageText = ""
		if err := s.flushCommentary(); err != nil {
			return err
		}
	}
	s.seenTools[id] = struct{}{}
	if s.toolNames == nil {
		s.toolNames = map[string]string{}
	}
	name := firstNonEmpty(tc.Title, s.toolNames[id], tc.Kind, "tool")
	if tc.Title != "" || (kind == "tool_call" && tc.Kind != "" && s.toolNames[id] == "") {
		s.toolNames[id] = name
	}
	toolKind := strings.ToLower(strings.TrimSpace(tc.Kind))
	if toolKind != "" {
		if s.toolKinds == nil {
			s.toolKinds = map[string]string{}
		}
		s.toolKinds[id] = toolKind
	} else if s.toolKinds != nil {
		toolKind = s.toolKinds[id]
	}
	locs := parseRawToolLocations(tc.Locations)
	if len(locs) > 0 {
		if s.toolLocations == nil {
			s.toolLocations = map[string][]acpToolLocation{}
		}
		s.toolLocations[id] = locs
	} else if s.toolLocations != nil {
		locs = s.toolLocations[id]
	}
	status := strings.ToLower(strings.TrimSpace(tc.Status))
	if status == "" {
		status = "in_progress"
	}
	output := extractToolOutput(tc.RawOutput, tc.Content)
	if isInvokeSubagentTool(name) || isInvokeSubagentTool(tc.Kind) || (s.subagents != nil && s.subagents[id] != nil) {
		return s.handleInvokeSubagent(id, status, tc.RawInput, tc.RawOutput, tc.Content, output, tc.Meta)
	}
	if isManageSubagentsTool(name) || isManageSubagentsTool(tc.Kind) || (s.manageSubagentInputs != nil && s.manageSubagentInputs[id] != nil) {
		if err := s.handleManageSubagents(id, status, tc.RawInput); err != nil {
			return err
		}
	}
	item := map[string]any{
		"id":     id,
		"type":   "tool_call",
		"name":   name,
		"status": status,
	}
	if toolKind != "" {
		item["kind"] = toolKind
	}
	if len(locs) > 0 {
		item["locations"] = locs
	}
	var command string
	if val, ok := isMeaningfulRawInput(tc.RawInput); ok {
		command = val
		if s.toolInputs == nil {
			s.toolInputs = map[string]string{}
		}
		s.toolInputs[id] = command
	} else if s.toolInputs != nil {
		command = s.toolInputs[id]
	}
	if command != "" {
		item["command"] = command
	}
	if output != "" {
		item["output"] = output
	}
	if isTerminalToolStatus(status) {
		delete(s.toolNames, id)
		delete(s.toolKinds, id)
		delete(s.toolLocations, id)
		delete(s.toolInputs, id)
	}
	data, err := marshalBoundedToolItem(item)
	if err != nil {
		return err
	}
	return s.emitEvent(harness.Event{
		Type:      "tool_use",
		SessionID: s.sessionID,
		TurnID:    s.attemptID,
		Message:   name,
		Data:      data,
	})
}

func marshalBoundedToolItem(item map[string]any) (json.RawMessage, error) {
	data, err := json.Marshal(map[string]any{"item": item})
	if err != nil || len(data) <= maxEventData {
		return data, err
	}
	for _, key := range []string{"output", "command"} {
		if _, ok := item[key]; ok {
			delete(item, key)
			data, err = json.Marshal(map[string]any{"item": item})
			if err != nil || len(data) <= maxEventData {
				return data, err
			}
		}
	}
	if _, ok := item["locations"]; ok {
		delete(item, "locations")
		data, err = json.Marshal(map[string]any{"item": item})
		if err != nil || len(data) <= maxEventData {
			return data, err
		}
	}
	return boundedData(data), nil
}

const maxTrackedSubagents = 256

var antigravitySubagentDeltaInterval = 250 * time.Millisecond

func (s *runState) ensureSubagent(id string) *antigravitySubagent {
	if s.subagents == nil {
		s.subagents = map[string]*antigravitySubagent{}
	}
	if sub := s.subagents[id]; sub != nil {
		return sub
	}
	if len(s.subagents) >= maxTrackedSubagents {
		return nil
	}
	sub := &antigravitySubagent{
		id:        id,
		startedAt: time.Now(),
	}
	s.subagents[id] = sub
	s.subagentOrder = append(s.subagentOrder, id)
	return sub
}

func (s *runState) emitSubagentEvent(ev harness.SubagentEvent) error {
	data, err := harness.MarshalSubagentEvent(ev, maxEventData)
	if err != nil {
		return err
	}
	return s.emitEvent(harness.Event{
		Type:      "subagent_progress",
		SessionID: s.sessionID,
		TurnID:    s.attemptID,
		Data:      data,
	})
}

func (s *runState) flushSubagentMessage(sub *antigravitySubagent) error {
	if sub == nil || !sub.pendingDirty || sub.activeMsgID == "" || sub.pendingText.Len() == 0 {
		if sub != nil {
			sub.pendingDirty = false
		}
		return nil
	}
	text := boundedText(sub.pendingText.String())
	sub.pendingDirty = false
	sub.lastDeltaEmit = time.Now()
	return s.emitSubagentEvent(harness.SubagentEvent{
		Action:     harness.SubagentActionMessage,
		SubagentID: sub.id,
		MessageID:  sub.activeMsgID,
		Phase:      "commentary",
		Text:       text,
	})
}

func (s *runState) flushSubagentThought(sub *antigravitySubagent) error {
	if sub == nil || !sub.thoughtDirty || sub.activeThoughtID == "" || sub.pendingThought.Len() == 0 {
		if sub != nil {
			sub.thoughtDirty = false
		}
		return nil
	}
	text := boundedText(sub.pendingThought.String())
	sub.thoughtDirty = false
	sub.lastThoughtEmit = time.Now()
	return s.emitSubagentEvent(harness.SubagentEvent{
		Action:     harness.SubagentActionReasoning,
		SubagentID: sub.id,
		MessageID:  sub.activeThoughtID,
		Text:       text,
	})
}

func (s *runState) resetSubagentThought(sub *antigravitySubagent) error {
	if sub == nil {
		return nil
	}
	if err := s.flushSubagentThought(sub); err != nil {
		return err
	}
	sub.pendingThought.Reset()
	sub.activeThoughtID = ""
	sub.thoughtDirty = false
	sub.lastThoughtEmit = time.Time{}
	return nil
}

func (s *runState) closeSubagentWithLinked(sub *antigravitySubagent, action, text string, inferred bool) error {
	if sub == nil || sub.closed {
		return nil
	}
	if err := s.flushSubagentThought(sub); err != nil {
		return err
	}
	if err := s.flushSubagentMessage(sub); err != nil {
		return err
	}
	sub.thoughtDirty = false
	sub.lastThoughtEmit = time.Time{}
	sub.pendingDirty = false
	sub.lastDeltaEmit = time.Time{}
	sub.closed = true
	sub.closedAction = action
	sub.closedText = text
	dur := max(0, time.Since(sub.startedAt).Milliseconds())
	if err := s.emitSubagentEvent(harness.SubagentEvent{
		Action:         action,
		SubagentID:     sub.id,
		ConversationID: sub.conversationID,
		Text:           boundedText(text),
		Inferred:       inferred,
		DurationMS:     dur,
	}); err != nil {
		return err
	}
	if sub.aliasID != "" && s.subagents != nil {
		if alias := s.subagents[sub.aliasID]; alias != nil && !alias.closed {
			if err := s.flushSubagentThought(alias); err != nil {
				return err
			}
			if err := s.flushSubagentMessage(alias); err != nil {
				return err
			}
			alias.thoughtDirty = false
			alias.lastThoughtEmit = time.Time{}
			alias.pendingDirty = false
			alias.lastDeltaEmit = time.Time{}
			alias.closed = true
			alias.closedAction = action
			alias.closedText = text
			if err := s.emitSubagentEvent(harness.SubagentEvent{
				Action:         action,
				SubagentID:     alias.id,
				ConversationID: sub.conversationID,
				Text:           boundedText(text),
				Inferred:       inferred,
				DurationMS:     dur,
			}); err != nil {
				return err
			}
		}
	}
	return nil
}

type invokeSubagentInput struct {
	TypeName         string `json:"TypeName"`
	TypeNameLower    string `json:"typeName"`
	Role             string `json:"Role"`
	RoleLower        string `json:"role"`
	Prompt           string `json:"Prompt"`
	PromptLower      string `json:"prompt"`
	Model            string `json:"Model"`
	ModelLower       string `json:"model"`
	ParentSubagentID string `json:"parentSubagentID"`
}

func (s *runState) handleInvokeSubagent(id, status string, rawInput, rawOutput, rawContent json.RawMessage, output string, meta map[string]any) error {
	isNew := s.subagents[id] == nil
	sub := s.ensureSubagent(id)
	if sub == nil {
		return nil
	}
	sub.callID = id
	var in invokeSubagentInput
	hasInput := len(bytes.TrimSpace(rawInput)) > 0 && !bytes.Equal(bytes.TrimSpace(rawInput), []byte("null")) && json.Unmarshal(rawInput, &in) == nil
	if isNew {
		sub.agentType = firstNonEmpty(in.TypeName, in.TypeNameLower)
		sub.role = firstNonEmpty(in.Role, in.RoleLower, sub.agentType, "Subagent")
		sub.prompt = boundedText(firstNonEmpty(in.Prompt, in.PromptLower))
		sub.model = firstNonEmpty(in.Model, in.ModelLower)
		sub.parentSubagentID = strings.TrimSpace(in.ParentSubagentID)
		if err := s.emitSubagentEvent(harness.SubagentEvent{
			Action:           harness.SubagentActionStarted,
			SubagentID:       sub.id,
			ParentSubagentID: sub.parentSubagentID,
			CallID:           sub.callID,
			Role:             sub.role,
			AgentType:        sub.agentType,
			Model:            sub.model,
			Prompt:           sub.prompt,
		}); err != nil {
			return err
		}
	} else if hasInput {
		metaChanged := false
		if v := firstNonEmpty(in.TypeName, in.TypeNameLower); v != "" && sub.agentType == "" {
			sub.agentType = v
			metaChanged = true
		}
		if v := firstNonEmpty(in.Role, in.RoleLower, sub.agentType); v != "" && (sub.role == "" || sub.role == "Subagent") {
			sub.role = v
			metaChanged = true
		}
		if v := boundedText(firstNonEmpty(in.Prompt, in.PromptLower)); v != "" && sub.prompt == "" {
			sub.prompt = v
			metaChanged = true
		}
		if v := firstNonEmpty(in.Model, in.ModelLower); v != "" && sub.model == "" {
			sub.model = v
			metaChanged = true
		}
		if v := strings.TrimSpace(in.ParentSubagentID); v != "" && sub.parentSubagentID == "" {
			sub.parentSubagentID = v
			metaChanged = true
		}
		if metaChanged {
			if err := s.emitSubagentEvent(harness.SubagentEvent{
				Action:           harness.SubagentActionUpdated,
				SubagentID:       sub.id,
				ParentSubagentID: sub.parentSubagentID,
				CallID:           sub.callID,
				Role:             sub.role,
				AgentType:        sub.agentType,
				Model:            sub.model,
				Prompt:           sub.prompt,
			}); err != nil {
				return err
			}
		}
	}
	if convID := extractConversationID(output, meta, rawOutput, rawContent); convID != "" && convID != sub.conversationID {
		if s.subagentByConv == nil {
			s.subagentByConv = map[string]string{}
		}
		if existingID := s.subagentByConv[convID]; existingID != "" && existingID != sub.id {
			if existing := s.subagents[existingID]; existing != nil {
				// Child session started before invoke_subagent reported conversationId:
				// keep routing child updates to existing so steps/completion are not split,
				// enrich existing with invoke metadata, and link sub as an alias.
				sub.conversationID = convID
				if sub.role != "" && (existing.role == "" || existing.role == "Subagent") {
					existing.role = sub.role
				}
				if sub.agentType != "" && existing.agentType == "" {
					existing.agentType = sub.agentType
				}
				if sub.model != "" && existing.model == "" {
					existing.model = sub.model
				}
				if sub.prompt != "" && existing.prompt == "" {
					existing.prompt = sub.prompt
				}
				if sub.parentSubagentID != "" && existing.parentSubagentID == "" {
					existing.parentSubagentID = sub.parentSubagentID
				}
				if sub.callID != "" && existing.callID == "" {
					existing.callID = sub.callID
				}
				existing.aliasID = sub.id
				sub.aliasID = existing.id
				if err := s.emitSubagentEvent(harness.SubagentEvent{
					Action:           harness.SubagentActionUpdated,
					SubagentID:       existing.id,
					ParentSubagentID: existing.parentSubagentID,
					CallID:           existing.callID,
					ConversationID:   convID,
					Role:             existing.role,
					AgentType:        existing.agentType,
					Model:            existing.model,
					Prompt:           existing.prompt,
				}); err != nil {
					return err
				}
				if err := s.emitSubagentEvent(harness.SubagentEvent{
					Action:         harness.SubagentActionUpdated,
					SubagentID:     sub.id,
					ConversationID: convID,
				}); err != nil {
					return err
				}
				if existing.closed && !sub.closed {
					action := firstNonEmpty(existing.closedAction, harness.SubagentActionCompleted)
					sub.closed = true
					sub.closedAction = action
					sub.closedText = existing.closedText
					if err := s.emitSubagentEvent(harness.SubagentEvent{
						Action:         action,
						SubagentID:     sub.id,
						ConversationID: convID,
						Text:           boundedText(existing.closedText),
						DurationMS:     max(0, time.Since(existing.startedAt).Milliseconds()),
					}); err != nil {
						return err
					}
				} else if sub.closed && !existing.closed {
					if err := s.flushSubagentThought(existing); err != nil {
						return err
					}
					if err := s.flushSubagentMessage(existing); err != nil {
						return err
					}
					existing.thoughtDirty = false
					existing.lastThoughtEmit = time.Time{}
					existing.pendingDirty = false
					existing.lastDeltaEmit = time.Time{}
					action := firstNonEmpty(sub.closedAction, harness.SubagentActionCompleted)
					existing.closed = true
					existing.closedAction = action
					existing.closedText = sub.closedText
					if err := s.emitSubagentEvent(harness.SubagentEvent{
						Action:         action,
						SubagentID:     existing.id,
						ConversationID: convID,
						Text:           boundedText(sub.closedText),
						DurationMS:     max(0, time.Since(existing.startedAt).Milliseconds()),
					}); err != nil {
						return err
					}
				}
			} else {
				sub.conversationID = convID
				s.subagentByConv[convID] = sub.id
				if err := s.emitSubagentEvent(harness.SubagentEvent{
					Action:         harness.SubagentActionUpdated,
					SubagentID:     sub.id,
					ConversationID: convID,
				}); err != nil {
					return err
				}
			}
		} else {
			sub.conversationID = convID
			s.subagentByConv[convID] = sub.id
			if err := s.emitSubagentEvent(harness.SubagentEvent{
				Action:         harness.SubagentActionUpdated,
				SubagentID:     sub.id,
				ConversationID: convID,
			}); err != nil {
				return err
			}
		}
	}
	if !sub.closed {
		switch status {
		case "failed", "error", "aborted":
			return s.closeSubagentWithLinked(sub, harness.SubagentActionFailed, output, false)
		case "cancelled", "canceled":
			return s.closeSubagentWithLinked(sub, harness.SubagentActionCancelled, output, false)
		}
	}
	return nil
}

func (s *runState) handleManageSubagents(id, status string, rawInput json.RawMessage) error {
	trimmedInput := bytes.TrimSpace(rawInput)
	hasRawInput := len(trimmedInput) > 0 && !bytes.Equal(trimmedInput, []byte("null"))
	if status != "completed" && status != "succeeded" && status != "success" && status != "done" {
		if hasRawInput && id != "" {
			if s.manageSubagentInputs == nil {
				s.manageSubagentInputs = map[string]json.RawMessage{}
			}
			if _, exists := s.manageSubagentInputs[id]; exists || len(s.manageSubagentInputs) < maxTrackedSubagents {
				s.manageSubagentInputs[id] = append(json.RawMessage(nil), trimmedInput...)
			}
		}
		return nil
	}
	effectiveInput := trimmedInput
	if !hasRawInput && s.manageSubagentInputs != nil {
		effectiveInput = s.manageSubagentInputs[id]
	}
	if s.manageSubagentInputs != nil && id != "" {
		delete(s.manageSubagentInputs, id)
	}
	var in struct {
		Action          string   `json:"Action"`
		ActionLower     string   `json:"action"`
		ConversationIDs []string `json:"ConversationIds"`
		ConversationLo  []string `json:"conversationIds"`
	}
	if len(effectiveInput) == 0 || json.Unmarshal(effectiveInput, &in) != nil {
		return nil
	}
	action := strings.ToLower(firstNonEmpty(in.Action, in.ActionLower))
	switch action {
	case "kill_all":
		for _, subID := range s.subagentOrder {
			sub := s.subagents[subID]
			if err := s.closeSubagentWithLinked(sub, harness.SubagentActionCancelled, "", false); err != nil {
				return err
			}
		}
	case "kill":
		targets := in.ConversationIDs
		if len(targets) == 0 {
			targets = in.ConversationLo
		}
		for _, convID := range targets {
			subID := s.subagentByConv[strings.TrimSpace(convID)]
			if subID == "" {
				subID = strings.TrimSpace(convID)
			}
			sub := s.subagents[subID]
			if err := s.closeSubagentWithLinked(sub, harness.SubagentActionCancelled, "", false); err != nil {
				return err
			}
		}
	}
	return nil
}

func (s *runState) resolveChildSession(sessionID string, update json.RawMessage) (*antigravitySubagent, bool, error) {
	if subID := s.subagentByConv[sessionID]; subID != "" {
		if sub := s.subagents[subID]; sub != nil {
			return sub, true, nil
		}
	}
	if sub := s.subagents[sessionID]; sub != nil {
		return sub, true, nil
	}
	var meta struct {
		ParentSessionID string `json:"parentSessionId"`
		Role            string `json:"role"`
		AgentType       string `json:"agentType"`
		Meta            struct {
			ParentSessionID string `json:"parentSessionId"`
			Role            string `json:"role"`
			AgentType       string `json:"agentType"`
		} `json:"_meta"`
	}
	if len(update) > 0 {
		_ = json.Unmarshal(update, &meta)
	}
	parent := firstNonEmpty(meta.ParentSessionID, meta.Meta.ParentSessionID)
	if parent == "" {
		return nil, false, nil
	}
	var parentSubID string
	if parent != s.sessionID {
		mapped := s.subagentByConv[parent]
		if mapped == "" {
			mapped = parent
		}
		if s.subagents[mapped] == nil {
			return nil, false, nil
		}
		parentSubID = mapped
	}
	sub := s.ensureSubagent(sessionID)
	if sub == nil {
		// Parent lineage is verified; drop updates above maxTrackedSubagents rather
		// than misclassifying the child as a foreign session.
		return nil, true, nil
	}
	sub.conversationID = sessionID
	sub.parentSubagentID = parentSubID
	sub.role = firstNonEmpty(meta.Role, meta.Meta.Role, meta.AgentType, meta.Meta.AgentType, "Subagent")
	sub.agentType = firstNonEmpty(meta.AgentType, meta.Meta.AgentType)
	if s.subagentByConv == nil {
		s.subagentByConv = map[string]string{}
	}
	s.subagentByConv[sessionID] = sub.id
	if err := s.emitSubagentEvent(harness.SubagentEvent{
		Action:           harness.SubagentActionStarted,
		SubagentID:       sub.id,
		ParentSubagentID: sub.parentSubagentID,
		ConversationID:   sessionID,
		Role:             sub.role,
		AgentType:        sub.agentType,
	}); err != nil {
		return nil, true, err
	}
	return sub, true, nil
}

func (s *runState) handleChildSessionUpdate(sub *antigravitySubagent, raw json.RawMessage) error {
	if sub == nil || sub.closed {
		return nil
	}
	var base struct {
		SessionUpdate string `json:"sessionUpdate"`
		Type          string `json:"type"`
		Status        string `json:"status"`
		Error         string `json:"error"`
	}
	if json.Unmarshal(raw, &base) != nil {
		return nil
	}
	kind := firstNonEmpty(base.SessionUpdate, base.Type)
	switch kind {
	case "agent_thought_chunk":
		text := extractUpdateText(raw)
		if text == "" {
			return nil
		}
		if sub.activeMsgID != "" || sub.pendingText.Len() > 0 {
			if err := s.flushSubagentMessage(sub); err != nil {
				return err
			}
			if t := strings.TrimSpace(sub.pendingText.String()); t != "" {
				sub.lastMessageText = t
			}
			sub.pendingText.Reset()
			sub.activeMsgID = ""
			sub.pendingDirty = false
			sub.lastDeltaEmit = time.Time{}
		}
		if sub.activeThoughtID == "" {
			sub.thoughtSeq++
			sub.activeThoughtID = fmt.Sprintf("%s-thought-%d", sub.id, sub.thoughtSeq)
		}
		wasFull := sub.pendingThought.Len() >= maxMessageText
		if !wasFull {
			sub.pendingThought.WriteString(text)
		} else if !sub.thoughtDirty {
			return nil
		}
		if antigravitySubagentDeltaInterval <= 0 || sub.lastThoughtEmit.IsZero() || time.Since(sub.lastThoughtEmit) >= antigravitySubagentDeltaInterval {
			sub.lastThoughtEmit = time.Now()
			sub.thoughtDirty = false
			return s.emitSubagentEvent(harness.SubagentEvent{
				Action:     harness.SubagentActionReasoning,
				SubagentID: sub.id,
				MessageID:  sub.activeThoughtID,
				Text:       boundedText(sub.pendingThought.String()),
			})
		}
		sub.thoughtDirty = true
		return nil
	case "agent_message_chunk":
		text := extractUpdateText(raw)
		if text == "" {
			return nil
		}
		if sub.activeThoughtID != "" {
			if err := s.resetSubagentThought(sub); err != nil {
				return err
			}
		}
		if sub.activeMsgID == "" {
			sub.msgSeq++
			sub.activeMsgID = fmt.Sprintf("%s-msg-%d", sub.id, sub.msgSeq)
		}
		wasFull := sub.pendingText.Len() >= maxMessageText
		if !wasFull {
			sub.pendingText.WriteString(text)
		} else if !sub.pendingDirty {
			return nil
		}
		if antigravitySubagentDeltaInterval <= 0 || sub.lastDeltaEmit.IsZero() || time.Since(sub.lastDeltaEmit) >= antigravitySubagentDeltaInterval {
			sub.lastDeltaEmit = time.Now()
			sub.pendingDirty = false
			return s.emitSubagentEvent(harness.SubagentEvent{
				Action:     harness.SubagentActionMessage,
				SubagentID: sub.id,
				MessageID:  sub.activeMsgID,
				Phase:      "commentary",
				Text:       boundedText(sub.pendingText.String()),
			})
		}
		sub.pendingDirty = true
		return nil
	case "tool_call", "tool_call_update":
		var tc struct {
			ToolCallID string          `json:"toolCallId"`
			Title      string          `json:"title"`
			Kind       string          `json:"kind"`
			Status     string          `json:"status"`
			RawInput   json.RawMessage `json:"rawInput"`
			RawOutput  json.RawMessage `json:"rawOutput"`
			Content    json.RawMessage `json:"content"`
		}
		if json.Unmarshal(raw, &tc) != nil || strings.TrimSpace(tc.ToolCallID) == "" {
			return nil
		}
		if sub.toolNames == nil {
			sub.toolNames = map[string]string{}
		}
		toolID := strings.TrimSpace(tc.ToolCallID)
		_, toolSeen := sub.toolNames[toolID]
		if kind == "tool_call" || !toolSeen {
			if err := s.resetSubagentThought(sub); err != nil {
				return err
			}
			if err := s.flushSubagentMessage(sub); err != nil {
				return err
			}
			sub.pendingText.Reset()
			sub.lastMessageText = ""
			sub.activeMsgID = ""
			sub.pendingDirty = false
			sub.lastDeltaEmit = time.Time{}
		}
		name := firstNonEmpty(tc.Title, sub.toolNames[toolID], tc.Kind, "tool")
		if tc.Title != "" || (kind == "tool_call" && tc.Kind != "" && sub.toolNames[toolID] == "") || !toolSeen {
			sub.toolNames[toolID] = name
		}
		status := strings.ToLower(strings.TrimSpace(tc.Status))
		switch status {
		case "", "pending", "inprogress", "running", "started":
			status = "in_progress"
		}
		failed := status == "failed" || status == "error" || status == "aborted"
		var args string
		if val, ok := isMeaningfulRawInput(tc.RawInput); ok {
			args = val
		}
		output := extractToolOutput(tc.RawOutput, tc.Content)
		return s.emitSubagentEvent(harness.SubagentEvent{
			Action:     harness.SubagentActionTool,
			SubagentID: sub.id,
			Tool: &harness.SubagentToolEvent{
				ID:     toolID,
				Name:   name,
				Args:   args,
				Status: status,
				Result: output,
				Failed: failed,
			},
		})
	case "session_completed", "turn_completed", "completed":
		final := firstNonEmpty(strings.TrimSpace(sub.pendingText.String()), sub.lastMessageText)
		if t := strings.TrimSpace(extractUpdateText(raw)); t != "" {
			final = t
		}
		return s.closeSubagentWithLinked(sub, harness.SubagentActionCompleted, final, false)
	case "session_failed", "turn_failed", "failed":
		return s.closeSubagentWithLinked(sub, harness.SubagentActionFailed, firstNonEmpty(base.Error, extractUpdateText(raw), "Subagent failed"), false)
	case "session_cancelled", "session_canceled", "turn_cancelled", "turn_canceled", "cancelled", "canceled":
		return s.closeSubagentWithLinked(sub, harness.SubagentActionCancelled, "", false)
	}
	return nil
}

func (s *runState) observePromptUsage(raw json.RawMessage) {
	if len(raw) == 0 {
		return
	}
	var resp struct {
		Usage *struct {
			InputTokens  int64 `json:"inputTokens"`
			OutputTokens int64 `json:"outputTokens"`
			InputSnake   int64 `json:"input_tokens"`
			OutputSnake  int64 `json:"output_tokens"`
		} `json:"usage"`
	}
	if json.Unmarshal(raw, &resp) != nil || resp.Usage == nil {
		return
	}
	if resp.Usage.InputTokens > 0 || resp.Usage.OutputTokens > 0 {
		s.usage.InputTokens = max(s.usage.InputTokens, resp.Usage.InputTokens)
		s.usage.OutputTokens = max(s.usage.OutputTokens, resp.Usage.OutputTokens)
	}
	if resp.Usage.InputSnake > 0 || resp.Usage.OutputSnake > 0 {
		s.usage.InputTokens = max(s.usage.InputTokens, resp.Usage.InputSnake)
		s.usage.OutputTokens = max(s.usage.OutputTokens, resp.Usage.OutputSnake)
	}
}

func (s *runState) onSteerAccepted(yieldedResult json.RawMessage) error {
	s.observePromptUsage(yieldedResult)
	if err := s.flushCommentary(); err != nil {
		return err
	}
	s.activeThoughtID = ""
	s.lastMessageText = ""
	return nil
}

func (s *runState) completePrompt(raw json.RawMessage) (harness.Result, error) {
	var resp struct {
		StopReason string `json:"stopReason"`
	}
	if len(raw) > 0 {
		_ = json.Unmarshal(raw, &resp)
	}
	s.observePromptUsage(raw)

	final := firstNonEmpty(strings.TrimSpace(s.pendingText.String()), s.lastMessageText, strings.TrimSpace(s.text.String()))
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

	if phase != "needs_input" {
		if err := s.settleOpenSubagents(phase, blocker); err != nil {
			return s.errorResult(err), err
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

func (s *runState) settleOpenSubagents(phase, blocker string) error {
	if phase == "needs_input" {
		return nil
	}
	for _, id := range s.subagentOrder {
		sub := s.subagents[id]
		if sub == nil || sub.closed {
			continue
		}
		switch phase {
		case "cancelled":
			if err := s.closeSubagentWithLinked(sub, harness.SubagentActionCancelled, "", true); err != nil {
				return err
			}
		case "failed":
			if err := s.closeSubagentWithLinked(sub, harness.SubagentActionFailed, firstNonEmpty(blocker, "Parent turn failed"), true); err != nil {
				return err
			}
		default:
			if err := s.closeSubagentWithLinked(sub, harness.SubagentActionCompleted, "", true); err != nil {
				return err
			}
		}
	}
	return nil
}

func normalizeToolToken(name string) string {
	trimmed := strings.TrimSpace(name)
	trimmed = strings.TrimPrefix(trimmed, "Run ")
	trimmed = strings.TrimPrefix(trimmed, "run ")
	return strings.ToLower(strings.TrimSpace(trimmed))
}

func isInvokeSubagentTool(name string) bool {
	n := normalizeToolToken(name)
	return n == "invoke_subagent" || strings.HasSuffix(n, ":invoke_subagent") || strings.HasSuffix(n, ".invoke_subagent")
}

func isManageSubagentsTool(name string) bool {
	n := normalizeToolToken(name)
	return n == "manage_subagents" || strings.HasSuffix(n, ":manage_subagents") || strings.HasSuffix(n, ".manage_subagents")
}

func extractToolOutput(rawOutput, content json.RawMessage) string {
	contentText := extractJSONTextValue(content)
	rawText := extractJSONTextValue(rawOutput)
	// Prefer structured content (such as unified diffs or real terminal output)
	// over rawOutput, except when content is only a bare "[terminal <id>]" placeholder.
	if contentText != "" && (!strings.HasPrefix(contentText, "[terminal ") || !strings.HasSuffix(contentText, "]") || rawText == "") {
		return boundedText(contentText)
	}
	if rawText != "" {
		return boundedText(rawText)
	}
	return ""
}

func extractJSONTextValue(raw json.RawMessage) string {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return ""
	}
	var asString string
	if json.Unmarshal(trimmed, &asString) == nil {
		return strings.TrimSpace(asString)
	}
	var asBlocks []json.RawMessage
	if json.Unmarshal(trimmed, &asBlocks) == nil {
		var parts []string
		for _, blk := range asBlocks {
			if text := extractContentBlockText(blk, 0); text != "" {
				parts = append(parts, text)
			}
		}
		return strings.Join(parts, "\n")
	}
	if text, isBlock := extractContentBlockObject(trimmed, 0); isBlock {
		return text
	}
	var emptyObj map[string]json.RawMessage
	if json.Unmarshal(trimmed, &emptyObj) == nil && len(emptyObj) == 0 {
		return ""
	}
	return string(trimmed)
}

func extractContentBlockText(raw json.RawMessage, depth int) string {
	if depth > 4 {
		return ""
	}
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return ""
	}
	var asString string
	if json.Unmarshal(trimmed, &asString) == nil {
		return strings.TrimSpace(asString)
	}
	var asBlocks []json.RawMessage
	if json.Unmarshal(trimmed, &asBlocks) == nil {
		var parts []string
		for _, blk := range asBlocks {
			if text := extractContentBlockText(blk, depth+1); text != "" {
				parts = append(parts, text)
			}
		}
		return strings.Join(parts, "\n")
	}
	text, _ := extractContentBlockObject(trimmed, depth)
	return text
}

func extractContentBlockObject(raw json.RawMessage, depth int) (string, bool) {
	if depth > 4 {
		return "", false
	}
	var blk struct {
		Type       string          `json:"type"`
		Text       json.RawMessage `json:"text"`
		Output     json.RawMessage `json:"output"`
		TerminalID string          `json:"terminalId"`
		Content    json.RawMessage `json:"content"`
		Path       string          `json:"path"`
		OldText    *string         `json:"oldText"`
		NewText    *string         `json:"newText"`
	}
	if json.Unmarshal(raw, &blk) != nil {
		return "", false
	}
	textVal := decodeOptionalJSONString(blk.Text)
	outputVal := decodeOptionalJSONString(blk.Output)
	if strings.EqualFold(strings.TrimSpace(blk.Type), "terminal") {
		if out := firstNonEmpty(outputVal, textVal); out != "" {
			return out, true
		}
		if id := strings.TrimSpace(blk.TerminalID); id != "" {
			return "[terminal " + id + "]", true
		}
		return "", true
	}
	if strings.EqualFold(strings.TrimSpace(blk.Type), "diff") {
		var oldText, newText string
		if blk.OldText != nil {
			oldText = *blk.OldText
		}
		if blk.NewText != nil {
			newText = *blk.NewText
		}
		return formatUnifiedDiff(blk.Path, oldText, newText), true
	}
	if strings.TrimSpace(textVal) != "" {
		return strings.TrimSpace(textVal), true
	}
	if len(bytes.TrimSpace(blk.Content)) > 0 && !bytes.Equal(bytes.TrimSpace(blk.Content), []byte("null")) {
		return extractContentBlockText(blk.Content, depth+1), true
	}
	if strings.TrimSpace(blk.Type) != "" {
		var fields map[string]json.RawMessage
		if json.Unmarshal(raw, &fields) == nil {
			for k := range fields {
				if k != "type" && k != "text" && k != "content" {
					return "", false
				}
			}
			return "", true
		}
	}
	return "", false
}

func decodeOptionalJSONString(raw json.RawMessage) string {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return ""
	}
	var s string
	if json.Unmarshal(trimmed, &s) == nil {
		return s
	}
	return ""
}

type diffOp struct {
	tag  byte // ' ', '-', '+'
	text string
}

const (
	diffContextLines = 3
	diffMaxDPDim     = 600
	diffMaxDPProduct = 250_000
)

func formatUnifiedDiff(path, oldText, newText string) string {
	oldLines := splitDiffLines(oldText)
	newLines := splitDiffLines(newText)
	if len(oldLines) == 0 && len(newLines) == 0 {
		return ""
	}
	if len(oldLines) == len(newLines) {
		same := true
		for i := range oldLines {
			if oldLines[i] != newLines[i] {
				same = false
				break
			}
		}
		if same {
			if oldText != newText && strings.HasSuffix(oldText, "\n") != strings.HasSuffix(newText, "\n") && len(oldLines) > 0 {
				cleanPath := strings.TrimSpace(path)
				if cleanPath == "" {
					cleanPath = "file"
				}
				headerPath := strings.TrimLeft(cleanPath, "/")
				if headerPath == "" {
					headerPath = "file"
				}
				lastLine := oldLines[len(oldLines)-1]
				lineNo := len(oldLines)
				if strings.HasSuffix(oldText, "\n") {
					return fmt.Sprintf("--- a/%s\n+++ b/%s\n@@ -%d,1 +%d,1 @@\n-%s\n+%s\n\\ No newline at end of file", headerPath, headerPath, lineNo, lineNo, lastLine, lastLine)
				}
				return fmt.Sprintf("--- a/%s\n+++ b/%s\n@@ -%d,1 +%d,1 @@\n-%s\n\\ No newline at end of file\n+%s", headerPath, headerPath, lineNo, lineNo, lastLine, lastLine)
			}
			return ""
		}
	}
	cleanPath := strings.TrimSpace(path)
	if cleanPath == "" {
		cleanPath = "file"
	}
	headerPath := strings.TrimLeft(cleanPath, "/")
	if headerPath == "" {
		headerPath = "file"
	}
	oldHeader := "--- a/" + headerPath
	newHeader := "+++ b/" + headerPath
	if len(oldLines) == 0 {
		oldHeader = "--- /dev/null"
	}
	if len(newLines) == 0 {
		newHeader = "+++ /dev/null"
	}

	ops := computeDiffOps(oldLines, newLines)
	type hunkRange struct{ start, end int }
	var ranges []hunkRange
	for i, op := range ops {
		if op.tag == ' ' {
			continue
		}
		s := max(0, i-diffContextLines)
		e := min(len(ops), i+diffContextLines+1)
		if len(ranges) > 0 && s <= ranges[len(ranges)-1].end {
			ranges[len(ranges)-1].end = e
		} else {
			ranges = append(ranges, hunkRange{start: s, end: e})
		}
	}
	if len(ranges) == 0 {
		return ""
	}

	var b strings.Builder
	b.WriteString(oldHeader)
	b.WriteByte('\n')
	b.WriteString(newHeader)
	oldLine := 1
	newLine := 1
	idx := 0
	for _, r := range ranges {
		for idx < r.start {
			if ops[idx].tag != '+' {
				oldLine++
			}
			if ops[idx].tag != '-' {
				newLine++
			}
			idx++
		}
		oldCount, newCount := 0, 0
		for j := r.start; j < r.end; j++ {
			if ops[j].tag != '+' {
				oldCount++
			}
			if ops[j].tag != '-' {
				newCount++
			}
		}
		oldStart := oldLine
		if oldCount == 0 {
			oldStart = oldLine - 1
		}
		newStart := newLine
		if newCount == 0 {
			newStart = newLine - 1
		}
		fmt.Fprintf(&b, "\n@@ -%d,%d +%d,%d @@", oldStart, oldCount, newStart, newCount)
		for idx < r.end {
			op := ops[idx]
			b.WriteByte('\n')
			b.WriteByte(op.tag)
			b.WriteString(op.text)
			if op.tag != '+' {
				oldLine++
			}
			if op.tag != '-' {
				newLine++
			}
			idx++
		}
	}
	return b.String()
}

func splitDiffLines(s string) []string {
	if s == "" {
		return nil
	}
	lines := strings.Split(s, "\n")
	if len(lines) > 0 && lines[len(lines)-1] == "" {
		lines = lines[:len(lines)-1]
	}
	for i := range lines {
		lines[i] = strings.TrimSuffix(lines[i], "\r")
	}
	return lines
}

func computeDiffOps(oldLines, newLines []string) []diffOp {
	n, m := len(oldLines), len(newLines)
	if n == 0 {
		ops := make([]diffOp, m)
		for j, line := range newLines {
			ops[j] = diffOp{tag: '+', text: line}
		}
		return ops
	}
	if m == 0 {
		ops := make([]diffOp, n)
		for i, line := range oldLines {
			ops[i] = diffOp{tag: '-', text: line}
		}
		return ops
	}
	// Strip common prefix/suffix first to shrink the LCS DP table.
	prefix := 0
	for prefix < n && prefix < m && oldLines[prefix] == newLines[prefix] {
		prefix++
	}
	suffix := 0
	for suffix < n-prefix && suffix < m-prefix && oldLines[n-1-suffix] == newLines[m-1-suffix] {
		suffix++
	}
	midOld := oldLines[prefix : n-suffix]
	midNew := newLines[prefix : m-suffix]
	mn, mm := len(midOld), len(midNew)
	if mn == 0 || mm == 0 {
		ops := make([]diffOp, 0, n+m)
		for i := range prefix {
			ops = append(ops, diffOp{tag: ' ', text: oldLines[i]})
		}
		for _, line := range midOld {
			ops = append(ops, diffOp{tag: '-', text: line})
		}
		for _, line := range midNew {
			ops = append(ops, diffOp{tag: '+', text: line})
		}
		for k := n - suffix; k < n; k++ {
			ops = append(ops, diffOp{tag: ' ', text: oldLines[k]})
		}
		return ops
	}
	if mn > diffMaxDPDim || mm > diffMaxDPDim || mn*mm > diffMaxDPProduct {
		return computeAffixDiffOps(oldLines, newLines)
	}
	stride := mm + 1
	dp := make([]int32, (mn+1)*stride)
	for i := mn - 1; i >= 0; i-- {
		row := i * stride
		nextRow := (i + 1) * stride
		for j := mm - 1; j >= 0; j-- {
			if midOld[i] == midNew[j] {
				dp[row+j] = dp[nextRow+j+1] + 1
			} else if dp[nextRow+j] >= dp[row+j+1] {
				dp[row+j] = dp[nextRow+j]
			} else {
				dp[row+j] = dp[row+j+1]
			}
		}
	}
	ops := make([]diffOp, 0, n+m)
	for i := range prefix {
		ops = append(ops, diffOp{tag: ' ', text: oldLines[i]})
	}
	i, j := 0, 0
	for i < mn && j < mm {
		switch {
		case midOld[i] == midNew[j]:
			ops = append(ops, diffOp{tag: ' ', text: midOld[i]})
			i++
			j++
		case dp[(i+1)*stride+j] >= dp[i*stride+j+1]:
			ops = append(ops, diffOp{tag: '-', text: midOld[i]})
			i++
		default:
			ops = append(ops, diffOp{tag: '+', text: midNew[j]})
			j++
		}
	}
	for ; i < mn; i++ {
		ops = append(ops, diffOp{tag: '-', text: midOld[i]})
	}
	for ; j < mm; j++ {
		ops = append(ops, diffOp{tag: '+', text: midNew[j]})
	}
	for k := n - suffix; k < n; k++ {
		ops = append(ops, diffOp{tag: ' ', text: oldLines[k]})
	}
	return ops
}

func computeAffixDiffOps(oldLines, newLines []string) []diffOp {
	n, m := len(oldLines), len(newLines)
	prefix := 0
	for prefix < n && prefix < m && oldLines[prefix] == newLines[prefix] {
		prefix++
	}
	suffix := 0
	for suffix < n-prefix && suffix < m-prefix && oldLines[n-1-suffix] == newLines[m-1-suffix] {
		suffix++
	}
	ops := make([]diffOp, 0, n+m)
	for i := range prefix {
		ops = append(ops, diffOp{tag: ' ', text: oldLines[i]})
	}
	for i := prefix; i < n-suffix; i++ {
		ops = append(ops, diffOp{tag: '-', text: oldLines[i]})
	}
	for j := prefix; j < m-suffix; j++ {
		ops = append(ops, diffOp{tag: '+', text: newLines[j]})
	}
	for i := n - suffix; i < n; i++ {
		ops = append(ops, diffOp{tag: ' ', text: oldLines[i]})
	}
	return ops
}

func extractConversationID(output string, meta map[string]any, rawPayloads ...json.RawMessage) string {
	if meta != nil {
		if id, _ := meta["conversationId"].(string); strings.TrimSpace(id) != "" {
			return strings.TrimSpace(id)
		}
		if id, _ := meta["conversation_id"].(string); strings.TrimSpace(id) != "" {
			return strings.TrimSpace(id)
		}
	}
	if id := extractConversationIDFromText(output); id != "" {
		return id
	}
	for _, raw := range rawPayloads {
		if id := extractConversationIDFromRaw(raw, 0); id != "" {
			return id
		}
	}
	return ""
}

func extractConversationIDFromRaw(raw json.RawMessage, depth int) string {
	if depth > 4 {
		return ""
	}
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return ""
	}
	var asString string
	if json.Unmarshal(trimmed, &asString) == nil {
		return extractConversationIDFromText(asString)
	}
	var asArray []json.RawMessage
	if json.Unmarshal(trimmed, &asArray) == nil {
		for _, elem := range asArray {
			if id := extractConversationIDFromRaw(elem, depth+1); id != "" {
				return id
			}
		}
		return ""
	}
	var obj map[string]any
	if json.Unmarshal(trimmed, &obj) == nil && obj != nil {
		if id, _ := obj["conversationId"].(string); strings.TrimSpace(id) != "" {
			return strings.TrimSpace(id)
		}
		if id, _ := obj["conversation_id"].(string); strings.TrimSpace(id) != "" {
			return strings.TrimSpace(id)
		}
	}
	return extractConversationIDFromText(string(trimmed))
}

func extractConversationIDFromText(output string) string {
	if output == "" {
		return ""
	}
	// Handle both pure JSON and a prefix line before a JSON object
	// (e.g. "Created the following subagent:\n{\"conversationId\":\"...\"}").
	for idx := 0; idx < len(output); idx++ {
		if output[idx] != '{' {
			continue
		}
		var obj map[string]any
		dec := json.NewDecoder(strings.NewReader(output[idx:]))
		if dec.Decode(&obj) == nil && obj != nil {
			if id, _ := obj["conversationId"].(string); strings.TrimSpace(id) != "" {
				return strings.TrimSpace(id)
			}
			if id, _ := obj["conversation_id"].(string); strings.TrimSpace(id) != "" {
				return strings.TrimSpace(id)
			}
		}
	}
	return ""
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
