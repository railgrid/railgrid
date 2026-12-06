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

// Package builder assembles kcp virtual workspaces out of plain HTTP
// handlers, for the parts of the platform that are not Kubernetes resources.
package builder

import (
	"context"
	"net/http"
	"strings"

	"github.com/kcp-dev/virtual-workspace-framework/framework"
	"github.com/kcp-dev/virtual-workspace-framework/pkg/handler"
	"github.com/kcp-dev/virtual-workspace-framework/pkg/rootapiserver"
	"k8s.io/apiserver/pkg/authentication/user"
	"k8s.io/apiserver/pkg/authorization/authorizer"
	genericapiserver "k8s.io/apiserver/pkg/server"
)

// Handler returns a virtual workspace named name that serves h for every
// request under pathPrefix. The path is handed to h unchanged, so h routes on
// the same absolute paths clients use. authz decides who may reach it at all.
func Handler(name, pathPrefix string, h http.Handler, authz authorizer.Authorizer) rootapiserver.NamedVirtualWorkspace {
	return rootapiserver.NamedVirtualWorkspace{
		Name:     name,
		Patterns: []string{pathPrefix},
		VirtualWorkspace: &handler.VirtualWorkspace{
			RootPathResolver: framework.RootPathResolverFunc(func(ctx context.Context, match framework.PathMatch) (bool, string, context.Context) {
				if !HasPathPrefix(match.Path, pathPrefix) {
					return false, "", ctx
				}
				return true, "", ctx
			}),
			Authorizer:   authz,
			ReadyChecker: framework.ReadyFunc(func() error { return nil }),
			HandlerFactory: func(genericapiserver.CompletedConfig) (http.Handler, error) {
				return h, nil
			},
		},
	}
}

// HasPathPrefix reports whether urlPath is pathPrefix itself or below it.
func HasPathPrefix(urlPath, pathPrefix string) bool {
	return urlPath == pathPrefix || strings.HasPrefix(urlPath, pathPrefix+"/")
}

// AllowAll admits every caller, signed in or not. For virtual workspaces that
// must work before anyone has a credential.
var AllowAll = authorizer.AuthorizerFunc(func(context.Context, authorizer.Attributes) (authorizer.Decision, string, error) {
	return authorizer.DecisionAllow, "", nil
})

// RequireAuthenticated admits only callers kcp has authenticated.
var RequireAuthenticated = authorizer.AuthorizerFunc(func(_ context.Context, a authorizer.Attributes) (authorizer.Decision, string, error) {
	if u := a.GetUser(); u != nil {
		for _, group := range u.GetGroups() {
			if group == user.AllAuthenticated {
				return authorizer.DecisionAllow, "", nil
			}
		}
	}
	return authorizer.DecisionDeny, "sign in first", nil
})
