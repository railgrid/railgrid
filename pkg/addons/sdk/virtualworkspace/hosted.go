// Copyright 2026 The Railgrid Authors.
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
//     http://www.apache.org/licenses/LICENSE-2.0

package virtualworkspace

import (
	"context"
	"net/http"

	"github.com/kcp-dev/virtual-workspace-framework/pkg/authorization"
	"github.com/kcp-dev/virtual-workspace-framework/pkg/rootapiserver"
	"k8s.io/apiserver/pkg/authentication/authenticator"
	"k8s.io/apiserver/pkg/authorization/authorizer"
)

// A server can host add-ons next to virtual workspaces of its own: the hub,
// which mounts each add-on it runs at /services/<name>. The two kinds of
// request trust different things. An add-on's request is one kcp forwards: it
// believes the X-Remote-* headers kcp names the caller in, on a connection
// with kcp's client certificate, and it lets no group through without asking
// kcp, since those headers carry the groups. The host's own requests are
// whatever the host decides. A request is the add-on's when the framework
// resolved it to a Workspaces (IsWorkspacesRequest), which happens before
// authentication; nothing about a request decides it but its path.

// HostedAuthentication authenticates a request resolved to an add-on's
// Workspaces the way an add-on's own server does, and any other with own.
// clientCAFile and clientNames are Options.ClientCAFile and
// Options.ClientNames; without a CA nothing kcp forwards is believed.
func HostedAuthentication(own authenticator.Request, clientCAFile string, clientNames []string) (authenticator.Request, error) {
	kcp, err := newVoucher(clientCAFile, clientNames)
	if err != nil {
		return nil, err
	}
	addons := requestAuthenticator(kcp)
	return authenticator.RequestFunc(func(r *http.Request) (*authenticator.Response, bool, error) {
		if IsWorkspacesRequest(r.Context()) {
			return addons.AuthenticateRequest(r)
		}
		clearRemoteAuthHeaders(r.Header)
		return own.AuthenticateRequest(r)
	}), nil
}

// HostedAuthorization decides a request resolved to an add-on's Workspaces
// by the add-on alone, with no group allowed through and no impersonation,
// as on an add-on's own server, and any other with own. registered is the
// server's virtual workspaces.
func HostedAuthorization(own authorizer.Authorizer, registered func() []rootapiserver.NamedVirtualWorkspace) authorizer.Authorizer {
	addons := RefuseImpersonation(authorization.NewVirtualWorkspaceAuthorizer(registered))
	return authorizer.AuthorizerFunc(func(ctx context.Context, a authorizer.Attributes) (authorizer.Decision, string, error) {
		if IsWorkspacesRequest(ctx) {
			return addons.Authorize(ctx, a)
		}
		return own.Authorize(ctx, a)
	})
}
