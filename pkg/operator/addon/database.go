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
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/url"
	"strings"

	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client"

	operatorv1alpha1 "github.com/railgrid/railgrid/apis/operator/v1alpha1"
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
	ReasonAdminDatabaseNotReady = "AdminDatabaseNotReady"
	// ReasonDatabaseProvisioning and ReasonDatabaseProvisioningFailed: the
	// Job that creates the role and the database.
	ReasonDatabaseProvisioning       = "DatabaseProvisioning"
	ReasonDatabaseProvisioningFailed = "DatabaseProvisioningFailed"
)

const (
	// databasePasswordKey holds the add-on role's password in the add-on's
	// database Secret, next to the URL that contains it: the provisioning
	// Job reads the password alone.
	databasePasswordKey = "password"

	// postgresUID is the postgres user of the official image, which has a
	// home directory there. psql runs as any user; this one exists.
	postgresUID = 999

	// maxIdentifierLength is the longest name Postgres keeps: a longer one
	// is cut without a word.
	maxIdentifierLength = 63
)

// provisionScript creates the add-on's role and database, or brings existing
// ones to the same state. psql reads it from standard input; the three names
// and the password come from the environment (\getenv, psql 15 and later) and
// are quoted by psql (:"name" as an identifier, :'name' as a literal) or by
// the server (format's %I), never by this text.
//
// The admin role is made a member of the add-on's role because an admin that
// is not a superuser may only give a database to a role it is a member of.
// Connecting is taken from PUBLIC so that one add-on's role cannot open
// another's database.
const provisionScript = `\set ON_ERROR_STOP on
\getenv role ADDON_ROLE
\getenv db ADDON_DATABASE
\getenv pass ADDON_PASSWORD
SELECT format('CREATE ROLE %I LOGIN', :'role') WHERE NOT EXISTS (SELECT FROM pg_catalog.pg_roles WHERE rolname = :'role') \gexec
ALTER ROLE :"role" WITH LOGIN PASSWORD :'pass';
SELECT format('GRANT %I TO CURRENT_USER', :'role') WHERE NOT pg_catalog.pg_has_role(CURRENT_USER, :'role', 'MEMBER') \gexec
SELECT format('CREATE DATABASE %I OWNER %I', :'db', :'role') WHERE NOT EXISTS (SELECT FROM pg_catalog.pg_database WHERE datname = :'db') \gexec
ALTER DATABASE :"db" OWNER TO :"role";
REVOKE ALL ON DATABASE :"db" FROM PUBLIC;
`

// provisionCommand runs psql on the script. The admin URL reaches psql from
// the Job's environment, which takes it from the Platform's Secret: it is in
// no object the operator writes. -X keeps psql from reading a psqlrc.
var provisionCommand = []string{"sh", "-ec", "exec psql -X --quiet --dbname=\"$ADMIN_DATABASE_URL\" --file=- <<'EOSQL'\n" + provisionScript + "EOSQL\n"}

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

	return r.provisionDatabase(ctx, p)
}

