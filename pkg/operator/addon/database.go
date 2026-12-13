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

package addon

import (
	"context"
	"fmt"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"sigs.k8s.io/controller-runtime/pkg/client"

	operatorv1alpha1 "github.com/railgrid/railgrid/apis/operator/v1alpha1"
	"github.com/railgrid/railgrid/pkg/operator/dbprovision"
	"github.com/railgrid/railgrid/pkg/operator/resources"
)

// Reasons of the DatabaseReady condition.
const (
	// ReasonNoDatabase: the add-on uses no database; the condition is True.
	ReasonNoDatabase = "NoDatabase"
	// ReasonDatabaseProvided: spec.databaseSecretRef holds the URL.
	ReasonDatabaseProvided = "DatabaseProvided"
	// ReasonDatabaseProvisioned: the operator created the add-on's role
	// and database.
	ReasonDatabaseProvisioned = "DatabaseProvisioned"
	// ReasonDatabaseSecretNotReady: spec.databaseSecretRef names a Secret
	// or a key that is not there.
	ReasonDatabaseSecretNotReady = "DatabaseSecretNotReady"
	// ReasonAdminDatabaseNotReady: the Platform's admin URL, which the
	// add-on's database is created with, is missing or unusable.
	ReasonAdminDatabaseNotReady = dbprovision.ReasonAdminDatabaseNotReady
	// ReasonDatabaseProvisioning and ReasonDatabaseProvisioningFailed: the
	// Job that creates the role and the database.
	ReasonDatabaseProvisioning       = dbprovision.ReasonDatabaseProvisioning
	ReasonDatabaseProvisioningFailed = dbprovision.ReasonDatabaseProvisioningFailed
)

// reconcileDatabase sets DatabaseReady and, for an add-on with a database,
// p.database: the URL in spec.databaseSecretRef when given, otherwise the
// add-on's own role and database on the Platform's Postgres.
func (r *Reconciler) reconcileDatabase(ctx context.Context, p *pass) (step, error) {
	const condition = operatorv1alpha1.PlatformAddonConditionDatabaseReady
	addon := p.addon

	if p.entry.Database == nil {
		if addon.Spec.DatabaseSecretRef != nil {
			return p.unsatisfied(condition, ReasonInvalidSpec, fmt.Sprintf(
				"The %s add-on has no database: remove spec.databaseSecretRef", addon.Name)), nil
		}
		return p.satisfied(condition, ReasonNoDatabase, fmt.Sprintf("The %s add-on uses no database", addon.Name)), nil
	}

	if ref := addon.Spec.DatabaseSecretRef; ref != nil {
		secret := &corev1.Secret{}
		err := r.client.Get(ctx, client.ObjectKey{Namespace: addon.Namespace, Name: ref.Name}, secret)
		if err != nil && !apierrors.IsNotFound(err) {
			return step{}, err
		}
		if len(secret.Data[ref.Key]) == 0 {
			return p.unsatisfied(condition, ReasonDatabaseSecretNotReady, fmt.Sprintf(
				"Secret %s has no database URL under %q (spec.databaseSecretRef)", ref.Name, ref.Key)), nil
		}
		p.database = &corev1.SecretKeySelector{LocalObjectReference: corev1.LocalObjectReference{Name: ref.Name}, Key: ref.Key}
		return p.satisfied(condition, ReasonDatabaseProvided, fmt.Sprintf("The database URL is in Secret %s", ref.Name)), nil
	}

	// The add-on's own role and database on the Platform's Postgres.
	result, err := dbprovision.Provision(ctx, r.jobs(), dbprovision.Request{
		Platform:     p.platform,
		Owner:        addon,
		Identifier:   databaseIdentifier(addon),
		SecretName:   resources.AddonDatabaseSecretName(addon),
		SecretLabels: resources.AddonLabels(addon),
		JobLabels:    jobLabels(addon, componentDatabase),
		JobName:      func(hash string) string { return resources.AddonDatabaseJobName(addon, hash) },
	})
	if err != nil {
		return step{}, err
	}
	if result.Ready {
		p.database = result.Database
		return p.satisfied(condition, ReasonDatabaseProvisioned, result.Message), nil
	}
	s := p.unsatisfied(condition, result.Reason, result.Message)
	s.after = result.After
	return s, nil
}

// databaseIdentifier is the name of the add-on's role and of its database:
// <platform>_<add-on> in lower case letters, digits and underscores. The
// Platform is part of it so that two Platforms can share one external
// Postgres.
func databaseIdentifier(addon *operatorv1alpha1.PlatformAddon) string {
	return dbprovision.Identifier(addon.Spec.PlatformRef.Name + "_" + addon.Name)
}
