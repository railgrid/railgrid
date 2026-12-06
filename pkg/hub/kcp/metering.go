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
	"fmt"

	"k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/rest"
)

// MeteringServiceName is the platform service (SystemWorkspace) metering is
// installed as: contrib-metering, in root:railgrid:system:services:metering.
const MeteringServiceName = "metering"

// MeteringConfig returns a rest.Config targeting metering's workspace. It is
// there once a platform manager has asked for the SystemWorkspace.
func (b *Bootstrapper) MeteringConfig() *rest.Config {
	return b.SystemServiceConfig(MeteringServiceName)
}

// AccountMember is one workspace whose usage belongs to an Organization.
type AccountMember struct {
	// Cluster is the workspace's kcp logical cluster.
	Cluster string
	// Path is the workspace's path.
	Path string
}

// OrganizationMembers returns the workspaces whose usage is the
// organization's: its own workspace first, then its team workspaces. The
// add-ons parent and what is under it are plumbing, a workspace kcp is
// deleting no longer counts, and one kcp has not given a cluster yet is
// reported the next time. ok is false when the organization's workspace is
// not there (yet, or any more).
func (b *Bootstrapper) OrganizationMembers(ctx context.Context, orgUUID string) (members []AccountMember, ok bool, err error) {
	if orgUUID == "" {
		return nil, false, fmt.Errorf("OrganizationMembers: orgUUID is required")
	}
	tenants, err := dynamic.NewForConfig(configForPath(b.config, tenantsParentPath))
	if err != nil {
		return nil, false, fmt.Errorf("creating tenants client: %w", err)
	}
	org, err := tenants.Resource(workspaceGVR).Get(ctx, orgUUID, metav1.GetOptions{})
	if errors.IsNotFound(err) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, fmt.Errorf("getting the workspace of organization %s: %w", orgUUID, err)
	}
	cluster, _, _ := unstructured.NestedString(org.Object, "spec", "cluster")
	if cluster == "" || org.GetDeletionTimestamp() != nil {
		return nil, false, nil
	}
	members = []AccountMember{{Cluster: cluster, Path: orgPath(orgUUID)}}

	orgClient, err := dynamic.NewForConfig(configForPath(b.config, orgPath(orgUUID)))
	if err != nil {
		return nil, false, fmt.Errorf("creating org workspace client: %w", err)
	}
	list, err := orgClient.Resource(workspaceGVR).List(ctx, metav1.ListOptions{})
	if err != nil {
		return nil, false, fmt.Errorf("listing the workspaces of organization %s: %w", orgUUID, err)
	}
	for i := range list.Items {
		ws := &list.Items[i]
		if ws.GetName() == addonsWorkspaceName || ws.GetDeletionTimestamp() != nil {
			continue
		}
		cluster, _, _ := unstructured.NestedString(ws.Object, "spec", "cluster")
		if cluster == "" {
			continue
		}
		members = append(members, AccountMember{Cluster: cluster, Path: orgPath(orgUUID) + ":" + ws.GetName()})
	}
	return members, true, nil
}
