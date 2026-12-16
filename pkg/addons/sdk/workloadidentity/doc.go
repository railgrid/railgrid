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

// Package workloadidentity gives each object of an add-on's kind (an Agent,
// a Project) an identity of its own in the workspace it is in: a
// ServiceAccount, owned by the object and gone with it.
//
// What that identity may do is plain RBAC on the ServiceAccount. Some of it
// the add-on writes: the use of what the object names (the Models an Agent
// runs on, the ToolConnections it calls, the edge its harness runs on), by
// name, kept in step with the object. Everything else is written by the
// workspace's users with their own credentials, so kcp's escalation check
// applies to it. It does four things:
//
//   - Setup registers a reconciler that keeps the ServiceAccount of every
//     object and records its namespace and name on the object's status, where
//     the users who write further bindings read it.
//   - With Options.Uses, the same reconciler keeps one ClusterRole and one
//     ClusterRoleBinding per object, both named like its ServiceAccount, that
//     grant the ServiceAccount exactly the Grants Uses reads off the object:
//     created with it, rewritten when it names something else (a Model
//     swapped leaves the role, its successor enters), put back when edited by
//     hand. Every rule names its objects (resourceNames); a grant that names
//     none is no rule. The one exception is FindAddons, get and list on the
//     workspace's APIBindings, so a turn can find the add-ons bound there:
//     the bindings are not something the object names, and reading them
//     tells which add-ons there are and nothing more. A Grant with Role set
//     binds a ClusterRole the hub keeps instead (WorkspaceAccess: read
//     access to the add-ons bound in the workspace, and their tools;
//     WorkspaceTools: every verb of them), with a
//     ClusterRoleBinding of its own per role; one no longer asked for is
//     emptied, since the add-on deletes nothing. Apart from those bindings
//     the add-on writes this one role and binding per object and no others.
//     Identities.Permissions says whether the grant is written and in force.
//   - Identities.Mint hands out a short-lived token for it (a TokenRequest),
//     which the add-on calls kcp with, as the object. Tokens are never stored.
//   - Identities.CanUse asks kcp whether the identity may "use" an object,
//     a Model or a ToolConnection, say, whoever granted it.
//
// The ServiceAccount is named after the object and its UID (Name). RBAC
// subjects carry no UID, so an object deleted and recreated under the same
// name gets a new ServiceAccount, and a new role and binding, with nothing a
// person bound to its predecessor: it never inherits its predecessor's
// grants. The old ones are garbage collected by kcp, through their owner
// references, when the old object goes. Nothing here deletes anything, so
// nothing depends on the add-on running for an object to be deleted. The
// role grants by name, not by UID, so a Model deleted and created again
// under its name is usable again with nothing done.
//
// The add-on writes the role and binding as itself, through its export's
// virtual workspace. kcp forwards such a write as the add-on with a warrant
// of a workspace admin, so its escalation check passes there: what the
// add-on may grant is bounded by its claims (only objects carrying its
// label) and by this package (only what the object names, by name, plus
// FindAddons and hub-kept Role bindings such as WorkspaceAccess). Whoever
// may create an object of the kind may therefore have its ServiceAccount
// granted the use of whatever it names and its configured workspace role.
//
// The APIExport claims:
//
//	spec:
//	  permissionClaims:
//	  # The ServiceAccounts of its objects, and no others: every one carries
//	  # railgrid.ai/owner: <add-on>. list and watch are the reconciler's
//	  # watch; update repairs one whose labels or owner were edited by hand.
//	  # No delete: kcp's garbage collector removes them with their owner.
//	  - resource: serviceaccounts
//	    verbs: [get, list, watch, create, update]
//	    defaultSelector:
//	      matchLabels:
//	        railgrid.ai/owner: <add-on>
//	  # Minting a token. kcp admits it only for a ServiceAccount the claim
//	  # above reaches; for any other it is NotFound. A subresource claim takes
//	  # no selector of its own.
//	  - resource: serviceaccounts/token
//	    verbs: [create]
//	  # CanUse.
//	  - group: authorization.k8s.io
//	    resource: subjectaccessreviews
//	    verbs: [create]
//	  # With Options.Uses: the role and binding of each object, and no
//	  # others. No delete here either.
//	  - group: rbac.authorization.k8s.io
//	    resource: clusterroles
//	    verbs: [get, list, watch, create, update]
//	    defaultSelector:
//	      matchLabels:
//	        railgrid.ai/owner: <add-on>
//	  - group: rbac.authorization.k8s.io
//	    resource: clusterrolebindings
//	    verbs: [get, list, watch, create, update]
//	    defaultSelector:
//	      matchLabels:
//	        railgrid.ai/owner: <add-on>
//
// No secrets (tokens come from TokenRequest, not from a token Secret). The
// ServiceAccounts go in the default namespace, which every kcp workspace
// has, so no namespaces claim either.
package workloadidentity
