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

// Package platform is the Platform controller. It does no work of its own:
// it runs four sub-reconcilers in a fixed order and writes the Platform's
// status once per pass.
//
// # The contract of a sub-reconciler
//
// The order is identity, kcp, database, hub. Each implements SubReconciler
// in its own package below this one and owns one condition and one part of
// status:
//
//	identity  IdentityReady  status.identity, status.services.dex
//	kcp       KCPReady       status.kcp, status.services.frontProxy
//	database  DatabaseReady  status.database
//	hub       HubReady       status.services.hub
//
// A sub-reconciler is given the Platform as the cache has it and changes it
// in memory only. It writes its own part of status and nothing else: not the
// conditions, which the controller sets from the Result it returns, not
// observedGeneration or version, not another sub-reconciler's part, and not
// spec or metadata. It never patches or updates the Platform. Everything else
// it does to the cluster (the objects it creates, owned by the Platform) is
// its own business.
//
// # What it may read from status
//
// A sub-reconciler runs only when every one before it returned Ready in this
// same pass. So it may read the parts of status the earlier ones own, and
// they are complete and current, not left over from an earlier pass:
//
//	kcp       reads status.identity
//	database  reads status.identity, status.kcp
//	hub       reads status.identity, status.kcp, status.database
//
// "Complete" is checked: a sub-reconciler that returns Ready must have set
// status.identity.issuerURL and clientID (identity); status.kcp.internalURL,
// externalURL and adminKubeconfigSecretRef (kcp); status.database.adminSecretRef
// (database); status.services.hub (hub). The controller fails the pass
// otherwise.
//
// It must not read the part of a later one, nor its own from an earlier
// pass as if it were a fact: status is rebuilt from the cluster every pass,
// and a durable fact that is not an owned object goes into status only
// through the sub-reconciler that owns the field.
//
// # Ready means the next one can start
//
// A sub-reconciler reports Ready when the ones after it can do their work,
// which is not always when its component answers. With embedded kcp the hub
// is the process that runs kcp, and the hub comes last: there kcp reports
// Ready once the hub can be started (it has resolved the names and addresses
// in status.kcp), and the admin kubeconfig Secret that status names appears
// only after the hub is up. Whoever needs kcp to answer, an add-on's init
// for one, waits for the Platform's aggregate Ready condition, which
// includes HubReady.
//
// # When a sub-reconciler is not ready
//
// The ones after it do not run in that pass. Their conditions become Unknown
// with reason Blocked, and what they wrote to status earlier stays as it is.
// The Platform's Ready condition is False.
//
// # Being reconciled again
//
// The controller reconciles a Platform when it changes, when a Deployment,
// StatefulSet, Service, ConfigMap or Job it owns changes, and when any
// Secret in its namespace changes (owned or referenced by spec). A
// sub-reconciler that depends on another kind adds the watch in Setup. For
// what cannot be watched, such as an external issuer, it returns a
// RequeueAfter in its Result.
package platform
