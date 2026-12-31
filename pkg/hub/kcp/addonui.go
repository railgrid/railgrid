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

package kcp

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"net/url"
	"sync"
	"time"

	"golang.org/x/sync/singleflight"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/validation"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/kubernetes"

	extensionsv1alpha1 "github.com/railgrid/railgrid/apis/extensions/v1alpha1"
	"github.com/railgrid/railgrid/pkg/client/clientset/versioned"
	"github.com/railgrid/railgrid/pkg/virtual-workspaces/portal"
)

const (
	// AddonUIKeySecret is the Secret, in HubSystemNamespace of
	// system:controllers, holding the key the console's addresses of
	// organizations' add-on scripts are signed with (portal.OrganizationAddons).
	// Every replica reads it, so an address one issued is served by all.
	// Deleting it makes a new key: every address given out stops working,
	// and the console asks for a new one.
	AddonUIKeySecret = "railgrid-addon-ui-key"
	addonUIKeyField  = "key"
	// addonUIKeyTTL is how long a read of the key is reused: it is read on
	// every script load otherwise.
	addonUIKeyTTL = time.Minute
)

var addonRequestsGVR = extensionsv1alpha1.SchemeGroupVersion.WithResource("addonrequests")

// addonUIFiles says where the micro-frontend of the add-on name, as the
// organization orgUUID knows it, is read from: the "ui" resource of its
// export in the add-on's own workspace (which binds the export), read as the
// hub. nil for an add-on that is not there, not published, or without one.
func (b *Bootstrapper) addonUIFiles(ctx context.Context, orgUUID, name string) (*portal.AddonUIFiles, error) {
	addon, err := b.GetAddon(ctx, orgUUID, name)
	if apierrors.IsNotFound(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	ui := addon.Spec.UI
	if addon.Spec.Export == nil || ui == nil {
		return nil, nil
	}
	if len(validation.IsDNS1123Subdomain(ui.Group)) > 0 || len(validation.IsDNS1123Label(ui.Version)) > 0 {
		return nil, fmt.Errorf("add-on %s names its UI in %q %q, which is no API", name, ui.Group, ui.Version)
	}
	base, err := url.Parse(configForPath(b.config, addonPath(orgUUID, name)).Host)
	if err != nil {
		return nil, err
	}
	transport, err := b.kcpTransport()
	if err != nil {
		return nil, err
	}
	return &portal.AddonUIFiles{URL: base.JoinPath("apis", ui.Group, ui.Version, "ui"), Transport: transport}, nil
}

// OrganizationAddonUI says where the micro-frontend of the organization's
// own add-on name is read from. nil for any name that is not an add-on
// workspace of that organization with a micro-frontend: the organization
// is part of the path read, so one organization's name never reaches
// another's add-on.
func (b *Bootstrapper) OrganizationAddonUI(ctx context.Context, orgUUID, name string) (*portal.AddonUIFiles, error) {
	if orgUUID == "" || !IsAddonWorkspace(name) || len(validation.IsDNS1123Label(orgUUID)) > 0 || len(validation.IsDNS1123Label(name)) > 0 {
		return nil, nil
	}
	return b.addonUIFiles(ctx, orgUUID, name)
}

// IsDevelopmentAddon reports whether the organization's add-on name was
// asked for as a development add-on: by an AddonRequest labelled
// AddonRequestStageLabel=AddonRequestStageDevelopment, which the add-on's
// stored Workspace names. An add-on asked for otherwise, or whose
// AddonRequest is gone or another one now, is not.
//
// The label is the requester's to write, so the hub uses it only to narrow
// who runs the add-on's micro-frontend, never to widen it.
func (b *Bootstrapper) IsDevelopmentAddon(ctx context.Context, orgUUID, name string) (bool, error) {
	if !IsAddonWorkspace(name) {
		return false, nil
	}
	tenancy, err := versioned.NewForConfig(b.UsersConfig())
	if err != nil {
		return false, err
	}
	ws, err := tenancy.TenantsV1alpha1().Workspaces().Get(ctx, name, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	cluster := ws.Labels[extensionsv1alpha1.AddonRequestClusterLabel]
	requestName := ws.Annotations[extensionsv1alpha1.AddonRequestNameAnnotation]
	if ws.Spec.Organization != orgUUID || cluster == "" || requestName == "" || len(validation.IsDNS1123Label(cluster)) > 0 {
		return false, nil
	}
	client, err := dynamic.NewForConfig(configForPath(b.config, cluster))
	if err != nil {
		return false, err
	}
	request, err := client.Resource(addonRequestsGVR).Get(ctx, requestName, metav1.GetOptions{})
	if apierrors.IsNotFound(err) || apierrors.IsForbidden(err) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if uid := ws.Annotations[extensionsv1alpha1.AddonRequestUIDAnnotation]; uid != "" && types.UID(uid) != request.GetUID() {
		return false, nil
	}
	return request.GetLabels()[extensionsv1alpha1.AddonRequestStageLabel] == extensionsv1alpha1.AddonRequestStageDevelopment, nil
}

// SetAddonUIApproval records, on the team workspace's APIBinding of addon,
// the digest of the add-on's main.js a workspace admin approved and who
// did. An empty digest withdraws the approval. The caller has checked who
// may approve what; tenants cannot write the APIBinding themselves.
func (b *Bootstrapper) SetAddonUIApproval(ctx context.Context, orgUUID, wsUUID, addon, digest, by string) error {
	if _, err := b.GetAddonBinding(ctx, orgUUID, wsUUID, addon); err != nil {
		return err
	}
	client, err := dynamic.NewForConfig(b.ChildWorkspaceConfig(orgUUID, wsUUID))
	if err != nil {
		return fmt.Errorf("creating workspace client: %w", err)
	}
	annotations := map[string]any{
		extensionsv1alpha1.AddonUIApprovedDigestAnnotation: nil,
		extensionsv1alpha1.AddonUIApprovedByAnnotation:     nil,
	}
	if digest != "" {
		annotations[extensionsv1alpha1.AddonUIApprovedDigestAnnotation] = digest
		annotations[extensionsv1alpha1.AddonUIApprovedByAnnotation] = by
	}
	patch, err := json.Marshal(map[string]any{"metadata": map[string]any{"annotations": annotations}})
	if err != nil {
		return err
	}
	if _, err := client.Resource(apiBindingGVR).Patch(ctx, addon, types.MergePatchType, patch, metav1.PatchOptions{}); err != nil {
		return fmt.Errorf("recording the approval of %s's UI: %w", addon, err)
	}
	return nil
}

// ensureSymmetricKeySecret creates a 32-byte random Secret in HubSystemNamespace
// if it does not exist. Concurrent creators race safely; the first create wins.
func ensureSymmetricKeySecret(ctx context.Context, client kubernetes.Interface, secretName, field, label string) error {
	secrets := client.CoreV1().Secrets(HubSystemNamespace)
	if _, err := secrets.Get(ctx, secretName, metav1.GetOptions{}); !apierrors.IsNotFound(err) {
		return err
	}
	key := make([]byte, 32)
	if _, err := rand.Read(key); err != nil {
		return err
	}
	_, err := secrets.Create(ctx, &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: secretName, Namespace: HubSystemNamespace},
		Type:       corev1.SecretTypeOpaque,
		Data:       map[string][]byte{field: key},
	}, metav1.CreateOptions{})
	if err != nil && !apierrors.IsAlreadyExists(err) {
		return fmt.Errorf("creating the %s: %w", label, err)
	}
	return nil
}

