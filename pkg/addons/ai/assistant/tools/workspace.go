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

package tools

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/textproto"
	"strings"
	"time"

	"golang.org/x/net/http/httpguts"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"

	aiv1alpha1 "github.com/railgrid/railgrid/pkg/addons/ai/apis/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/ai/resolve"
)

// Authorizer answers whether the owner's identity may "use" an object of the
// ai add-on. workloadidentity.Identities satisfies it.
type Authorizer interface {
	CanUse(ctx context.Context, cluster string, owner client.Object, resource schema.GroupResource, name string) (bool, error)
}

// ErrNotPermitted is a Model or ToolConnection the owner's identity may not
// use.
var ErrNotPermitted = errors.New("not permitted")

// The resources a turn uses by name, as the Authorizer is asked about them.
var (
	Models          = schema.GroupResource{Group: aiv1alpha1.GroupName, Resource: "models"}
	ToolConnections = schema.GroupResource{Group: aiv1alpha1.GroupName, Resource: "toolconnections"}
)

// Workspace is the owner's workspace as one turn sees it: read as the add-on,
// with every Model and ToolConnection checked against what the owner's
// identity may use. The add-on that runs the turn builds it.
type Workspace struct {
	Cluster string
	// Owner is the Agent or Project whose identity the turn runs as.
	Owner client.Object
	// Reader reads the workspace as the add-on. It needs the ai.railgrid.ai
	// kinds and core/v1 in its scheme.
	Reader     client.Reader
	Authorizer Authorizer
}

// Use fails with ErrNotPermitted unless the owner's identity may use name.
func (w Workspace) Use(ctx context.Context, resource schema.GroupResource, name string) error {
	if w.Authorizer == nil || w.Owner == nil {
		return fmt.Errorf("%s %q: no identity to check: %w", resource, name, ErrNotPermitted)
	}
	ok, err := w.Authorizer.CanUse(ctx, w.Cluster, w.Owner, resource, name)
	if err != nil {
		return fmt.Errorf("checking use of %s %q: %w", resource, name, err)
	}
	if !ok {
		return fmt.Errorf("%q may not use %s %q; grant its ServiceAccount the use verb on it: %w",
			w.Owner.GetName(), resource, name, ErrNotPermitted)
	}
	return nil
}

// Model resolves a Model the owner may use.
func (w Workspace) Model(ctx context.Context, name string) (resolve.Settings, error) {
	if err := w.Use(ctx, Models, name); err != nil {
		return resolve.Settings{}, err
	}
	return resolve.Model(ctx, w.Reader, name)
}

// ResolvedConnection holds a permitted ToolConnection together with its
// resolved bearer/OAuth access token and custom HTTP headers.
type ResolvedConnection struct {
	Conn    *aiv1alpha1.ToolConnection
	Token   string
	Headers http.Header
}

