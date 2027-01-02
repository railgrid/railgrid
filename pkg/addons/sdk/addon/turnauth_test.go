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
	"crypto/ed25519"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
	"time"

	authenticationv1 "k8s.io/api/authentication/v1"
	authorizationv1 "k8s.io/api/authorization/v1"
	"k8s.io/apiserver/pkg/authentication/user"

	"github.com/railgrid/railgrid/pkg/addons/sdk/install"
	"github.com/railgrid/railgrid/pkg/addons/sdk/turnauth"
	"github.com/railgrid/railgrid/pkg/addons/sdk/virtualworkspace"
	"github.com/railgrid/railgrid/pkg/addons/sdk/workspaces"
)

type mapReviews struct {
	allow func(user string, groups []string, attrs authorizationv1.ResourceAttributes) bool
	err   error
}

func (m mapReviews) TokenReview(context.Context, string, *authenticationv1.TokenReview) error {
	return nil
}

func (m mapReviews) SubjectAccessReview(_ context.Context, _ string, rev *authorizationv1.SubjectAccessReview) error {
	if m.err != nil {
		return m.err
	}
	var attrs authorizationv1.ResourceAttributes
	if rev.Spec.ResourceAttributes != nil {
		attrs = *rev.Spec.ResourceAttributes
	}
	rev.Status.Allowed = m.allow(rev.Spec.User, rev.Spec.Groups, attrs)
	return nil
}

func TestCallAllowedIntersectionAndAllowedAs(t *testing.T) {
	reviews := virtualworkspace.NewReviewer(mapReviews{
		allow: func(who string, groups []string, attrs authorizationv1.ResourceAttributes) bool {
			if who == "sa-agent" && attrs.Resource == "docs" && attrs.Verb == "get" {
				return true
			}
			if who == "railgrid:alice" && slices.Contains(groups, "team:eng") && attrs.Resource == "docs" && attrs.Verb == "get" {
				return true
			}
			return false
		},
	})

	call := Call{
		Request:  virtualworkspace.Request{Cluster: "c1", Group: "example.ai", Version: "v1alpha1"},
		Caller:   &user.DefaultInfo{Name: "sa-agent"},
		reviewer: reviews,
		Actor: &turnauth.Actor{
			Mode:       turnauth.ModeInteractive,
			User:       &user.DefaultInfo{Name: "railgrid:alice", Groups: []string{"team:eng"}},
			Visibility: turnauth.VisibilityPrivate,
			TurnID:     "t1",
		},
	}
	attrs := authorizationv1.ResourceAttributes{Group: "example.ai", Resource: "docs", Verb: "get"}
	if ok, err := call.Allowed(t.Context(), attrs); err != nil || !ok {
		t.Fatalf("both allowed: ok=%v err=%v", ok, err)
	}

	// Bob denied -> Allowed denies even though Caller (SA) is allowed.
	call.Actor.User = &user.DefaultInfo{Name: "railgrid:bob"}
	if ok, err := call.Allowed(t.Context(), attrs); err != nil || ok {
		t.Fatalf("actor denied: ok=%v err=%v", ok, err)
	}
	if ok, err := call.AllowedCaller(t.Context(), attrs); err != nil || !ok {
		t.Fatalf("AllowedCaller should still allow SA: ok=%v err=%v", ok, err)
	}
	if ok, err := call.AllowedAs(t.Context(), &user.DefaultInfo{Name: "railgrid:alice", Groups: []string{"team:eng"}}, attrs); err != nil || !ok {
		t.Fatalf("AllowedAs alice: ok=%v err=%v", ok, err)
	}

	// Autonomous assertion checks Caller alone.
	call.Actor = &turnauth.Actor{Mode: turnauth.ModeAutonomous, TurnID: "t2"}
	if ok, err := call.Allowed(t.Context(), attrs); err != nil || !ok {
		t.Fatalf("autonomous allowed: ok=%v err=%v", ok, err)
	}

	// Malformed interactive actor with nil User fails closed.
	call.Actor = &turnauth.Actor{Mode: turnauth.ModeInteractive, User: nil, TurnID: "t3"}
	if ok, err := call.Allowed(t.Context(), attrs); err != nil || ok {
		t.Fatalf("nil actor user must fail closed: ok=%v err=%v", ok, err)
	}

	// Unknown mode with nil User fails closed.
	call.Actor = &turnauth.Actor{Mode: "unknown", User: nil, TurnID: "t4"}
	if ok, err := call.Allowed(t.Context(), attrs); err != nil || ok {
		t.Fatalf("unknown mode nil user must fail closed: ok=%v err=%v", ok, err)
	}

	// Caller denied -> Allowed returns false even if Actor is allowed.
	call.Caller = &user.DefaultInfo{Name: "denied-sa"}
	call.Actor = &turnauth.Actor{Mode: turnauth.ModeInteractive, User: &user.DefaultInfo{Name: "railgrid:alice", Groups: []string{"team:eng"}}}
	if ok, err := call.Allowed(t.Context(), attrs); err != nil || ok {
		t.Fatalf("caller denied must return false: ok=%v err=%v", ok, err)
	}

	// Whitespace-only or nil who in AllowedAs fails closed.
	if ok, err := call.AllowedAs(t.Context(), nil, attrs); err != nil || ok {
		t.Fatalf("nil who: ok=%v err=%v", ok, err)
	}
	if ok, err := call.AllowedAs(t.Context(), &user.DefaultInfo{Name: "   "}, attrs); err != nil || ok {
		t.Fatalf("whitespace who: ok=%v err=%v", ok, err)
	}

	// Reviewer error propagates.
	reviewErr := errors.New("sar failed")
	errCall := Call{
		Request:  virtualworkspace.Request{Cluster: "c1", Group: "example.ai", Version: "v1alpha1"},
		Caller:   &user.DefaultInfo{Name: "sa-agent"},
		reviewer: virtualworkspace.NewReviewer(mapReviews{err: reviewErr}),
		Actor:    &turnauth.Actor{Mode: turnauth.ModeInteractive, User: &user.DefaultInfo{Name: "railgrid:alice"}},
	}
	if _, err := errCall.Allowed(t.Context(), attrs); !errors.Is(err, reviewErr) {
		t.Fatalf("expected reviewer error, got %v", err)
	}
	if _, err := (Call{Caller: &user.DefaultInfo{Name: "sa-agent"}}).AllowedAs(t.Context(), &user.DefaultInfo{Name: "alice"}, attrs); !errors.Is(err, ErrNoReviewer) {
		t.Fatalf("expected ErrNoReviewer, got %v", err)
	}
}