// readSymmetricKeySecret reads a 32+-byte signing key from a Secret in HubSystemNamespace.
func readSymmetricKeySecret(ctx context.Context, client kubernetes.Interface, secretName, field, label string) ([]byte, error) {
	secret, err := client.CoreV1().Secrets(HubSystemNamespace).Get(ctx, secretName, metav1.GetOptions{})
	if err != nil {
		return nil, fmt.Errorf("reading the %s: %w", label, err)
	}
	key := secret.Data[field]
	if len(key) < 32 {
		return nil, fmt.Errorf("the %s is malformed", label)
	}
	return key, nil
}

func (b *Bootstrapper) ensureKeySecret(ctx context.Context, secretName, field, label string) error {
	client, err := kubernetes.NewForConfig(b.ControllersConfig())
	if err != nil {
		return err
	}
	return ensureSymmetricKeySecret(ctx, client, secretName, field, label)
}

func (b *Bootstrapper) cachedKeySecret(ctx context.Context, cache *cachedKey, ttl time.Duration, secretName, field, label string) ([]byte, error) {
	return cache.get(ctx, ttl, func(loadCtx context.Context) ([]byte, error) {
		client, err := kubernetes.NewForConfig(b.ControllersConfig())
		if err != nil {
			return nil, err
		}
		return readSymmetricKeySecret(loadCtx, client, secretName, field, label)
	})
}

// EnsureAddonUIKey creates the key of the addresses of organizations' add-on
// scripts if it is not there. Every replica calls it at startup; the first
// create wins.
func (b *Bootstrapper) EnsureAddonUIKey(ctx context.Context) error {
	return b.ensureKeySecret(ctx, AddonUIKeySecret, addonUIKeyField, "add-on UI key")
}

// cachedKey caches a hub signing secret key with singleflight refresh so the
// mutex is never held across kcp RPCs and a canceled caller never poisons
// concurrent waiters.
type cachedKey struct {
	mu   sync.Mutex
	key  []byte
	read time.Time
	sf   singleflight.Group
}

func (c *cachedKey) get(ctx context.Context, ttl time.Duration, load func(context.Context) ([]byte, error)) ([]byte, error) {
	c.mu.Lock()
	if c.key != nil && time.Since(c.read) < ttl {
		key := c.key
		c.mu.Unlock()
		return key, nil
	}
	c.mu.Unlock()

	ch := c.sf.DoChan("key", func() (any, error) {
		c.mu.Lock()
		if c.key != nil && time.Since(c.read) < ttl {
			key := c.key
			c.mu.Unlock()
			return key, nil
		}
		c.mu.Unlock()

		loadCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 15*time.Second)
		defer cancel()
		key, err := load(loadCtx)
		if err != nil {
			return nil, err
		}
		c.mu.Lock()
		c.key, c.read = key, time.Now()
		c.mu.Unlock()
		return key, nil
	})
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case res := <-ch:
		if res.Err != nil {
			return nil, res.Err
		}
		return res.Val.([]byte), nil
	}
}

// AddonUIKey returns the key the addresses of organizations' add-on scripts
// are signed with.
func (b *Bootstrapper) AddonUIKey(ctx context.Context) ([]byte, error) {
	return b.cachedKeySecret(ctx, &b.uiKey, addonUIKeyTTL, AddonUIKeySecret, addonUIKeyField, "add-on UI key")
}
