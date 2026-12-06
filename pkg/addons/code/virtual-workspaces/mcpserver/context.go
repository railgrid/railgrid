/*
Copyright 2026 The Railgrid Authors.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0
*/

package mcpserver

import (
	"net/http"

	"k8s.io/apiserver/pkg/authentication/user"

	"github.com/railgrid/railgrid/pkg/addons/sdk/virtualworkspace"
)

// identity is what each tool handler closes over so it can act on the caller's
// behalf, as the add-on's server handed the request on: the workspace's kcp
// logical-cluster ID and who the caller is, as kcp named them: every kcp
// call is made as them. There is no
// add-on-wide identity here and no fallback.
//
// The cluster is also the scope key for the transient commit-bundle staging
// store, the same key the RepositoryCommit controller reconciles under
// (req.ClusterName).
type identity struct {
	clusterID string
	user      string
	caller    user.Info
}

func identityFromRequest(r *http.Request) identity {
	var ident identity
	if req, ok := virtualworkspace.RequestFrom(r.Context()); ok {
		ident.clusterID = req.Cluster
	}
	if caller, ok := virtualworkspace.CallerFrom(r.Context()); ok {
		ident.user = caller.GetName()
		ident.caller = caller
	}
	return ident
}