func TestHandlerFailsClosedOnBadTurnAssertion(t *testing.T) {
	priv := ed25519.NewKeyFromSeed(bytes.Repeat([]byte{5}, ed25519.SeedSize))
	pub := priv.Public().(ed25519.PublicKey)
	verifier := turnauth.NewStaticVerifier(pub)
	now := time.Now()
	signFor := func(aud, cluster, sub string) string {
		t.Helper()
		tok, err := turnauth.Sign(priv, turnauth.Claims{
			Audience:          aud,
			Subject:           sub,
			Cluster:           cluster,
			TurnID:            "t1",
			Mode:              turnauth.ModeInteractive,
			ActUser:           "railgrid:alice",
			SessionVisibility: turnauth.VisibilityPrivate,
		}, now)
		if err != nil {
			t.Fatal(err)
		}
		return tok
	}

	makeReq := func(tok string) *http.Request {
		req := httptest.NewRequest(http.MethodGet, "/clusters/c1/apis/test.railgrid.ai/v1alpha1/ping", nil)
		if tok != "" {
			req.Header.Set(turnauth.HeaderTurnAssertion, tok)
		}
		ctx := virtualworkspace.WithRequest(req.Context(), virtualworkspace.Request{
			Cluster: "c1", Group: "test.railgrid.ai", Version: "v1alpha1", Resource: "ping",
		})
		ctx = virtualworkspace.WithCaller(ctx, &user.DefaultInfo{Name: "system:serviceaccount:default:agent-helper-0123456789"})
		return req.WithContext(ctx)
	}

	t.Run("no verifier configured", func(t *testing.T) {
		a := Addon{
			Name:    "test",
			Group:   "test.railgrid.ai",
			Version: "v1alpha1",
			Endpoints: []Endpoint{{
				Name:   "ping",
				Handle: func(w http.ResponseWriter, _ *http.Request, _ Call) { w.WriteHeader(http.StatusOK) },
			}},
		}
		h := a.handlerWithBase(nil, nil, nil)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, makeReq(signFor("test.railgrid.ai", "c1", "system:serviceaccount:default:agent-helper-0123456789")))
		if rec.Code != http.StatusForbidden {
			t.Fatalf("status = %d, want 403 (body=%s)", rec.Code, rec.Body.String())
		}
	})

	a := Addon{
		Name:         "test",
		Group:        "test.railgrid.ai",
		Version:      "v1alpha1",
		TurnVerifier: verifier,
		Endpoints: []Endpoint{{
			Name:   "ping",
			Handle: func(w http.ResponseWriter, _ *http.Request, _ Call) { w.WriteHeader(http.StatusOK) },
		}},
	}
	h := a.handlerWithBase(nil, nil, nil)

	cases := map[string]string{
		"malformed jwt":    "not-a-valid-jwt",
		"subject mismatch": signFor("test.railgrid.ai", "c1", "system:serviceaccount:default:other"),
		"aud mismatch":     signFor("other.railgrid.ai", "c1", "system:serviceaccount:default:agent-helper-0123456789"),
		"cluster mismatch": signFor("test.railgrid.ai", "c2", "system:serviceaccount:default:agent-helper-0123456789"),
	}
	for name, tok := range cases {
		t.Run(name, func(t *testing.T) {
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, makeReq(tok))
			if rec.Code != http.StatusForbidden {
				t.Fatalf("status = %d, want 403 (body=%s)", rec.Code, rec.Body.String())
			}
		})
	}

	t.Run("multiple headers rejected", func(t *testing.T) {
		req := makeReq("")
		req.Header.Add(turnauth.HeaderTurnAssertion, "")
		req.Header.Add(turnauth.HeaderTurnAssertion, signFor("test.railgrid.ai", "c1", "system:serviceaccount:default:agent-helper-0123456789"))
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusForbidden {
			t.Fatalf("status = %d, want 403 (body=%s)", rec.Code, rec.Body.String())
		}
	})

	t.Run("blank single header rejected", func(t *testing.T) {
		req := makeReq("")
		req.Header.Add(turnauth.HeaderTurnAssertion, "   ")
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusForbidden {
			t.Fatalf("status = %d, want 403 (body=%s)", rec.Code, rec.Body.String())
		}
	})

	t.Run("nil caller returns 401", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "/clusters/c1/apis/test.railgrid.ai/v1alpha1/ping", nil)
		ctx := virtualworkspace.WithRequest(req.Context(), virtualworkspace.Request{
			Cluster: "c1", Group: "test.railgrid.ai", Version: "v1alpha1", Resource: "ping",
		})
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req.WithContext(ctx))
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("status = %d, want 401 (body=%s)", rec.Code, rec.Body.String())
		}
	})

	t.Run("keys unavailable returns 503 with Retry-After", func(t *testing.T) {
		downSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			http.Error(w, "down", http.StatusServiceUnavailable)
		}))
		defer downSrv.Close()
		downAddon := Addon{
			Name:         "test",
			Group:        "test.railgrid.ai",
			Version:      "v1alpha1",
			TurnVerifier: turnauth.NewVerifierWithURL(downSrv.URL, downSrv.Client()),
			Endpoints: []Endpoint{{
				Name:   "ping",
				Handle: func(w http.ResponseWriter, _ *http.Request, _ Call) { w.WriteHeader(http.StatusOK) },
			}},
		}
		rec := httptest.NewRecorder()
		downAddon.handlerWithBase(nil, nil, nil).ServeHTTP(rec, makeReq(signFor("test.railgrid.ai", "c1", "system:serviceaccount:default:agent-helper-0123456789")))
		if rec.Code != http.StatusServiceUnavailable || rec.Header().Get("Retry-After") != "5" {
			t.Fatalf("status=%d retry-after=%q body=%s", rec.Code, rec.Header().Get("Retry-After"), rec.Body.String())
		}
	})
}

