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
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/util/wait"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/clientcmd"
	clientcmdapi "k8s.io/client-go/tools/clientcmd/api"
	"k8s.io/klog/v2"

	edgesv1alpha1 "github.com/railgrid/railgrid/pkg/addons/edges/apis/v1alpha1"
	sdkinstall "github.com/railgrid/railgrid/pkg/addons/sdk/install"
)

const (
	// serverEndpointName is the EndpointSlice every verb of the export names
	// (assets/kcp/apiexport.yaml).
	serverEndpointName = "edges"

	// serveIdentity names the ServiceAccount the server runs as, its binding
	// and its token Secret, in the add-on workspace.
	serveIdentity = "edges"
	// authorRole is the role the hub keeps in an add-on workspace for its
	// authors. The server gets the same: it publishes the API and reaches the
	// workspaces that bound it, which is what an author may do.
	authorRole = "railgrid:tenant-admin"
)

var addonGVR = schema.GroupVersionResource{Group: "extensions.railgrid.ai", Version: "v1alpha1", Resource: "addons"}

type initOptions struct {
	// url is where kcp reaches this add-on's server to forward a verb.
	url string
	// writeKubeconfig, when set, is where init writes the kubeconfig the
	// server runs with, after creating the identity behind it.
	writeKubeconfig string
}

func parseInitOptions(args []string) (initOptions, error) {
	opts := initOptions{url: strings.TrimSpace(os.Getenv("RAILGRID_EDGES_URL"))}
	fs := flag.NewFlagSet("init", flag.ContinueOnError)
	fs.StringVar(&opts.url, "url", opts.url,
		"address kcp reaches this add-on's server at, e.g. http://localhost:8088 (env RAILGRID_EDGES_URL)")
	fs.StringVar(&opts.writeKubeconfig, "write-kubeconfig", "",
		"create the server's identity in the add-on workspace and write its kubeconfig to this file")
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
//   - the APIResourceSchemas and the APIExport this binary ships, and the
//     endpoint slice the controllers watch the export through;
//   - the add-on's own EndpointSlice, which is where kcp forwards the
//     export's verbs;
//   - the workspace's Addon, pointed at that export, which is what puts the
//     add-on into the catalog of the organization's workspaces;
//   - with --write-kubeconfig, the identity the server runs as.
//
// The first run needs the kubeconfig of one of the add-on's authors. Later
// runs (an upgrade that ships new schemas) work with the server's own.
func runInit(ctx context.Context, opts initOptions) error {
	log := klog.Background().WithName("edges-init")

	config, err := loadConfig()
	if err != nil {
		return fmt.Errorf("init needs a kubeconfig for the add-on workspace (set RAILGRID_PROVIDER_KUBECONFIG or KUBECONFIG): %w", err)
	}
	crd, err := endpointSliceCRD()
	if err != nil {
		return err
	}
	if err := sdkinstall.Bootstrap(ctx, sdkinstall.Options{
		Config:      config,
		ExportName:  edgesv1alpha1.APIExportName,
		Files:       kcpFiles(),
		PrivateCRDs: []*unstructured.Unstructured{crd},
		BeforeExport: func(ctx context.Context, client dynamic.Interface) error {
			return publishEndpoint(ctx, client, opts.url)
		},
	}); err != nil {
		return fmt.Errorf("add-on workspace bootstrap: %w", err)
	}
	log.Info("API published", "export", edgesv1alpha1.APIExportName, "url", opts.url)

	if err := publishAddon(ctx, config); err != nil {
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
	slices := client.Resource(edgesv1alpha1.EndpointSliceGVR)
	slice, err := slices.Get(ctx, serverEndpointName, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		slice, err = slices.Create(ctx, &unstructured.Unstructured{Object: map[string]any{
			"apiVersion": edgesv1alpha1.SchemeGroupVersion.String(),
			"kind":       edgesv1alpha1.EndpointSliceKind,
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

// publishAddon points the workspace's Addon at the export. The hub created
// the Addon with the workspace; while it names no export it is still as the
// hub left it, so init also gives it this add-on's presentation. Once it is
// published the presentation is the authors' to edit, and init leaves it.
func publishAddon(ctx context.Context, config *rest.Config) error {
	client, err := dynamic.NewForConfig(config)
	if err != nil {
		return err
	}
	addons, err := client.Resource(addonGVR).List(ctx, metav1.ListOptions{})
	if err != nil {
		return fmt.Errorf("listing Addons (is this an add-on workspace?): %w", err)
	}
	if len(addons.Items) != 1 {
		return fmt.Errorf("expected the one Addon of an add-on workspace, found %d", len(addons.Items))
	}
	addon := &addons.Items[0]
	current, _, _ := unstructured.NestedString(addon.Object, "spec", "export", "name")
	if current == edgesv1alpha1.APIExportName {
		return nil
	}
	if current == "" {
		for field, value := range map[string]string{
			"displayName": "Edges",
			"description": "Connect Kubernetes clusters and Linux servers as edges: kubectl, SSH and the kube MCP tools through a reverse tunnel.",
			"logo":        logo(),
		} {
			if err := unstructured.SetNestedField(addon.Object, value, "spec", field); err != nil {
				return err
			}
		}
	}
	if err := unstructured.SetNestedField(addon.Object, edgesv1alpha1.APIExportName, "spec", "export", "name"); err != nil {
		return err
	}
	_, err = client.Resource(addonGVR).Update(ctx, addon, metav1.UpdateOptions{})
	return err
}

// writeServeKubeconfig creates the identity the server runs as and writes a
// kubeconfig for it: a ServiceAccount of the add-on workspace holding the
// authors' role there, addressed at the same workspace as config.
func writeServeKubeconfig(ctx context.Context, config *rest.Config, path string) error {
	client, err := kubernetes.NewForConfig(config)
	if err != nil {
		return err
	}
	ignoreExists := func(err error) error {
		if apierrors.IsAlreadyExists(err) {
			return nil
		}
		return err
	}
	const namespace = metav1.NamespaceDefault
	_, err = client.CoreV1().ServiceAccounts(namespace).Create(ctx, &corev1.ServiceAccount{
		ObjectMeta: metav1.ObjectMeta{Name: serveIdentity},
	}, metav1.CreateOptions{})
	if err := ignoreExists(err); err != nil {
		return fmt.Errorf("ServiceAccount: %w", err)
	}
	_, err = client.RbacV1().ClusterRoleBindings().Create(ctx, &rbacv1.ClusterRoleBinding{
		ObjectMeta: metav1.ObjectMeta{Name: serveIdentity},
		RoleRef:    rbacv1.RoleRef{APIGroup: rbacv1.GroupName, Kind: "ClusterRole", Name: authorRole},
		Subjects:   []rbacv1.Subject{{Kind: "ServiceAccount", Name: serveIdentity, Namespace: namespace}},
	}, metav1.CreateOptions{})
	if err := ignoreExists(err); err != nil {
		return fmt.Errorf("ClusterRoleBinding: %w", err)
	}
	_, err = client.CoreV1().Secrets(namespace).Create(ctx, &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Name:        serveIdentity + "-token",
			Annotations: map[string]string{corev1.ServiceAccountNameKey: serveIdentity},
		},
		Type: corev1.SecretTypeServiceAccountToken,
	}, metav1.CreateOptions{})
	if err := ignoreExists(err); err != nil {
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
