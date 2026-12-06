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
// from, serving one virtual workspace: Workspaces, what kcp forwards to the
// add-on. That is the verbs of its API (custom subresources,
// /clusters/<cluster>/apis/<group>/<version>/<resource>/<name>/<verb>), its
// workspace resources (mcp) and its micro-frontend (ui). The framework's
// chain decides who the request is from and whether they may, the way any
// Kubernetes API server does, and hands the handler a request whose cluster,
// caller and RequestInfo are in its context. Nothing reaches an add-on any
// other way: every route is an APIExport resource, reached through kcp.
//
// Who a caller is, kcp says: it names them in X-Remote-User, X-Remote-Group
// and X-Remote-Extra-*, and hands on no credential, neither the caller's nor
// one of its own. Those headers are believed over a connection presenting
// kcp's client certificate (Options.ClientCAFile) and over no other, so an
// add-on serves TLS. Anyone else who reaches the add-on's address speaks for
// themselves, with a bearer that is reviewed in the workspace the request is
// for. Whether the caller may, is a SubjectAccessReview there: for the verb
// itself, and for reading the object it is on. kcp checks the first before it
// forwards; it is checked again here because the add-on's port is reachable
// by others too.
//
// An add-on that acts for the caller in their workspace has no token of
// theirs to do it with. It asks kcp as itself to be taken for them
// (CallerConfig): the hub lets a bound add-on's server impersonate in the
// workspace that bound it, and kcp keeps the result inside that workspace.
//
// The add-on asks as itself, through its APIExport's virtual workspace, which
// is why every add-on's export claims tokenreviews and subjectaccessreviews.
package virtualworkspace
