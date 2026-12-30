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

package addon

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/rest"
)

const (
	resolveTurnPath     = "/apis/agents.ai.railgrid.ai/v1alpha1/resolve-turn"
	resolveTurnTimeout  = 15 * time.Second
	maxResolveTurnBytes = 1 << 20
)

var (
	// ErrAgentsUnavailable reports that the agents add-on's resolve-turn
	// resource is not available in the caller's workspace (HTTP 404).
	ErrAgentsUnavailable = errors.New("agents add-on resolve-turn endpoint is not available")
	// ErrTurnForbidden reports that the agents add-on rejected the turn
	// context as missing, inactive, invalid, or unauthorized (HTTP 403).
	ErrTurnForbidden = errors.New("agent turn context is forbidden")
)

// ResolvedTurn is the verified metadata returned by the agents add-on for an
// active agent turn context attached to an MCP tool call.
type ResolvedTurn struct {
	AgentRef         string          `json:"agentRef"`
	AgentUID         string          `json:"agentUid"`
	SessionID        string          `json:"sessionId"`
	TurnID           string          `json:"turnId"`
	Actor            string          `json:"actor,omitempty"`
	CreatedBy        string          `json:"createdBy,omitempty"`
	ThreadVisibility string          `json:"threadVisibility,omitempty"`
	Trigger          string          `json:"trigger,omitempty"`
	IsInteractive    bool            `json:"isInteractive"`
	// ActorIdentity is populated from the workspace directory when Actor is a
	// human identity (non-empty and not "system" / "system:*") and the
	// directory lookup succeeds. If the directory is unavailable or the actor
	// is not a current workspace member, ActorIdentity remains nil while the
	// verified turn fields above are still returned.
	ActorIdentity *CallerIdentity `json:"actorIdentity,omitempty"`
}

type resolveTurnRequest struct {
	TurnID      string `json:"turnId"`
	TurnToken   string `json:"turnToken"`
	TargetGroup string `json:"targetGroup"`
}

// ResolveTurn verifies and resolves the agent turn context attached to this
// call against the agents add-on's workspace-level resolve-turn resource.
//
// It returns (nil, nil) when the call carries no turn context. On HTTP 404 it
// returns ErrAgentsUnavailable; on HTTP 403 it returns ErrTurnForbidden.
//
// When the resolved Actor is a human user (non-empty and neither "system" nor
// prefixed with "system:"), ResolveTurn attempts to enrich ActorIdentity via
// c.Directory().Lookup(ctx, res.Actor). Directory unavailability or lookup
// failures are ignored so callers still receive the verified turn metadata and
// can decide whether to require ActorIdentity != nil.
func (c Call) ResolveTurn(ctx context.Context) (*ResolvedTurn, error) {
	tc, ok := c.TurnContext()
	if !ok {
		return nil, nil
	}
	if c.Config == nil || strings.TrimSpace(c.Config.Host) == "" {
		return nil, errors.New("resolve-turn: call has no workspace client config")
	}
	httpClient, err := rest.HTTPClientFor(rest.CopyConfig(c.Config))
	if err != nil {
		return nil, fmt.Errorf("resolve-turn: building HTTP client: %w", err)
	}
	body, err := json.Marshal(resolveTurnRequest{
		TurnID:      tc.TurnID,
		TurnToken:   tc.TurnToken,
		TargetGroup: c.group,
	})
	if err != nil {
		return nil, fmt.Errorf("resolve-turn: encoding request: %w", err)
	}
	reqCtx, cancel := context.WithTimeout(ctx, resolveTurnTimeout)
	defer cancel()

	endpoint := strings.TrimSuffix(c.Config.Host, "/") + resolveTurnPath
	req, err := http.NewRequestWithContext(reqCtx, http.MethodPost, endpoint, bytes.NewReader(body))
	if err != nil {
		return nil, fmt.Errorf("resolve-turn: building request: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")

	resp, err := httpClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("resolve-turn: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()

	payload, err := io.ReadAll(io.LimitReader(resp.Body, maxResolveTurnBytes+1))
	if err != nil {
		return nil, fmt.Errorf("resolve-turn: reading response: %w", err)
	}
	if len(payload) > maxResolveTurnBytes {
		return nil, fmt.Errorf("resolve-turn: response exceeds %d bytes", maxResolveTurnBytes)
	}
	switch resp.StatusCode {
	case http.StatusNotFound:
		if msg := resolveTurnErrorMessage(payload); msg != "" {
			return nil, fmt.Errorf("%w: %s", ErrAgentsUnavailable, msg)
		}
		return nil, ErrAgentsUnavailable
	case http.StatusForbidden:
		if msg := resolveTurnErrorMessage(payload); msg != "" {
			return nil, fmt.Errorf("%w: %s", ErrTurnForbidden, msg)
		}
		return nil, ErrTurnForbidden
	}
	if resp.StatusCode/100 != 2 {
		if msg := resolveTurnErrorMessage(payload); msg != "" {
			return nil, fmt.Errorf("resolve-turn: HTTP %d: %s", resp.StatusCode, msg)
		}
		return nil, fmt.Errorf("resolve-turn: HTTP %d", resp.StatusCode)
	}
	var res ResolvedTurn
	if err := json.Unmarshal(payload, &res); err != nil {
		return nil, fmt.Errorf("resolve-turn: decoding response: %w", err)
	}
	if isHumanActor(res.Actor) {
		if dir, err := c.Directory(); err == nil {
			if member, err := dir.Lookup(ctx, res.Actor); err == nil && member != nil {
				username := member.RBACIdentity
				if username == "" {
					username = res.Actor
				}
				res.ActorIdentity = &CallerIdentity{
					Username:      username,
					Email:         member.Email,
					UserID:        member.UserID,
					DisplayName:   member.DisplayName,
					WorkspaceRole: member.Role,
				}
			}
		}
	}
	return &res, nil
}

func isHumanActor(actor string) bool {
	actor = strings.TrimSpace(actor)
	return actor != "" && actor != "system" && !strings.HasPrefix(actor, "system:")
}

func resolveTurnErrorMessage(payload []byte) string {
	if len(bytes.TrimSpace(payload)) == 0 {
		return ""
	}
	var status metav1.Status
	if err := json.Unmarshal(payload, &status); err == nil && status.Message != "" {
		return status.Message
	}
	var errBody struct {
		Error json.RawMessage `json:"error"`
	}
	if err := json.Unmarshal(payload, &errBody); err == nil && len(errBody.Error) > 0 {
		var msg string
		if json.Unmarshal(errBody.Error, &msg) == nil && msg != "" {
			return msg
		}
		var nested struct {
			Message string `json:"message"`
		}
		if json.Unmarshal(errBody.Error, &nested) == nil && nested.Message != "" {
			return nested.Message
		}
	}
	return ""
}
