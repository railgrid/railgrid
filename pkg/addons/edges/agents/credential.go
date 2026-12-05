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

package agents

import (
	"context"

	"github.com/railgrid/railgrid/pkg/addons/edges/agentapi"

	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"

	"github.com/railgrid/railgrid/pkg/addons/edges/controllers/identity"
	edgesvw "github.com/railgrid/railgrid/pkg/addons/edges/virtual-workspaces/edges"
)

// agentCredential is what one edge's agent runs with: the token the edge
// reconciler's identity carries, read from its Secret, and where kcp is. It
// is identity.ErrNotReady until that identity exists and kcp has issued its
// token.
func (p *Server) agentCredential(ctx context.Context, gvr schema.GroupVersionResource, cluster, name string, uid types.UID) (agentapi.Credential, error) {
	reader, _, err := p.workspace(ctx, cluster)
	if err != nil {
		return agentapi.Credential{}, err
	}
	token, err := identity.Token(ctx, reader, gvr, name, uid)
	if err != nil {
		return agentapi.Credential{}, err
	}
	credential := agentapi.Credential{
		Token:      token,
		HubURL:     p.hubExternalURL,
		CACertData: p.hubCAData,
		ClusterID:  cluster,
		Resource:   gvr.Resource,
		Name:       name,
	}
	if edgesvw.Serves(gvr.Resource, edgesvw.VerbSSHCredentials) {
		credential.SSHCredentialsPath = edgesvw.VerbPath(cluster, gvr.Resource, name, edgesvw.VerbSSHCredentials)
	}
	return credential, nil
}