// provisionDatabase gives the add-on its own role and database on the
// Platform's Postgres: a Secret with the add-on's URL and a password
// generated once, and a Job, keyed by a hash of its inputs, that makes the
// server agree with the Secret.
func (r *Reconciler) provisionDatabase(ctx context.Context, p *pass) (step, error) {
	const condition = operatorv1alpha1.PlatformAddonConditionDatabaseReady
	addon, platform := p.addon, p.platform

	if platform.Status.Database == nil || platform.Status.Database.AdminSecretRef == nil {
		return p.unsatisfied(condition, ReasonAdminDatabaseNotReady, fmt.Sprintf(
			"Platform %s reports no database to create the add-on's in", platform.Name)), nil
	}
	adminRef := platform.Status.Database.AdminSecretRef
	adminSecret := &corev1.Secret{}
	err := r.client.Get(ctx, client.ObjectKey{Namespace: addon.Namespace, Name: adminRef.Name}, adminSecret)
	if err != nil && !apierrors.IsNotFound(err) {
		return step{}, err
	}
	// The admin URL carries a password, and so does the error of parsing
	// it: neither is ever part of a message.
	admin, err := url.Parse(strings.TrimSpace(string(adminSecret.Data[adminRef.Key])))
	if err != nil || (admin.Scheme != "postgres" && admin.Scheme != "postgresql") || admin.Host == "" {
		return p.unsatisfied(condition, ReasonAdminDatabaseNotReady, fmt.Sprintf(
			"Secret %s has no postgres:// URL with a host under %q", adminRef.Name, adminRef.Key)), nil
	}

	name := databaseIdentifier(addon)
	secretName := resources.AddonDatabaseSecretName(addon)
	password, err := r.ensureDatabaseSecret(ctx, addon, secretName, func(password string) string {
		// The add-on's URL is the admin's with another user, password and
		// database: the host, the port and every parameter (sslmode, a CA)
		// are the server's and stay.
		own := *admin
		own.User = url.UserPassword(name, password)
		own.Path, own.RawPath = "/"+name, ""
		return own.String()
	})
	if err != nil {
		return step{}, err
	}

	// The Platform's own Postgres image, so that the client is the
	// server's version.
	image := resources.PostgresImage(platform)
	passwordSum := sha256.Sum256([]byte(password))
	hash, err := hashOf(map[string]any{
		"image":    image,
		"admin":    adminRef,
		"host":     admin.Host,
		"name":     name,
		"password": hex.EncodeToString(passwordSum[:]),
		"command":  provisionCommand,
	})
	if err != nil {
		return step{}, err
	}

	job := &batchv1.Job{
		ObjectMeta: metav1.ObjectMeta{
			Namespace: addon.Namespace,
			Name:      resources.AddonDatabaseJobName(addon, hash),
			Labels:    jobLabels(addon, componentDatabase),
		},
		Spec: batchv1.JobSpec{
			BackoffLimit: ptr.To[int32](jobBackoffLimit),
			Template: corev1.PodTemplateSpec{
				ObjectMeta: metav1.ObjectMeta{Labels: jobLabels(addon, componentDatabase)},
				Spec: corev1.PodSpec{
					RestartPolicy:                corev1.RestartPolicyNever,
					AutomountServiceAccountToken: ptr.To(false),
					SecurityContext:              restrictedPodSecurityContext(postgresUID),
					Containers: []corev1.Container{{
						Name:    "provision",
						Image:   image,
						Command: provisionCommand,
						Env: []corev1.EnvVar{
							{Name: "ADMIN_DATABASE_URL", ValueFrom: secretKey(adminRef.Name, adminRef.Key)},
							// An admin URL that names no database
							// would have psql look for one called
							// like its user.
							{Name: "PGDATABASE", Value: "postgres"},
							{Name: "ADDON_ROLE", Value: name},
							{Name: "ADDON_DATABASE", Value: name},
							{Name: "ADDON_PASSWORD", ValueFrom: secretKey(secretName, databasePasswordKey)},
						},
						SecurityContext: restrictedContainerSecurityContext(),
						// The pod's log is not copied into its status:
						// psql quotes the statement an error is in, and
						// one statement has the password.
						TerminationMessagePolicy: corev1.TerminationMessageReadFile,
					}},
				},
			},
		},
	}
	outcome, err := r.runJob(ctx, addon, componentDatabase, job, false)
	if err != nil {
		return step{}, err
	}
	switch outcome.phase {
	case jobSucceeded:
		p.database = &corev1.SecretKeySelector{
			LocalObjectReference: corev1.LocalObjectReference{Name: secretName}, Key: resources.DatabaseURLKey,
		}
		return p.satisfied(condition, ReasonDatabaseProvisioned, fmt.Sprintf(
			"Database %s exists; its URL is in Secret %s", name, secretName)), nil
	case jobFailed:
		s := p.unsatisfied(condition, ReasonDatabaseProvisioningFailed, outcome.message)
		s.after = outcome.after
		return s, nil
	default:
		return p.unsatisfied(condition, ReasonDatabaseProvisioning, outcome.message), nil
	}
}