// ResolveConnection resolves a ToolConnection of type want the owner may use,
// extracting its bearer/OAuth token (scoped to actor when OAuth uses per-user
// credentials) and any custom plain or Secret-backed HTTP headers.
func (w Workspace) ResolveConnection(ctx context.Context, name string, want aiv1alpha1.ToolConnectionType, actor string) (ResolvedConnection, error) {
	if err := w.Use(ctx, ToolConnections, name); err != nil {
		return ResolvedConnection{}, err
	}
	var conn aiv1alpha1.ToolConnection
	if err := w.Reader.Get(ctx, types.NamespacedName{Name: name}, &conn); err != nil {
		if apierrors.IsNotFound(err) {
			return ResolvedConnection{}, fmt.Errorf("tool connection %q: %w", name, resolve.ErrNotFound)
		}
		return ResolvedConnection{}, fmt.Errorf("reading tool connection %q: %w", name, err)
	}
	if conn.Spec.Type != want {
		return ResolvedConnection{}, fmt.Errorf("tool connection %q is of type %s, not %s", name, conn.Spec.Type, want)
	}

	var mainSecret *corev1.Secret
	loadMainSecret := func() (*corev1.Secret, error) {
		if mainSecret != nil {
			return mainSecret, nil
		}
		if conn.Spec.SecretRef == nil || strings.TrimSpace(conn.Spec.SecretRef.Name) == "" {
			return nil, fmt.Errorf("tool connection %q requires spec.secretRef", name)
		}
		var sec corev1.Secret
		key := types.NamespacedName{Namespace: aiv1alpha1.SecretNamespace, Name: conn.Spec.SecretRef.Name}
		if err := w.Reader.Get(ctx, key, &sec); err != nil {
			return nil, fmt.Errorf("tool connection %q: secret %q: %w", name, key.Name, err)
		}
		if sec.Labels[aiv1alpha1.OwnerLabel] != aiv1alpha1.Owner {
			return nil, fmt.Errorf("tool connection %q: secret %q is not owned by the ai add-on", name, sec.Name)
		}
		if sec.Labels[aiv1alpha1.LabelOAuthScope] == string(aiv1alpha1.ToolConnectionOAuthScopeUser) {
			return nil, fmt.Errorf("tool connection %q: per-user OAuth secret %q cannot be referenced via spec.secretRef", name, sec.Name)
		}
		if aiv1alpha1.SecretOwnedByOtherResource(&sec, conn.Name, conn.UID) {
			return nil, fmt.Errorf("tool connection %q: secret %q is owned by another resource", name, sec.Name)
		}
		mainSecret = &sec
		return mainSecret, nil
	}

	var headers http.Header
	if len(conn.Spec.Headers) > 0 {
		headers = make(http.Header, len(conn.Spec.Headers))
		for _, h := range conn.Spec.Headers {
			if aiv1alpha1.IsForbiddenHeaderForConnection(h.Name, conn.Spec.Type, conn.Spec.Auth.Mode) {
				return ResolvedConnection{}, fmt.Errorf("tool connection %q: forbidden header %q", name, h.Name)
			}
			canon := textproto.CanonicalMIMEHeaderKey(strings.TrimSpace(h.Name))
			if len(headers.Values(canon)) > 0 {
				return ResolvedConnection{}, fmt.Errorf("tool connection %q: duplicate header %q", name, h.Name)
			}
			val := strings.TrimSpace(h.Value)
			if h.SecretKey != "" {
				sec, err := loadMainSecret()
				if err != nil {
					return ResolvedConnection{}, err
				}
				val = strings.TrimSpace(string(sec.Data[h.SecretKey]))
				if val == "" {
					return ResolvedConnection{}, fmt.Errorf("tool connection %q: secret %q has no %q entry for header %q", name, sec.Name, h.SecretKey, h.Name)
				}
			}
			if val == "" {
				return ResolvedConnection{}, fmt.Errorf("tool connection %q: header %q is empty", name, h.Name)
			}
			if !httpguts.ValidHeaderFieldValue(val) {
				return ResolvedConnection{}, fmt.Errorf("tool connection %q: header %q contains invalid characters", name, h.Name)
			}
			headers.Set(canon, val)
		}
	}

	var token string
	switch conn.Spec.Auth.Mode {
	case aiv1alpha1.ToolConnectionAuthNone:
		// No bearer token.
	case aiv1alpha1.ToolConnectionAuthBearer:
		sec, err := loadMainSecret()
		if err != nil {
			return ResolvedConnection{}, err
		}
		key := conn.Spec.BearerSecretKey()
		token = strings.TrimSpace(string(sec.Data[key]))
		if token == "" {
			return ResolvedConnection{}, fmt.Errorf("tool connection %q: secret %q has no %q entry", name, sec.Name, key)
		}
	case aiv1alpha1.ToolConnectionAuthOAuth:
		if conn.Spec.Auth.OAuth == nil {
			return ResolvedConnection{}, fmt.Errorf("tool connection %q has invalid OAuth configuration", name)
		}
		var sec *corev1.Secret
		if conn.Spec.IsUserScopedOAuth() {
			cleanActor := strings.TrimSpace(actor)
			if cleanActor == "" || cleanActor == "system" {
				return ResolvedConnection{}, fmt.Errorf("tool connection %q uses per-user OAuth and requires an interactive signed-in user", name)
			}
			secName := aiv1alpha1.UserOAuthSecretName(name, cleanActor)
			var userSec corev1.Secret
			err := w.Reader.Get(ctx, types.NamespacedName{Namespace: aiv1alpha1.SecretNamespace, Name: secName}, &userSec)
			if apierrors.IsNotFound(err) {
				return ResolvedConnection{}, fmt.Errorf("tool connection %q needs your OAuth sign-in — open AI → Tool connections → %s to connect your account", name, name)
			}
			if err != nil {
				return ResolvedConnection{}, fmt.Errorf("tool connection %q: reading user OAuth secret %q: %w", name, secName, err)
			}
			if userSec.Labels[aiv1alpha1.OwnerLabel] != aiv1alpha1.Owner ||
				userSec.Labels[aiv1alpha1.LabelOAuthScope] != string(aiv1alpha1.ToolConnectionOAuthScopeUser) ||
				aiv1alpha1.SecretToolConnectionName(&userSec) != name ||
				strings.TrimSpace(userSec.Annotations[aiv1alpha1.AnnotationOAuthActor]) != cleanActor {
				return ResolvedConnection{}, fmt.Errorf("tool connection %q: user OAuth secret %q ownership mismatch", name, secName)
			}
			sec = &userSec
		} else {
			var err error
			sec, err = loadMainSecret()
			if err != nil {
				return ResolvedConnection{}, err
			}
		}
		if refreshErr := strings.TrimSpace(sec.Annotations[aiv1alpha1.AnnotationOAuthRefreshError]); refreshErr != "" {
			return ResolvedConnection{}, fmt.Errorf("OAuth session for tool connection %q failed to refresh (%s) — reconnect in AI → Tool connections", name, refreshErr)
		}
		token = strings.TrimSpace(string(sec.Data[aiv1alpha1.SecretKeyToken]))
		if token == "" {
			return ResolvedConnection{}, fmt.Errorf("tool connection %q has no OAuth access token — authorize it in AI → Tool connections", name)
		}
		if expRaw := strings.TrimSpace(string(sec.Data[aiv1alpha1.SecretKeyExpiry])); expRaw != "" {
			if exp, perr := time.Parse(time.RFC3339, expRaw); perr == nil {
				now := time.Now().UTC()
				if strings.TrimSpace(string(sec.Data[aiv1alpha1.SecretKeyRefreshToken])) == "" {
					if !exp.After(now) {
						return ResolvedConnection{}, fmt.Errorf("OAuth access token for tool connection %q expired — reconnect in AI → Tool connections", name)
					}
				} else if !exp.Add(5 * time.Second).After(now) {
					return ResolvedConnection{}, fmt.Errorf("OAuth access token for tool connection %q expired while background refresh is pending — retry shortly or reconnect in AI → Tool connections", name)
				}
			}
		}
	default:
		return ResolvedConnection{}, fmt.Errorf("tool connection %q has unknown auth mode %q", name, conn.Spec.Auth.Mode)
	}

	return ResolvedConnection{Conn: &conn, Token: token, Headers: headers}, nil
}
