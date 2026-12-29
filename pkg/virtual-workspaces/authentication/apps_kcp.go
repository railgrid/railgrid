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

package authentication

import (
	"context"
	"fmt"
	"net/url"
	"slices"
	"strings"

	authenticationv1 "k8s.io/api/authentication/v1"
	authorizationv1 "k8s.io/api/authorization/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apiserver/pkg/authentication/user"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"
)

var (
	appInstancesGVR   = schema.GroupVersionResource{Group: AppGroup, Version: "v1alpha1", Resource: AppResource}
	logicalClusterGVR = schema.GroupVersionResource{Group: "core.kcp.io", Version: "v1alpha1", Resource: "logicalclusters"}
)

// KCPApps is AppKCP on kcp, as the hub: config is kcp's admin, readdressed
// to each cluster asked about.
type KCPApps struct {
	config *rest.Config
}

// NewKCPApps asks kcp with config.
func NewKCPApps(config *rest.Config) *KCPApps { return &KCPApps{config: config} }

func (k *KCPApps) at(cluster string) *rest.Config {
	cfg := rest.CopyConfig(k.config)
	host := strings.TrimSuffix(cfg.Host, "/")
	if i := strings.Index(host, "/clusters/"); i != -1 {
		host = host[:i]
	}
	cfg.Host = host + "/clusters/" + cluster
	return cfg
}

// Authenticate is a TokenReview in cluster.
func (k *KCPApps) Authenticate(ctx context.Context, cluster, token string) (user.Info, error) {
	client, err := kubernetes.NewForConfig(k.at(cluster))
	if err != nil {
		return nil, err
	}
	review, err := client.AuthenticationV1().TokenReviews().Create(ctx, &authenticationv1.TokenReview{
		Spec: authenticationv1.TokenReviewSpec{Token: token},
	}, metav1.CreateOptions{})
	if err != nil {
		return nil, err
	}
	if !review.Status.Authenticated || review.Status.User.Username == "" {
		return nil, nil
	}
	extra := map[string][]string{}
	for name, values := range review.Status.User.Extra {
		extra[name] = slices.Clone(values)
	}
	return &user.DefaultInfo{
		Name:   review.Status.User.Username,
		UID:    review.Status.User.UID,
		Groups: slices.Clone(review.Status.User.Groups),
		Extra:  extra,
	}, nil
}

// Allowed is a SubjectAccessReview in cluster.
func (k *KCPApps) Allowed(ctx context.Context, cluster string, who user.Info, attrs authorizationv1.ResourceAttributes) (bool, error) {
	client, err := kubernetes.NewForConfig(k.at(cluster))
	if err != nil {
		return false, err
	}
	extra := map[string]authorizationv1.ExtraValue{}
	for name, values := range who.GetExtra() {
		extra[name] = slices.Clone(values)
	}
	review, err := client.AuthorizationV1().SubjectAccessReviews().Create(ctx, &authorizationv1.SubjectAccessReview{
		Spec: authorizationv1.SubjectAccessReviewSpec{
			User: who.GetName(), UID: who.GetUID(), Groups: slices.Clone(who.GetGroups()), Extra: extra, ResourceAttributes: &attrs,
		},
	}, metav1.CreateOptions{})
	if err != nil {
		return false, err
	}
	return review.Status.Allowed, nil
}

// AppHost reads the Instance: the host the add-on stamped on it
// (spec.values.expose.fqdn), else the host of its URL (status.url).
func (k *KCPApps) AppHost(ctx context.Context, cluster, name string) (string, error) {
	client, err := dynamic.NewForConfig(k.at(cluster))
	if err != nil {
		return "", err
	}
	instance, err := client.Resource(appInstancesGVR).Get(ctx, name, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		return "", ErrNoApp
	}
	if err != nil {
		return "", err
	}
	return appHost(instance)
}

func appHost(instance *unstructured.Unstructured) (string, error) {
	if fqdn, _, _ := unstructured.NestedString(instance.Object, "spec", "values", "expose", "fqdn"); strings.TrimSpace(fqdn) != "" {
		return strings.TrimSpace(fqdn), nil
	}
	if raw, _, _ := unstructured.NestedString(instance.Object, "status", "url"); strings.TrimSpace(raw) != "" {
		if u, err := url.Parse(strings.TrimSpace(raw)); err == nil && u.Hostname() != "" {
			return u.Hostname(), nil
		}
	}
	return "", ErrNoApp
}

// ClusterName reads the logical cluster of the workspace at path.
func (k *KCPApps) ClusterName(ctx context.Context, path string) (string, error) {
	client, err := dynamic.NewForConfig(k.at(path))
	if err != nil {
		return "", err
	}
	logical, err := client.Resource(logicalClusterGVR).Get(ctx, "cluster", metav1.GetOptions{})
	if err != nil {
		return "", err
	}
	name := logical.GetAnnotations()["kcp.io/cluster"]
	if name == "" {
		return "", fmt.Errorf("the workspace %s does not say its logical cluster", path)
	}
	return name, nil
}
