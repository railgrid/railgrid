// Copyright 2026 The Railgrid Authors.
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
//     http://www.apache.org/licenses/LICENSE-2.0

package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"reflect"
	"strconv"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/util/wait"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/clientcmd"
	clientcmdapi "k8s.io/client-go/tools/clientcmd/api"
	"k8s.io/klog/v2"

	infrav1alpha1 "github.com/railgrid/railgrid/pkg/addons/infrastructure/apis/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/infrastructure/operators"
	"github.com/railgrid/railgrid/pkg/addons/infrastructure/utils/catalog"
	sdkinstall "github.com/railgrid/railgrid/pkg/addons/sdk/install"
)

const (
	// serverEndpointName is the EndpointSlice every verb of the export names
	// (assets/kcp/apiexport.yaml).
	serverEndpointName = "infrastructure"

	// serveIdentity names the ServiceAccount the server runs as, its
	// bindings and its token Secret, in the add-on workspace.
	serveIdentity = "infrastructure"
	// authorRole is the role the hub keeps in an add-on workspace for its
	// authors. The server gets the same: it publishes the API and reaches the
	// workspaces that bound it, which is what an author may do.
	authorRole = "railgrid:tenant-admin"
	// serverRole is what the server needs beyond that, in the add-on
	// workspace. The catalog is Templates of the add-on's own kind there,
	// which the server reconciles and init seeds; the hub does not know the
	// add-on's group. And the server reviews the callers of that workspace
	// itself (reviews.go), since its own binding of the export never becomes
	// Ready.
	serverRole = "infrastructure:server"
)

var addonGVR = schema.GroupVersionResource{Group: "extensions.railgrid.ai", Version: "v1alpha1", Resource: "addons"}

type initOptions struct {
	// url is where kcp reaches this add-on's server to forward a verb.
	url string
	// writeKubeconfig, when set, is where init writes the kubeconfig the
	// server runs with, after creating the identity behind it.
	writeKubeconfig string
	// seedTemplates writes the Templates the add-on ships into the catalog.
	seedTemplates bool
}

func parseInitOptions(args []string) (initOptions, error) {
	skipSeed, _ := strconv.ParseBool(strings.TrimSpace(os.Getenv("INFRASTRUCTURE_SKIP_SEED_TEMPLATES")))
	opts := initOptions{url: strings.TrimSpace(os.Getenv("RAILGRID_INFRASTRUCTURE_URL")), seedTemplates: !skipSeed}
	fs := flag.NewFlagSet("init", flag.ContinueOnError)
	fs.StringVar(&opts.url, "url", opts.url,
		"address kcp reaches this add-on's server at, e.g. http://localhost:8084 (env RAILGRID_INFRASTRUCTURE_URL)")
	fs.StringVar(&opts.writeKubeconfig, "write-kubeconfig", "",
		"create the server's identity in the add-on workspace and write its kubeconfig to this file")
	fs.BoolVar(&opts.seedTemplates, "seed-templates", opts.seedTemplates,
		"write the Templates the add-on ships into the catalog (false when INFRASTRUCTURE_SKIP_SEED_TEMPLATES is true)")
	if err := fs.Parse(args); err != nil {
		return opts, err
	}
	if opts.url == "" {
		return opts, fmt.Errorf("--url is required: kcp forwards every verb of this add-on there")
	}
	return opts, nil
}

