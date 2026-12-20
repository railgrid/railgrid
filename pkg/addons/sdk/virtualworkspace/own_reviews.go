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
	"fmt"

	authenticationv1 "k8s.io/api/authentication/v1"
	authorizationv1 "k8s.io/api/authorization/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"
)

// An add-on's own workspace binds its export, as every add-on's does, so the
// hub can read the pages (ui) there through kcp. When the export serves a
// kind of that workspace from kcp's cache (a catalog: the infrastructure
// add-on's Templates, the ai add-on's SharedSkills), that binding cannot
// become Ready: the catalog's source, the kind's CRD, holds the resource's
// name in that workspace, and kcp leaves the export's resource unbound there
// and reports NamingConflicts. Everything else of the export is bound and
// served, but the workspaces an add-on engages are the ones whose binding is
// Ready, so its own is not among them.
//
// ownWorkspaceReviews therefore asks kcp about a caller in the add-on's own
// workspace directly, as the server (its init grants it the two reviews
// there), and about one in any other workspace through the workspaces that
// bound the export.
type ownWorkspaceReviews struct {
	own      string
	direct   kubernetes.Interface
	clusters Reviews
}

var logicalClustersGVR = schema.GroupVersionResource{Group: "core.kcp.io", Version: "v1alpha1", Resource: "logicalclusters"}

// OwnCluster returns the logical cluster name of the workspace config addresses.
func OwnCluster(ctx context.Context, config *rest.Config) (string, error) {
	client, err := dynamic.NewForConfig(config)
	if err != nil {
		return "", err
	}
	// The workspace's LogicalCluster is named "cluster"; the logical cluster
	// it is in is its own name.
	lc, err := client.Resource(logicalClustersGVR).Get(ctx, "cluster", metav1.GetOptions{})
	if err != nil {
		return "", fmt.Errorf("reading the add-on workspace's logical cluster: %w", err)
	}
	own := lc.GetAnnotations()["kcp.io/cluster"]
	if own == "" {
		return "", fmt.Errorf("the add-on workspace's LogicalCluster does not say which cluster it is in")
	}
	return own, nil
}

// OwnWorkspaceReviews reviews callers in the workspace config addresses, the
// add-on's own, directly, and in every other one through clusters. It is for
// an add-on whose own binding of its export never becomes Ready.
func OwnWorkspaceReviews(ctx context.Context, config *rest.Config, clusters Clusters) (Reviews, error) {
	own, err := OwnCluster(ctx, config)
	if err != nil {
		return nil, err
	}
	direct, err := kubernetes.NewForConfig(config)
	if err != nil {
		return nil, err
	}
	return ownWorkspaceReviews{own: own, direct: direct, clusters: ReviewsFromClusters(clusters)}, nil
}

func (r ownWorkspaceReviews) TokenReview(ctx context.Context, cluster string, review *authenticationv1.TokenReview) error {
	if cluster != r.own {
		return r.clusters.TokenReview(ctx, cluster, review)
	}
	created, err := r.direct.AuthenticationV1().TokenReviews().Create(ctx, review, metav1.CreateOptions{})
	if err != nil {
		return err
	}
	review.Status = created.Status
	return nil
}

func (r ownWorkspaceReviews) SubjectAccessReview(ctx context.Context, cluster string, review *authorizationv1.SubjectAccessReview) error {
	if cluster != r.own {
		return r.clusters.SubjectAccessReview(ctx, cluster, review)
	}
	created, err := r.direct.AuthorizationV1().SubjectAccessReviews().Create(ctx, review, metav1.CreateOptions{})
	if err != nil {
		return err
	}
	review.Status = created.Status
	return nil
}
