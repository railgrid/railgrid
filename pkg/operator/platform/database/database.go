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

// Package database is the Platform sub-reconciler for the Postgres the
// add-ons get their databases from. It owns the DatabaseReady condition and
// status.database; the contract it implements is in the documentation of
// package platform.
//
// # What it hands on
//
// status.database.adminSecretRef names one key of a Secret in the Platform's
// namespace that holds a postgres:// URL of a role that may create databases
// and roles. That reference is the whole contract with the PlatformAddon
// controller, which creates one database and one role per add-on with it.
// This package creates no database and no role, and never connects to
// Postgres.
//
// # Managed (spec.database.managed, the default)
//
// The operator runs Postgres itself: a StatefulSet of ONE replica on ONE
// volume, a ClusterIP Service in front of it and an admin Secret, all owned
// by the Platform. It is not highly available, it is not replicated and
// NOTHING BACKS IT UP: losing the volume loses every add-on's data, and the
// database is down whenever its pod is. It is for evaluation and small
// installations; anything that matters uses spec.database.external.
//
// The admin Secret holds the superuser's password under
// resources.PostgresPasswordKey and the admin URL under
// resources.DatabaseURLKey:
//
//	postgres://postgres:<password>@<service>.<namespace>.svc:5432/postgres?sslmode=disable
//
// The role is the image's superuser "postgres", the database its default
// "postgres", and sslmode is disable because the server is given no
// certificate; the connection stays inside the cluster.
//
// The password is generated once and exists nowhere but in that Secret.
// Postgres takes it only when it initializes an empty volume, so a new one
// could never be made to match a volume that already has data: when the
// Secret is gone and the volume is still there, the sub-reconciler reports
// AdminSecretLost and generates nothing. An administrator who writes the
// Secret before the Platform exists, with a password of their own, has it
// adopted.
//
// The volume is the StatefulSet's volume claim, data-<statefulset>-0. It is
// not owned by the Platform and stays when the StatefulSet or the Platform
// is deleted, which is also why a Platform created again under the same name
// needs the old admin Secret back, or the old claim deleted. A StatefulSet's
// volume claim cannot be changed, so spec.database.managed.storage and
// storageClassName are read when the StatefulSet is created and a later
// change is reported in the condition's message instead of applied.
//
// The image is resources.PostgresImage (spec.images["postgres"], else
// spec.database.managed.image) and the container's resources are
// spec.database.managed.resources. The container runs as UID and GID 999,
// the postgres user of the official Debian-based image; the image must be
// able to run as that user. Its probes run pg_isready over TCP: while Postgres initializes
// a new volume it runs a temporary server on the Unix socket only, and a
// probe on the socket would report that one as ready.
//
// # External (spec.database.external)
//
// The Secret key the spec names holds the admin URL. The sub-reconciler
// checks that the Secret and the key exist and that the value is a postgres
// URL with a host and a user. It opens no connection: whether the server
// answers and the role may create databases shows when an add-on's database
// is provisioned.
//
// # From managed to external
//
// status.database.adminSecretRef moves to the external Secret and nothing
// else happens. The managed StatefulSet, Service, admin Secret and volume
// claim are left exactly as they are, running and with their data: deleting
// or stopping a database because a field changed would be a silent data
// loss, and the add-ons' databases are not copied to the external server by
// anyone. The DatabaseReady condition's message names what is left for the
// administrator to delete. Going back to managed picks the same objects up
// again, with the same password.
package database

import (
	"context"
	"fmt"
	"net/url"
	"strings"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/types"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/builder"

	operatorv1alpha1 "github.com/railgrid/railgrid/apis/operator/v1alpha1"
	"github.com/railgrid/railgrid/pkg/operator/platform"
	"github.com/railgrid/railgrid/pkg/operator/resources"
)

// Reasons of the DatabaseReady condition when it is not True.
const (
	// ReasonAdminSecretNotFound: the Secret spec.database.external names
	// does not exist.
	ReasonAdminSecretNotFound = "AdminSecretNotFound"

	// ReasonAdminSecretKeyMissing: the admin Secret exists without the key
	// that is read from it, or with an empty one.
	ReasonAdminSecretKeyMissing = "AdminSecretKeyMissing"

	// ReasonAdminURLInvalid: the value of the external admin Secret's key
	// is not a postgres URL.
	ReasonAdminURLInvalid = "AdminURLInvalid"

	// ReasonAdminSecretLost: the managed Postgres has a volume and its
	// admin Secret, the only copy of the password, is gone.
	ReasonAdminSecretLost = "AdminSecretLost"

	// ReasonPostgresNotReady: the managed Postgres has no ready replica
	// yet.
	ReasonPostgresNotReady = "PostgresNotReady"
)

