// Copyright 2026 The Railgrid Authors.
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy at http://www.apache.org/licenses/LICENSE-2.0

package actions

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/dynamic"

	api "github.com/railgrid/railgrid/pkg/addons/code/apis/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/code/backend"
	"github.com/railgrid/railgrid/pkg/addons/code/utils/tenant"
	"github.com/railgrid/railgrid/pkg/addons/sdk/virtualworkspace"
)

// ConnectionInput is in the input of every connection-bound action. The UID pins
// what the caller saw to what this provider reads with its own identity: a
// Connection deleted and recreated under the same name between the two reads
// is a different credential, and the action must fail rather than serve it.
type ConnectionInput struct {
	ConnectionUID string `json:"connectionUID"`
}

// RepositoryListInput is the input of repository-list. Continue is the
// metadata.continue of the page before, empty for the first.
type RepositoryListInput struct {
	ConnectionInput
	Continue string `json:"continue,omitempty"`
}

// RegistryTokenOutput is what mint-registry-token returns. It is a pull
// credential and its metadata — never the Connection's own credential, and
// never anything about the Secret it came from.
type RegistryTokenOutput struct {
	// Registry is the OCI host to authenticate to.
	Registry string `json:"registry"`
	// Username accompanies the token in a docker config.
	Username string `json:"username"`
	// Token is the pull credential.
	Token string `json:"token"`
	// ExpiresAt is RFC 3339, or absent when the credential does not expire
	// on its own.
	ExpiresAt string `json:"expiresAt,omitempty"`
	// Scoped reports whether the token was issued with pull-only
	// permissions. A consumer that needs a genuinely least-privilege pull
	// secret can refuse to store an unscoped one.
	Scoped bool `json:"scoped"`
}

// runConnection is the executor for connection-bound actions, after the gate
// has passed and the body has been decoded. provider acts as this provider in
// the request's cluster; visible is the provider's read of the Connection.
func (s *Server) runConnection(ctx context.Context, provider dynamic.Interface, req virtualworkspace.Request, visible *unstructured.Unstructured, raw json.RawMessage) (any, *Error) {
	// Only repository-list takes a continue: to another verb it is unknown.
	var in RepositoryListInput
	var err error
	if req.Verb == RepositoryList {
		err = decodeStrict(raw, &in)
	} else {
		err = decodeStrict(raw, &in.ConnectionInput)
	}
	if err != nil {
		return nil, wireError("invalid_action_input")
	}
	conn, data, err := s.resolveConnection(ctx, provider, visible, in.ConnectionInput)
	if err != nil {
		return nil, wireError("action_forbidden")
	}
	switch req.Verb {
	case RepositoryList:
		implementation, ok := s.Backends.Get(string(conn.Spec.Provider))
		if !ok {
			return nil, wireError("unsupported_provider")
		}
		lister, ok := implementation.(backend.RepositoryLister)
		if !ok {
			return nil, wireError("unsupported_action")
		}
		credential, err := s.Credentials.Resolve(ctx, conn, data)
		if err != nil {
			return nil, wireError("credential_unavailable")
		}
		list, err := lister.ListRepositories(ctx, conn, credential, in.Continue)
		if err != nil {
			var limited *backend.RateLimitError
			return nil, wireErrorRetryable("repositories_unavailable", errors.As(err, &limited))
		}
		return list, nil
	case MintRegistryToken:
		token, err := s.Credentials.MintRegistryToken(ctx, conn, conn.Status.Login, data)
		if err != nil {
			return nil, wireError("registry_token_unavailable")
		}
		out := RegistryTokenOutput{Registry: token.Registry, Username: token.Username, Token: token.Token, Scoped: token.Scoped}
		if !token.ExpiresAt.IsZero() {
			out.ExpiresAt = token.ExpiresAt.UTC().Format(time.RFC3339)
		}
		return out, nil
	default:
		return nil, wireError("unsupported_action")
	}
}

// resolveConnection pins the caller's input against the provider's read of
// the Connection, then opens the credential Secret as the provider. The caller
// never reads that Secret: it holds the credential the action exists to avoid
// handing out. The UID is what the caller saw; a Connection deleted and
// recreated under the same name since is a different credential, and the
// action fails rather than serving it.
func (s *Server) resolveConnection(ctx context.Context, provider dynamic.Interface, visible *unstructured.Unstructured, in ConnectionInput) (*api.Connection, map[string][]byte, error) {
	fail := func() (*api.Connection, map[string][]byte, error) {
		return nil, nil, errors.New("connection action denied")
	}
	if provider == nil || visible == nil || in.ConnectionUID == "" || string(visible.GetUID()) != in.ConnectionUID || visible.GetDeletionTimestamp() != nil {
		return fail()
	}
	var conn api.Connection
	if runtime.DefaultUnstructuredConverter.FromUnstructured(visible.Object, &conn) != nil {
		return fail()
	}
	ns := conn.Spec.SecretRef.Namespace
	if ns == "" {
		ns = tenant.DefaultCredentialsNamespace()
	}
	data, err := tenant.LoadSecretData(ctx, provider, ns, conn.Spec.SecretRef.Name)
	if err != nil {
		return fail()
	}
	return &conn, data, nil
}

// decodeStrict reads an action's own input the way the envelope around it is
// read: an unknown member is a caller bug and is refused, not ignored.
func decodeStrict(raw json.RawMessage, out any) error {
	if len(raw) == 0 || string(raw) == "null" {
		return nil
	}
	decoder := json.NewDecoder(strings.NewReader(string(raw)))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(out); err != nil {
		return err
	}
	if err := decoder.Decode(new(any)); err == nil {
		return errors.New("unexpected trailing action input")
	}
	return nil
}