// ensureDatabaseSecret keeps the add-on's database Secret: the role's
// password, generated when the Secret is first made and never again, and the
// URL urlFor builds from it. It returns the password.
func (r *Reconciler) ensureDatabaseSecret(ctx context.Context, addon *operatorv1alpha1.PlatformAddon, name string, urlFor func(password string) string) (string, error) {
	secret := &corev1.Secret{}
	err := r.client.Get(ctx, client.ObjectKey{Namespace: addon.Namespace, Name: name}, secret)
	if apierrors.IsNotFound(err) {
		password, err := generatePassword()
		if err != nil {
			return "", err
		}
		secret = &corev1.Secret{
			ObjectMeta: metav1.ObjectMeta{Namespace: addon.Namespace, Name: name, Labels: resources.AddonLabels(addon)},
			Type:       corev1.SecretTypeOpaque,
			Data: map[string][]byte{
				databasePasswordKey:      []byte(password),
				resources.DatabaseURLKey: []byte(urlFor(password)),
			},
		}
		if err := resources.SetOwner(addon, secret, r.scheme); err != nil {
			return "", err
		}
		return password, r.client.Create(ctx, secret)
	}
	if err != nil {
		return "", err
	}

	password := string(secret.Data[databasePasswordKey])
	// A Secret of that name that was there before the add-on, and that no
	// other controller holds, is adopted, so that it goes with the add-on
	// like one this controller made. One another controller holds (an
	// external-secrets operator's) stays that controller's.
	changed := false
	if metav1.GetControllerOf(secret) == nil {
		if err := resources.SetOwner(addon, secret, r.scheme); err != nil {
			return "", err
		}
		changed = true
	}
	if password == "" {
		// A Secret without the password is not one this controller left:
		// it is completed, and the Job sets the role's password to match.
		if password, err = generatePassword(); err != nil {
			return "", err
		}
		changed = true
	}
	if want := urlFor(password); string(secret.Data[resources.DatabaseURLKey]) != want || changed {
		if secret.Data == nil {
			secret.Data = map[string][]byte{}
		}
		secret.Data[databasePasswordKey] = []byte(password)
		secret.Data[resources.DatabaseURLKey] = []byte(want)
		if err := r.client.Update(ctx, secret); err != nil {
			return "", err
		}
	}
	return password, nil
}

// generatePassword is 24 random bytes in hex: nothing in it needs escaping in
// a URL or in SQL.
func generatePassword() (string, error) {
	raw := make([]byte, 24)
	if _, err := rand.Read(raw); err != nil {
		return "", fmt.Errorf("generating a database password: %w", err)
	}
	return hex.EncodeToString(raw), nil
}

// databaseIdentifier is the name of the add-on's role and of its database:
// <platform>_<add-on> in lower case letters, digits and underscores. The
// Platform is part of it so that two Platforms can share one external
// Postgres.
func databaseIdentifier(addon *operatorv1alpha1.PlatformAddon) string {
	raw := addon.Spec.PlatformRef.Name + "_" + addon.Name
	name := strings.Map(func(c rune) rune {
		switch {
		case c >= 'a' && c <= 'z', c >= '0' && c <= '9', c == '_':
			return c
		case c >= 'A' && c <= 'Z':
			return c + ('a' - 'A')
		}
		return '_'
	}, raw)
	if len(name) <= maxIdentifierLength {
		return name
	}
	sum := sha256.Sum256([]byte(raw))
	tail := hex.EncodeToString(sum[:])[:8]
	return name[:maxIdentifierLength-len(tail)-1] + "_" + tail
}

func secretKey(name, key string) *corev1.EnvVarSource {
	return &corev1.EnvVarSource{SecretKeyRef: &corev1.SecretKeySelector{
		LocalObjectReference: corev1.LocalObjectReference{Name: name}, Key: key,
	}}
}
