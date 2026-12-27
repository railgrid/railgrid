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

package acp

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/url"
	"slices"
	"strings"

	"github.com/railgrid/railgrid/pkg/addons/edges/runner/harness"
)

func jsonEscapeNoHTML(s string) (string, bool) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(s); err != nil {
		return "", false
	}
	trimmed := strings.TrimSuffix(buf.String(), "\n")
	if len(trimmed) < 2 {
		return "", false
	}
	return trimmed[1 : len(trimmed)-1], true
}

// ExpandSecrets expands secrets with JSON-escaped (1x/2x, HTML-escaped and raw)
// and URL-encoded variants sorted longest-first so overlapping tokens and
// "Bearer <token>" headers redact cleanly.
func ExpandSecrets(secrets []string) []string {
	seen := make(map[string]struct{}, 4*len(secrets))
	out := make([]string, 0, 4*len(secrets))
	add := func(s string) {
		if s == "" {
			return
		}
		if _, ok := seen[s]; ok {
			return
		}
		seen[s] = struct{}{}
		out = append(out, s)
	}
	for _, secret := range secrets {
		if secret == "" {
			continue
		}
		add(secret)
		if encoded, err := json.Marshal(secret); err == nil && len(encoded) >= 2 {
			once := string(encoded[1 : len(encoded)-1])
			add(once)
			if twice, err := json.Marshal(once); err == nil && len(twice) >= 2 {
				add(string(twice[1 : len(twice)-1]))
			}
		}
		if once, ok := jsonEscapeNoHTML(secret); ok {
			add(once)
			if twice, ok := jsonEscapeNoHTML(once); ok {
				add(twice)
			}
		}
		add(url.QueryEscape(secret))
		add(url.PathEscape(secret))
	}
	slices.SortFunc(out, func(a, b string) int {
		if len(a) != len(b) {
			return len(b) - len(a)
		}
		return strings.Compare(a, b)
	})
	return out
}

// RedactSecrets replaces every occurrence of any expanded secret with "[redacted]".
func RedactSecrets(text string, expanded []string) string {
	for _, secret := range expanded {
		if secret != "" {
			text = strings.ReplaceAll(text, secret, "[redacted]")
		}
	}
	return text
}

// RedactClarification returns a copy of c with all secrets scrubbed.
func RedactClarification(c *harness.Clarification, expanded []string) *harness.Clarification {
	if c == nil {
		return nil
	}
	copyC := *c
	copyC.Text = RedactSecrets(c.Text, expanded)
	if len(c.Questions) > 0 {
		copyC.Questions = make([]harness.Question, len(c.Questions))
		for i, q := range c.Questions {
			q.ID = RedactSecrets(q.ID, expanded)
			q.Prompt = RedactSecrets(q.Prompt, expanded)
			if len(q.Options) > 0 {
				opts := make([]harness.QuestionOption, len(q.Options))
				for j, opt := range q.Options {
					opt.Label = RedactSecrets(opt.Label, expanded)
					opt.Description = RedactSecrets(opt.Description, expanded)
					opts[j] = opt
				}
				q.Options = opts
			}
			copyC.Questions[i] = q
		}
	}
	return &copyC
}

// RedactingEmit wraps emit so every message, JSON payload, and clarification
// has secrets scrubbed before leaving the adapter.
func RedactingEmit(emit harness.Emit, secrets []string) harness.Emit {
	expanded := ExpandSecrets(secrets)
	if emit == nil || len(expanded) == 0 {
		return emit
	}
	return func(event harness.Event) error {
		event.Message = RedactSecrets(event.Message, expanded)
		if len(event.Data) > 0 {
			event.Data = json.RawMessage(RedactSecrets(string(event.Data), expanded))
		}
		if event.Clarification != nil {
			event.Clarification = RedactClarification(event.Clarification, expanded)
		}
		return emit(event)
	}
}

type redactingPermissionAsker struct {
	inner    harness.PermissionAsker
	expanded []string
}

func (a redactingPermissionAsker) AskPermission(ctx context.Context, req harness.PermissionRequest) (harness.PermissionVerdict, error) {
	req.Tool = RedactSecrets(req.Tool, a.expanded)
	req.Input = RedactSecrets(req.Input, a.expanded)
	if len(req.Options) > 0 {
		redacted := make([]harness.PermissionOption, len(req.Options))
		for i, opt := range req.Options {
			redacted[i] = harness.PermissionOption{
				OptionID: RedactSecrets(opt.OptionID, a.expanded),
				Name:     RedactSecrets(opt.Name, a.expanded),
				Kind:     RedactSecrets(opt.Kind, a.expanded),
			}
		}
		req.Options = redacted
	}
	return a.inner.AskPermission(ctx, req)
}