func TestHandlerAgentMCPGateAndActorAuthorization(t *testing.T) {
	priv := ed25519.NewKeyFromSeed(bytes.Repeat([]byte{9}, ed25519.SeedSize))
	pub := priv.Public().(ed25519.PublicKey)
	verifier := turnauth.NewStaticVerifier(pub)
	clients := workspaces.NewDynamic(engaged{})
	const agentSA = "system:serviceaccount:default:agent-helper-0123456789"
	const tokenSA = "system:serviceaccount:default:my-workspace-token"
	now := time.Now()
	validTok, err := turnauth.Sign(priv, turnauth.Claims{
		Audience: "test.railgrid.ai", Subject: agentSA, Cluster: "c1", TurnID: "t1",
		Mode: turnauth.ModeInteractive, ActUser: "railgrid:alice", ActGroups: []string{"system:authenticated", "team:eng"},
		SessionVisibility: turnauth.VisibilityPrivate,
	}, now)
	if err != nil {
		t.Fatal(err)
	}

	// Happy path through handlerWithBase with valid assertion and missing assertion passthrough.
	var gotEndpointActor *turnauth.Actor
	epAddon := Addon{
		Name:         "test",
		Group:        "test.railgrid.ai",
		Version:      "v1alpha1",
		TurnVerifier: verifier,
		Endpoints: []Endpoint{{
			Name: "ping",
			Handle: func(w http.ResponseWriter, _ *http.Request, c Call) {
				gotEndpointActor = c.Actor
				w.WriteHeader(http.StatusOK)
			},
		}},
	}
	epReviewer := virtualworkspace.NewReviewer(mapReviews{
		allow: func(who string, groups []string, attrs authorizationv1.ResourceAttributes) bool {
			return who == "railgrid:alice" && slices.Contains(groups, "team:eng") && attrs.Resource == "ping"
		},
	})
	epHandler := epAddon.handlerWithBase(clients, epReviewer, nil)
	epReq := httptest.NewRequest(http.MethodGet, "/clusters/c1/apis/test.railgrid.ai/v1alpha1/ping", nil)
	epReq.Header.Set(turnauth.HeaderTurnAssertion, validTok)
	epCtx := virtualworkspace.WithRequest(epReq.Context(), virtualworkspace.Request{
		Cluster: "c1", Group: "test.railgrid.ai", Version: "v1alpha1", Resource: "ping", KubeVerb: "get",
	})
	epCtx = virtualworkspace.WithCaller(epCtx, &user.DefaultInfo{Name: agentSA})
	epRec := httptest.NewRecorder()
	epHandler.ServeHTTP(epRec, epReq.WithContext(epCtx))
	if epRec.Code != http.StatusOK {
		t.Fatalf("endpoint happy path: status=%d body=%s", epRec.Code, epRec.Body.String())
	}
	if gotEndpointActor == nil || gotEndpointActor.User == nil || gotEndpointActor.User.GetName() != "railgrid:alice" {
		t.Fatalf("expected verified actor in handler, got %+v", gotEndpointActor)
	}
	// Missing assertion passes through with nil Actor on non-MCP endpoint.
	gotEndpointActor = &turnauth.Actor{}
	noHdrReq := httptest.NewRequest(http.MethodGet, "/clusters/c1/apis/test.railgrid.ai/v1alpha1/ping", nil)
	noHdrReq = noHdrReq.WithContext(epCtx)
	noHdrRec := httptest.NewRecorder()
	epHandler.ServeHTTP(noHdrRec, noHdrReq)
	if noHdrRec.Code != http.StatusOK || gotEndpointActor != nil {
		t.Fatalf("missing header passthrough: status=%d actor=%+v", noHdrRec.Code, gotEndpointActor)
	}

	// Verify agent SA omitting header on /mcp fails closed with 403,
	// while Workspace Token SA is NOT rejected by the agent gate.
	mcpAddon := Addon{
		Name:         "test",
		Group:        "test.railgrid.ai",
		Version:      "v1alpha1",
		TurnVerifier: verifier,
		Tools: []Tool{{
			Name:   "ping",
			Handle: func(context.Context, Call, json.RawMessage) (any, error) { return "ok", nil },
		}},
	}
	mcpHandler := mcpAddon.handlerWithBase(clients, nil, nil)
	makeMCPReq := func(caller string) *http.Request {
		req := httptest.NewRequest(http.MethodPost, "/clusters/c1/apis/test.railgrid.ai/v1alpha1/"+install.MCPResource, nil)
		ctx := virtualworkspace.WithRequest(req.Context(), virtualworkspace.Request{
			Cluster: "c1", Group: "test.railgrid.ai", Version: "v1alpha1", Resource: install.MCPResource, KubeVerb: "create",
		})
		ctx = virtualworkspace.WithCaller(ctx, &user.DefaultInfo{Name: caller})
		return req.WithContext(ctx)
	}
	agentRec := httptest.NewRecorder()
	mcpHandler.ServeHTTP(agentRec, makeMCPReq(agentSA))
	if agentRec.Code != http.StatusForbidden {
		t.Fatalf("agent SA without assertion on mcp: status=%d, want 403 (body=%s)", agentRec.Code, agentRec.Body.String())
	}
	tokenRec := httptest.NewRecorder()
	mcpHandler.ServeHTTP(tokenRec, makeMCPReq(tokenSA))
	if tokenRec.Code == http.StatusForbidden {
		t.Fatalf("workspace token SA must not be blocked by agent gate: status=%d body=%s", tokenRec.Code, tokenRec.Body.String())
	}

	// Verb/Endpoint actor authorization via reviewer.
	var checked []authorizationv1.ResourceAttributes
	var gotActor *turnauth.Actor
	reviewer := virtualworkspace.NewReviewer(mapReviews{
		allow: func(who string, _ []string, attrs authorizationv1.ResourceAttributes) bool {
			checked = append(checked, attrs)
			return who == "railgrid:alice" && attrs.Resource == "docs"
		},
	})
	verbAddon := Addon{
		Name:         "test",
		Group:        "test.railgrid.ai",
		Version:      "v1alpha1",
		TurnVerifier: verifier,
		Verbs: []Verb{{
			Resource: "docs",
			Name:     "export",
			Handle: func(w http.ResponseWriter, _ *http.Request, c Call) {
				gotActor = c.Actor
				w.WriteHeader(http.StatusOK)
			},
		}},
	}
	makeVerbReq := func(tok, resource string) *http.Request {
		req := httptest.NewRequest(http.MethodPost, "/clusters/c1/apis/test.railgrid.ai/v1alpha1/"+resource+"/doc1/export", nil)
		if tok != "" {
			req.Header.Set(turnauth.HeaderTurnAssertion, tok)
		}
		ctx := virtualworkspace.WithRequest(req.Context(), virtualworkspace.Request{
			Cluster: "c1", Group: "test.railgrid.ai", Version: "v1alpha1",
			Resource: resource, Name: "doc1", Verb: "export", KubeVerb: "create",
		})
		ctx = virtualworkspace.WithCaller(ctx, &user.DefaultInfo{Name: agentSA})
		return req.WithContext(ctx)
	}
	deniedReviewer := virtualworkspace.NewReviewer(mapReviews{
		allow: func(string, []string, authorizationv1.ResourceAttributes) bool { return false },
	})
	deniedRec := httptest.NewRecorder()
	verbAddon.handlerWithBase(clients, deniedReviewer, nil).ServeHTTP(deniedRec, makeVerbReq(validTok, "docs"))
	if deniedRec.Code != http.StatusForbidden {
		t.Fatalf("denied actor on verb: status=%d, want 403", deniedRec.Code)
	}
	errReviewer := virtualworkspace.NewReviewer(mapReviews{err: errors.New("sar down")})
	errRec := httptest.NewRecorder()
	verbAddon.handlerWithBase(clients, errReviewer, nil).ServeHTTP(errRec, makeVerbReq(validTok, "docs"))
	if errRec.Code != http.StatusInternalServerError {
		t.Fatalf("reviewer error on verb: status=%d, want 500", errRec.Code)
	}
	okRec := httptest.NewRecorder()
	verbAddon.handlerWithBase(clients, reviewer, nil).ServeHTTP(okRec, makeVerbReq(validTok, "docs"))
	if okRec.Code != http.StatusOK || gotActor == nil || gotActor.User.GetName() != "railgrid:alice" {
		t.Fatalf("allowed actor on verb: status=%d actor=%+v", okRec.Code, gotActor)
	}
	if len(checked) != 2 || checked[0].Subresource != "export" || checked[1].Verb != "get" {
		t.Fatalf("expected subresource + parent get checks, got %+v", checked)
	}
}
