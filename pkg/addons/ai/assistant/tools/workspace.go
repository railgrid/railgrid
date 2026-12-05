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
	"strings"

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

// Connection is a ToolConnection of type want the owner may use, and its
// credential ("" when it names no Secret).
func (w Workspace) Connection(ctx context.Context, name string, want aiv1alpha1.ToolConnectionType) (*aiv1alpha1.ToolConnection, string, error) {
	if err := w.Use(ctx, ToolConnections, name); err != nil {
		return nil, "", err
	}
	var conn aiv1alpha1.ToolConnection
	if err := w.Reader.Get(ctx, types.NamespacedName{Name: name}, &conn); err != nil {
		if apierrors.IsNotFound(err) {
			return nil, "", fmt.Errorf("tool connection %q: %w", name, resolve.ErrNotFound)
		}
		return nil, "", fmt.Errorf("reading tool connection %q: %w", name, err)
	}
	if conn.Spec.Type != want {
		return nil, "", fmt.Errorf("tool connection %q is of type %s, not %s", name, conn.Spec.Type, want)
	}
	if conn.Spec.SecretRef == nil {
		return &conn, "", nil
	}
	var secret corev1.Secret
	key := types.NamespacedName{Namespace: aiv1alpha1.SecretNamespace, Name: conn.Spec.SecretRef.Name}
	if err := w.Reader.Get(ctx, key, &secret); err != nil {
		return nil, "", fmt.Errorf("tool connection %q: secret %q: %w", name, key.Name, err)
	}
	credential := strings.TrimSpace(string(secret.Data[conn.Spec.SecretKey()]))
	if credential == "" {
		return nil, "", fmt.Errorf("tool connection %q: secret %q has no %q entry", name, key.Name, conn.Spec.SecretKey())
	}
	return &conn, credential, nil
}
