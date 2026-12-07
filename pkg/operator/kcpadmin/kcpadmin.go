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

// Package kcpadmin is how the operator's controllers reach kcp as its admin:
// where a Platform keeps the admin kubeconfig and when there is none to wait
// for, clients of kcp's workspaces, and what kcp's answers say about a
// workspace being there. The PlatformAddon and PlatformService controllers
// both undo things in kcp on deletion, and the rules for letting a deletion
// go without kcp's word are the same for both: they are here once.
package kcpadmin

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/clientcmd"
	"sigs.k8s.io/controller-runtime/pkg/client"

	operatorv1alpha1 "github.com/railgrid/railgrid/apis/operator/v1alpha1"
)

// Timeout bounds one request to kcp: a reconcile worker must not hang on a
// kcp that does not answer.
const Timeout = 10 * time.Second

// WorkspaceGVR is kcp's Workspace, as its parent holds it.
var WorkspaceGVR = schema.GroupVersionResource{Group: "tenancy.kcp.io", Version: "v1alpha1", Resource: "workspaces"}

// Clients makes a client of one workspace.
type Clients func(workspace string) (dynamic.Interface, error)

// NewClients are clients of kcp's workspaces as the holder of kubeconfig,
// which is parsed once for all of them.
func NewClients(kubeconfig []byte) (Clients, error) {
	config, err := clientcmd.RESTConfigFromKubeConfig(kubeconfig)
	if err != nil {
		return nil, fmt.Errorf("kcp's admin kubeconfig: %w", err)
	}
	config.Timeout = Timeout
	return func(workspace string) (dynamic.Interface, error) {
		at := rest.CopyConfig(config)
		host, err := WorkspaceServer(config.Host, workspace)
		if err != nil {
			return nil, err
		}
		at.Host = host
		return dynamic.NewForConfig(at)
	}, nil
}

// WorkspaceServer is server addressed at workspace: whatever cluster its path
// named is replaced by /clusters/<workspace>, and a path before that (a kcp
// behind a prefix) is kept.
func WorkspaceServer(server, workspace string) (string, error) {
	u, err := url.Parse(server)
	if err != nil || u.Host == "" {
		return "", fmt.Errorf("kcp's admin kubeconfig names the server %q, which is not a URL", server)
	}
	base := u.Path
	if at := strings.Index(base, "/clusters/"); at >= 0 {
		base = base[:at]
	}
	u.Path = strings.TrimRight(base, "/") + "/clusters/" + workspace
	u.RawPath, u.RawQuery, u.Fragment = "", "", ""
	return u.String(), nil
}

// WorkspaceGone is whether kcp positively says the workspace path is not
// there: a NotFound of it, or of one of its ancestors, from the parent of
// that one. A parent that answers Forbidden (kcp's answer in a workspace that
// does not exist) is asked about in turn by its own parent, up to root,
// which always answers.
func WorkspaceGone(ctx context.Context, clients Clients, path string) (bool, error) {
	for p := path; ; {
		at := strings.LastIndex(p, ":")
		if at < 0 {
			return false, fmt.Errorf("kcp did not say whether workspace %s exists", path)
		}
		parent, name := p[:at], p[at+1:]
		c, err := clients(parent)
		if err != nil {
			return false, err
		}
		_, err = c.Resource(WorkspaceGVR).Get(ctx, name, metav1.GetOptions{})
		switch {
		case apierrors.IsNotFound(err):
			return true, nil
		case apierrors.IsForbidden(err):
			p = parent
		case err != nil:
			return false, fmt.Errorf("reading workspace %s: %w", p, err)
		default:
			return false, nil
		}
	}
}

// Why a Platform that is there has no admin kubeconfig to give.
var (
	// ErrNoKCP: the Platform reports no kcp at all. Whoever never got as
	// far as writing to kcp has nothing there to undo.
	ErrNoKCP = errors.New("the Platform reports no admin kubeconfig for kcp")
	// ErrNoKubeconfig: the Platform names a Secret that is not there, or
	// that is empty. With the Platform there it is on its way back (rotated,
	// re-applied) and is waited for: nothing about kcp follows from it.
	ErrNoKubeconfig = errors.New("the Secret with kcp's admin kubeconfig is not there")
)

// Kubeconfig is kcp's admin kubeconfig as the Platform name of namespace has
// it. gone, when not empty, says why there is none to be had and kcp went
// too: the Platform is not there, or it is being deleted and the Secret it
// names is gone. Those are the cases a finalizer is released without kcp's
// word. A Platform that is there without the kubeconfig is waited for: the
// error is ErrNoKCP or ErrNoKubeconfig, saying which.
func Kubeconfig(ctx context.Context, c client.Reader, namespace, name string) (kubeconfig []byte, gone string, err error) {
	platform := &operatorv1alpha1.Platform{}
	err = c.Get(ctx, client.ObjectKey{Namespace: namespace, Name: name}, platform)
	if apierrors.IsNotFound(err) {
		return nil, fmt.Sprintf("Platform %s does not exist", name), nil
	}
	if err != nil {
		return nil, "", err
	}
	if platform.Status.KCP == nil || platform.Status.KCP.AdminKubeconfigSecretRef == nil {
		return nil, "", fmt.Errorf("%w (Platform %s)", ErrNoKCP, platform.Name)
	}
	ref := platform.Status.KCP.AdminKubeconfigSecretRef
	secret := &corev1.Secret{}
	err = c.Get(ctx, client.ObjectKey{Namespace: namespace, Name: ref.Name}, secret)
	if apierrors.IsNotFound(err) {
		// Gone with a Platform that is going (a namespace being deleted
		// takes both), kcp went too. With the Platform there, the Secret is
		// on its way back and is waited for: an external kcp outlives it.
		if !platform.DeletionTimestamp.IsZero() {
			return nil, fmt.Sprintf("Secret %s with kcp's admin kubeconfig went with Platform %s, which is being deleted", ref.Name, platform.Name), nil
		}
		return nil, "", fmt.Errorf("%w: Secret %s does not exist while Platform %s does", ErrNoKubeconfig, ref.Name, platform.Name)
	}
	if err != nil {
		return nil, "", err
	}
	if len(secret.Data[ref.Key]) == 0 {
		return nil, "", fmt.Errorf("%w: Secret %s has none under %q", ErrNoKubeconfig, ref.Name, ref.Key)
	}
	return secret.Data[ref.Key], "", nil
}