// runInit installs the add-on into the add-on workspace its kubeconfig
// addresses, and publishes it:
//
//   - the Template and EndpointSlice kinds, which are the add-on's own and
//     not exported;
//   - the catalog's projection: a ClusterCachedResource of the Templates and
//     its endpoint slice, which the export's templates resource names, so
//     every workspace that binds the add-on reads the catalog read-only;
//   - the add-on's own EndpointSlice, which is where kcp forwards the
//     export's verbs;
//   - the APIResourceSchemas and the APIExport this binary ships, and the
//     endpoint slice the controllers watch the export through;
//   - the Templates the add-on ships, unless told not to;
//   - the workspace's Addon, brought to assets/addon.yaml, which puts the
//     add-on into the catalog of every organization's workspaces;
//   - with --write-kubeconfig, the identity the server runs as.
//
// The first run needs a kubeconfig that may write there: kcp's admin. Later
// runs (an upgrade that ships new schemas) work with the server's own.
func runInit(ctx context.Context, opts initOptions) error {
	log := klog.Background().WithName("infrastructure-init")

	config, err := loadConfig()
	if err != nil {
		return fmt.Errorf("init needs a kubeconfig for the add-on workspace (set RAILGRID_PROVIDER_KUBECONFIG or KUBECONFIG): %w", err)
	}
	if opts.seedTemplates {
		if err := catalog.ValidateSeedImages(operators.CodingSandboxEnabled()); err != nil {
			return err
		}
	}
	shipped, err := addon()
	if err != nil {
		return err
	}
	crds, err := privateCRDs()
	if err != nil {
		return err
	}
	if err := sdkinstall.Bootstrap(ctx, sdkinstall.Options{
		Config:      config,
		ExportName:  infrav1alpha1.APIExportName,
		Files:       kcpFiles(),
		Requires:    shipped.Spec.Requires,
		PrivateCRDs: crds,
		BeforeExport: func(ctx context.Context, client dynamic.Interface) error {
			if err := catalog.Publish(ctx, client); err != nil {
				return err
			}
			return publishEndpoint(ctx, client, opts.url)
		},
	}); err != nil {
		return fmt.Errorf("add-on workspace bootstrap: %w", err)
	}
	log.Info("API published", "export", infrav1alpha1.APIExportName, "url", opts.url)

	client, err := dynamic.NewForConfig(config)
	if err != nil {
		return err
	}
	if err := catalog.WaitForIdentity(ctx, client); err != nil {
		return err
	}
	if opts.seedTemplates {
		count, err := catalog.Seed(ctx, client, templateFiles(), operators.CodingSandboxEnabled())
		if err != nil {
			return fmt.Errorf("seeding Templates: %w", err)
		}
		log.Info("Templates seeded", "count", count)
	}

	if err := publishAddon(ctx, client); err != nil {
		return fmt.Errorf("publishing the Addon: %w", err)
	}
	log.Info("Addon points at the export; workspaces can bind it")

	if opts.writeKubeconfig != "" {
		if err := writeServeKubeconfig(ctx, config, opts.writeKubeconfig); err != nil {
			return fmt.Errorf("server identity: %w", err)
		}
		log.Info("server kubeconfig written", "path", opts.writeKubeconfig)
	}
	return nil
}

// publishEndpoint writes the EndpointSlice the export's verbs name: the one
// object that says where kcp forwards them.
func publishEndpoint(ctx context.Context, client dynamic.Interface, url string) error {
	slices := client.Resource(infrav1alpha1.EndpointSliceGVR)
	slice, err := slices.Get(ctx, serverEndpointName, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		slice, err = slices.Create(ctx, &unstructured.Unstructured{Object: map[string]any{
			"apiVersion": infrav1alpha1.SchemeGroupVersion.String(),
			"kind":       infrav1alpha1.EndpointSliceKind,
			"metadata":   map[string]any{"name": serverEndpointName},
		}}, metav1.CreateOptions{})
	}
	if err != nil {
		return fmt.Errorf("EndpointSlice %s: %w", serverEndpointName, err)
	}
	slice.Object["status"] = map[string]any{"endpoints": []any{map[string]any{
		"url":    url,
		"shards": map[string]any{"matchAll": true},
	}}}
	if _, err := slices.UpdateStatus(ctx, slice, metav1.UpdateOptions{}); err != nil {
		return fmt.Errorf("EndpointSlice %s status: %w", serverEndpointName, err)
	}
	return nil
}

// publishAddon brings the workspace's Addon to the one this add-on ships
// (assets/addon.yaml). The hub created an Addon of that name with the
// workspace; init writes its spec. Naming the export there is what puts the
// add-on into the catalog.
func publishAddon(ctx context.Context, client dynamic.Interface) error {
	shipped, err := addon()
	if err != nil {
		return err
	}
	object, err := runtime.DefaultUnstructuredConverter.ToUnstructured(shipped)
	if err != nil {
		return err
	}
	current, err := client.Resource(addonGVR).Get(ctx, shipped.Name, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		return fmt.Errorf("this workspace has no Addon %q: is it the %s add-on's workspace (the hub's --core-addons=%s)?", shipped.Name, shipped.Name, shipped.Name)
	}
	if err != nil {
		return fmt.Errorf("reading Addon %s: %w", shipped.Name, err)
	}
	if reflect.DeepEqual(current.Object["spec"], object["spec"]) {
		return nil
	}
	current.Object["spec"] = object["spec"]
	_, err = client.Resource(addonGVR).Update(ctx, current, metav1.UpdateOptions{})
	return err
}

