// Copyright 2026 The Railgrid Authors.
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
//     http://www.apache.org/licenses/LICENSE-2.0

package infrastructure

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

	"github.com/railgrid/railgrid/pkg/addons/sdk/virtualworkspace"
)

// The add-on's own workspace binds its export, as every add-on's does, so the
// hub can read the pages (ui) there through kcp. That binding cannot become
// Ready: the catalog's source, the Template CRD, holds the name templates in
// that workspace, and kcp leaves the export's templates unbound there and
// reports NamingConflicts. Everything else of the export is bound and served,
// but the workspaces the add-on engages are the ones whose binding is Ready,
// so its own is not among them.
//
// OwnWorkspaceReviews therefore asks kcp about a caller in the add-on's own
// workspace directly, as the server (init grants it the two reviews there),
// and about one in any other workspace through the workspaces that bound the
// export.
type ownWorkspaceReviews struct {
	own      string
	direct   kubernetes.Interface
	clusters virtualworkspace.Reviews
}

var logicalClustersGVR = schema.GroupVersionResource{Group: "core.kcp.io", Version: "v1alpha1", Resource: "logicalclusters"}

// ReviewsFor reviews callers in the workspace config addresses directly, and
// in every other one through clusters.
func ReviewsFor(ctx context.Context, config *rest.Config, clusters virtualworkspace.Clusters) (virtualworkspace.Reviews, error) {
	client, err := dynamic.NewForConfig(config)
	if err != nil {
		return nil, err
	}
	// The workspace's LogicalCluster is named "cluster"; the logical cluster
	// it is in is its own name.
	lc, err := client.Resource(logicalClustersGVR).Get(ctx, "cluster", metav1.GetOptions{})
	if err != nil {
		return nil, fmt.Errorf("reading the add-on workspace's logical cluster: %w", err)
	}
	own := lc.GetAnnotations()["kcp.io/cluster"]
	if own == "" {
		return nil, fmt.Errorf("the add-on workspace's LogicalCluster does not say which cluster it is in")
	}
	direct, err := kubernetes.NewForConfig(config)
	if err != nil {
		return nil, err
	}
	return ownWorkspaceReviews{own: own, direct: direct, clusters: virtualworkspace.ReviewsFromClusters(clusters)}, nil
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
