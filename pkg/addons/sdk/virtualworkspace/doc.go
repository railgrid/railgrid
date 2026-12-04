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

// Package virtualworkspace is an add-on's server: a kcp virtual-workspace
// root API server, the same kind the hub serves its own virtual workspaces
// from, with the virtual workspaces an add-on needs.
//
//   - Workspaces serves what kcp forwards to the add-on: the verbs of its API
//     (custom subresources, /clusters/<cluster>/apis/<group>/<version>/
//     <resource>/<name>/<verb>) and its workspace resources (mcp). The
//     framework's chain decides who the request is from and whether they may,
//     the way any Kubernetes API server does, and hands the handler a
//     request whose cluster, caller and RequestInfo are in its context.
//   - Handler serves a path the add-on authenticates itself: the endpoint
//     agents dial, the micro-frontend, an OAuth callback, a webhook.
//
// Who a caller is, is asked of kcp, in the workspace the request is for: a
// TokenReview of the request's bearer. kcp forwards a caller's own bearer;
// when it has none to forward it presents its own credential and names the
// caller in X-Remote-User, X-Remote-Group and X-Remote-Extra-*, which are
// believed from kcp (system:masters) and from nobody else. Whether they may,
// is a SubjectAccessReview there: for the verb itself, and for reading the
// object it is on. kcp checks the first before it forwards; it is checked
// again here because the add-on's port is reachable by others too.
//
// The add-on asks as itself, through its APIExport's virtual workspace, which
// is why every add-on's export claims tokenreviews and subjectaccessreviews.
package virtualworkspace