// writeServeKubeconfig creates the identity the server runs as and writes a
// kubeconfig for it: a ServiceAccount of the add-on workspace holding the
// authors' role and the server role there, addressed at the same workspace
// as config.
func writeServeKubeconfig(ctx context.Context, config *rest.Config, path string) error {
	client, err := kubernetes.NewForConfig(config)
	if err != nil {
		return err
	}
	const namespace = metav1.NamespaceDefault
	subjects := []rbacv1.Subject{{Kind: "ServiceAccount", Name: serveIdentity, Namespace: namespace}}
	if err := ignoreExists(client.CoreV1().ServiceAccounts(namespace).Create(ctx, &corev1.ServiceAccount{
		ObjectMeta: metav1.ObjectMeta{Name: serveIdentity},
	}, metav1.CreateOptions{})); err != nil {
		return fmt.Errorf("ServiceAccount: %w", err)
	}
	if err := ignoreExists(client.RbacV1().ClusterRoleBindings().Create(ctx, &rbacv1.ClusterRoleBinding{
		ObjectMeta: metav1.ObjectMeta{Name: serveIdentity},
		RoleRef:    rbacv1.RoleRef{APIGroup: rbacv1.GroupName, Kind: "ClusterRole", Name: authorRole},
		Subjects:   subjects,
	}, metav1.CreateOptions{})); err != nil {
		return fmt.Errorf("ClusterRoleBinding %s: %w", serveIdentity, err)
	}
	if err := ensureServerRole(ctx, client); err != nil {
		return err
	}
	if err := ignoreExists(client.RbacV1().ClusterRoleBindings().Create(ctx, &rbacv1.ClusterRoleBinding{
		ObjectMeta: metav1.ObjectMeta{Name: serverRole},
		RoleRef:    rbacv1.RoleRef{APIGroup: rbacv1.GroupName, Kind: "ClusterRole", Name: serverRole},
		Subjects:   subjects,
	}, metav1.CreateOptions{})); err != nil {
		return fmt.Errorf("ClusterRoleBinding %s: %w", serverRole, err)
	}
	if err := ignoreExists(client.CoreV1().Secrets(namespace).Create(ctx, &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Name:        serveIdentity + "-token",
			Annotations: map[string]string{corev1.ServiceAccountNameKey: serveIdentity},
		},
		Type: corev1.SecretTypeServiceAccountToken,
	}, metav1.CreateOptions{})); err != nil {
		return fmt.Errorf("token Secret: %w", err)
	}

	var token []byte
	if err := wait.PollUntilContextTimeout(ctx, 500*time.Millisecond, 30*time.Second, true, func(ctx context.Context) (bool, error) {
		secret, err := client.CoreV1().Secrets(namespace).Get(ctx, serveIdentity+"-token", metav1.GetOptions{})
		if err != nil {
			return false, nil
		}
		token = secret.Data[corev1.ServiceAccountTokenKey]
		return len(token) > 0, nil
	}); err != nil {
		return fmt.Errorf("waiting for kcp to issue the token: %w", err)
	}

	if err := rest.LoadTLSFiles(config); err != nil {
		return err
	}
	kubeconfig := clientcmdapi.NewConfig()
	kubeconfig.Clusters[serveIdentity] = &clientcmdapi.Cluster{
		Server:                   config.Host,
		CertificateAuthorityData: config.CAData,
		InsecureSkipTLSVerify:    config.Insecure,
	}
	kubeconfig.AuthInfos[serveIdentity] = &clientcmdapi.AuthInfo{Token: string(token)}
	kubeconfig.Contexts[serveIdentity] = &clientcmdapi.Context{Cluster: serveIdentity, AuthInfo: serveIdentity}
	kubeconfig.CurrentContext = serveIdentity
	return clientcmd.WriteToFile(*kubeconfig, path)
}

// ensureServerRole brings the server role to what the server needs in the
// add-on workspace beyond the authors' role.
func ensureServerRole(ctx context.Context, client kubernetes.Interface) error {
	desired := &rbacv1.ClusterRole{
		ObjectMeta: metav1.ObjectMeta{Name: serverRole},
		Rules: []rbacv1.PolicyRule{
			{
				APIGroups: []string{infrav1alpha1.GroupName},
				Resources: []string{"templates", "templates/status"},
				Verbs:     []string{"get", "list", "watch", "create", "update", "patch", "delete"},
			},
			{APIGroups: []string{"authentication.k8s.io"}, Resources: []string{"tokenreviews"}, Verbs: []string{"create"}},
			{APIGroups: []string{"authorization.k8s.io"}, Resources: []string{"subjectaccessreviews"}, Verbs: []string{"create"}},
		},
	}
	roles := client.RbacV1().ClusterRoles()
	current, err := roles.Get(ctx, serverRole, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		if _, err := roles.Create(ctx, desired, metav1.CreateOptions{}); err != nil && !apierrors.IsAlreadyExists(err) {
			return fmt.Errorf("ClusterRole %s: %w", serverRole, err)
		}
		return nil
	}
	if err != nil {
		return fmt.Errorf("ClusterRole %s: %w", serverRole, err)
	}
	if reflect.DeepEqual(current.Rules, desired.Rules) {
		return nil
	}
	current.Rules = desired.Rules
	_, err = roles.Update(ctx, current, metav1.UpdateOptions{})
	return err
}

func ignoreExists[T any](_ T, err error) error {
	if apierrors.IsAlreadyExists(err) {
		return nil
	}
	return err
}