// RedactingPermissionAsker wraps asker so secrets are scrubbed from Tool and
// Input before persisting or forwarding permission requests.
func RedactingPermissionAsker(asker harness.PermissionAsker, secrets []string) harness.PermissionAsker {
	expanded := ExpandSecrets(secrets)
	if asker == nil || len(expanded) == 0 {
		return asker
	}
	return redactingPermissionAsker{inner: asker, expanded: expanded}
}

type redactingElicitationAsker struct {
	inner    harness.ElicitationAsker
	expanded []string
}

func (a redactingElicitationAsker) AskElicitation(ctx context.Context, req harness.ElicitationRequest) (harness.ElicitationAnswer, error) {
	if c := RedactClarification(&req.Clarification, a.expanded); c != nil {
		req.Clarification = *c
	}
	if len(req.RequestedSchema) > 0 {
		req.RequestedSchema = json.RawMessage(RedactSecrets(string(req.RequestedSchema), a.expanded))
	}
	return a.inner.AskElicitation(ctx, req)
}

// RedactingElicitationAsker scrubs secrets from elicitation prompts, questions,
// options, and schema payloads before persisting or forwarding to a human.
func RedactingElicitationAsker(asker harness.ElicitationAsker, secrets []string) harness.ElicitationAsker {
	expanded := ExpandSecrets(secrets)
	if asker == nil || len(expanded) == 0 {
		return asker
	}
	return redactingElicitationAsker{inner: asker, expanded: expanded}
}

type redactedError struct {
	msg      string
	cause    error
	expanded []string
}

func (e *redactedError) Error() string { return e.msg }

func (e *redactedError) Is(target error) bool {
	return errors.Is(e.cause, target)
}

func (e *redactedError) As(target any) bool {
	switch t := target.(type) {
	case **harness.ProcessCleanupError:
		var orig *harness.ProcessCleanupError
		if errors.As(e.cause, &orig) && orig != nil {
			cp := *orig
			cp.Reference = RedactSecrets(cp.Reference, e.expanded)
			*t = &cp
			return true
		}
		return false
	case **RPCError:
		var orig *RPCError
		if errors.As(e.cause, &orig) && orig != nil {
			cp := *orig
			cp.Message = RedactSecrets(cp.Message, e.expanded)
			if len(cp.Data) > 0 {
				cp.Data = json.RawMessage(RedactSecrets(string(cp.Data), e.expanded))
			}
			*t = &cp
			return true
		}
		return false
	default:
		return false
	}
}

// RedactResult scrubs all secrets from a terminal harness.Result and error
// while preserving sentinel/cleanup error matching (e.g. ErrProcessCleanupUnconfirmed).
func RedactResult(result harness.Result, err error, secrets []string) (harness.Result, error) {
	expanded := ExpandSecrets(secrets)
	if len(expanded) == 0 {
		return result, err
	}
	result.Blocker = RedactSecrets(result.Blocker, expanded)
	result.Final = RedactSecrets(result.Final, expanded)
	if result.Clarification != nil {
		result.Clarification = RedactClarification(result.Clarification, expanded)
	}
	if err != nil {
		msg := err.Error()
		redactedMsg := RedactSecrets(msg, expanded)
		var cleanupErr *harness.ProcessCleanupError
		refDirty := errors.As(err, &cleanupErr) && cleanupErr != nil && RedactSecrets(cleanupErr.Reference, expanded) != cleanupErr.Reference
		var rpcErr *RPCError
		rpcDirty := errors.As(err, &rpcErr) && rpcErr != nil && (RedactSecrets(rpcErr.Message, expanded) != rpcErr.Message || (len(rpcErr.Data) > 0 && RedactSecrets(string(rpcErr.Data), expanded) != string(rpcErr.Data)))
		if redactedMsg != msg || refDirty || rpcDirty {
			err = &redactedError{
				msg:      redactedMsg,
				cause:    err,
				expanded: expanded,
			}
		}
	}
	return result, err
}