// reconciler is the database sub-reconciler.
type reconciler struct {
	deps platform.Dependencies
}

// New returns the database sub-reconciler.
func New(deps platform.Dependencies) platform.SubReconciler {
	return &reconciler{deps: deps}
}

// Setup adds no watch: the Platform controller's own cover the StatefulSet
// and Service this sub-reconciler creates and every Secret in the namespace,
// the administrator's external one included.
func (r *reconciler) Setup(mgr ctrl.Manager, b *builder.Builder) error {
	return nil
}

// Reconcile runs the managed Postgres or checks the external one, and names
// the admin Secret in status.database.
func (r *reconciler) Reconcile(ctx context.Context, p *operatorv1alpha1.Platform) (platform.Result, error) {
	if p.Spec.Database.External != nil {
		return r.reconcileExternal(ctx, p)
	}
	return r.reconcileManaged(ctx, p)
}

// reconcileExternal checks the admin Secret the spec names, without
// connecting to the server its URL is of.
func (r *reconciler) reconcileExternal(ctx context.Context, p *operatorv1alpha1.Platform) (platform.Result, error) {
	ref := p.Spec.Database.External.AdminSecretRef

	// A reference that does not hold up is not handed on.
	p.Status.Database = nil

	var secret corev1.Secret
	if err := r.deps.Client.Get(ctx, types.NamespacedName{Namespace: p.Namespace, Name: ref.Name}, &secret); err != nil {
		if apierrors.IsNotFound(err) {
			return platform.NotReady(ReasonAdminSecretNotFound, fmt.Sprintf(
				"Secret %s/%s, named by spec.database.external.adminSecretRef, does not exist", p.Namespace, ref.Name)), nil
		}
		return platform.Result{}, fmt.Errorf("reading Secret %s/%s: %w", p.Namespace, ref.Name, err)
	}
	value, ok := secret.Data[ref.Key]
	if !ok || len(value) == 0 {
		return platform.NotReady(ReasonAdminSecretKeyMissing, fmt.Sprintf(
			"Secret %s/%s has no value under key %q, named by spec.database.external.adminSecretRef", p.Namespace, ref.Name, ref.Key)), nil
	}
	if problem := validateAdminURL(string(value)); problem != "" {
		return platform.NotReady(ReasonAdminURLInvalid, fmt.Sprintf(
			"Key %q of Secret %s/%s is not a postgres admin URL: %s", ref.Key, p.Namespace, ref.Name, problem)), nil
	}

	p.Status.Database = &operatorv1alpha1.PlatformDatabaseStatus{
		AdminSecretRef: &operatorv1alpha1.SecretKeyReference{Name: ref.Name, Key: ref.Key},
	}

	message, err := r.leftoverMessage(ctx, p)
	if err != nil {
		return platform.Result{}, err
	}
	result := platform.Ready()
	result.Message = message
	return result, nil
}

// validateAdminURL says what keeps value from being a postgres URL an
// add-on's database can be provisioned with; empty when nothing does. What
// it returns goes into a condition, so it never repeats any part of the
// value: the URL carries a password, and so does url.Parse's error.
func validateAdminURL(value string) string {
	if strings.TrimSpace(value) != value {
		return "the value has leading or trailing whitespace (a trailing newline, often)"
	}
	u, err := url.Parse(value)
	if err != nil {
		return "it does not parse as a URL"
	}
	switch {
	case u.Scheme != "postgres" && u.Scheme != "postgresql":
		return "its scheme must be postgres or postgresql"
	case u.Hostname() == "":
		return "it has no host"
	case u.User == nil || u.User.Username() == "":
		return "it has no user"
	}
	return ""
}

// leftoverMessage is the message of a Ready external database: empty, or
// what a managed Postgres from before the switch left in the namespace.
func (r *reconciler) leftoverMessage(ctx context.Context, p *operatorv1alpha1.Platform) (string, error) {
	name := resources.PostgresStatefulSetName(p)
	var sts appsv1.StatefulSet
	if err := r.deps.Client.Get(ctx, types.NamespacedName{Namespace: p.Namespace, Name: name}, &sts); err != nil {
		if apierrors.IsNotFound(err) {
			return "", nil
		}
		return "", fmt.Errorf("reading StatefulSet %s/%s: %w", p.Namespace, name, err)
	}
	return fmt.Sprintf("Using the external Postgres. The managed Postgres from before is no longer used and was left running with its data, "+
		"which was not copied: StatefulSet %s, Service %s, Secret %s and PersistentVolumeClaim %s in namespace %s. Delete them once nothing in them is needed",
		name, resources.PostgresServiceName(p), resources.PostgresAdminSecretName(p), volumeClaimName(p), p.Namespace), nil
}
