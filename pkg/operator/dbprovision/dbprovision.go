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

// Package dbprovision gives a consumer of the Platform's Postgres its own
// role and database: a Secret with the consumer's URL and a password
// generated once, and a Job, keyed by a hash of its inputs, that makes the
// server agree with the Secret. Add-ons and metering are such consumers.
package dbprovision

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/url"
	"strconv"
	"strings"
	"time"

	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client"

	operatorv1alpha1 "github.com/railgrid/railgrid/apis/operator/v1alpha1"
	"github.com/railgrid/railgrid/pkg/operator/jobrunner"
	"github.com/railgrid/railgrid/pkg/operator/resources"
)

// Reasons of a database that is not provisioned yet.
const (
	// ReasonAdminDatabaseNotReady: the Platform's admin URL, which the
	// database is created with, is missing or unusable.
	ReasonAdminDatabaseNotReady = "AdminDatabaseNotReady"
	// ReasonDatabaseProvisioning and ReasonDatabaseProvisioningFailed: the
	// Job that creates the role and the database.
	ReasonDatabaseProvisioning       = "DatabaseProvisioning"
	ReasonDatabaseProvisioningFailed = "DatabaseProvisioningFailed"
)

const (
	// PasswordKey holds the role's password in the database Secret, next
	// to the URL that contains it: the provisioning Job reads the password
	// alone.
	PasswordKey = "password"

	// MaxIdentifierLength is the longest name Postgres keeps: a longer one
	// is cut without a word.
	MaxIdentifierLength = 63

	// postgresUID is the postgres user of the official image, which has a
	// home directory there. psql runs as any user; this one exists.
	postgresUID = 999
)

// provisionScript creates the role and the database, or brings existing ones
// to the same state. psql reads it from standard input; the three names and
// the password come from the environment (\getenv, psql 15 and later) and
// are quoted by psql (:"name" as an identifier, :'name' as a literal) or by
// the server (format's %I), never by this text.
//
// The admin role is made a member of the consumer's role because an admin
// that is not a superuser may only give a database to a role it is a member
// of. Connecting is taken from PUBLIC so that one consumer's role cannot open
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

// connectWait is how many times, a second apart, the Job asks Postgres
// whether it accepts a connection before psql runs anyway and reports why it
// cannot. Each pg_isready gives up after one second (-t 1): where a policy
// drops rather than refuses, its default three would make the wait minutes.
const connectWait = 30

// provisionCommand waits for Postgres to accept a connection, then runs psql
// on the script. The wait is for the pod, not the server: under a
// NetworkPolicy the network-policy controller admits a new pod's address a
// moment after the pod starts, and until then Postgres's node refuses it.
// psql tries once, and every Job retry is a new pod with a new address, so
// without the wait each attempt is refused the same way. The admin URL
// reaches psql from the Job's environment, which takes it from the
// Platform's Secret: it is in no object the operator writes. -X keeps psql
// from reading a psqlrc.
var provisionCommand = []string{"sh", "-ec", provisionShell}

var provisionShell = "i=0\n" +
	"until pg_isready -q -t 1 --dbname=\"$ADMIN_DATABASE_URL\"; do\n" +
	"  i=$((i+1)); [ \"$i\" -ge " + strconv.Itoa(connectWait) + " ] && break\n" +
	"  sleep 1\n" +
	"done\n" +
	"exec psql -X --quiet --dbname=\"$ADMIN_DATABASE_URL\" --file=- <<'EOSQL'\n" + provisionScript + "EOSQL\n"

// Request is one consumer's database.
type Request struct {
	// Platform is the Platform whose Postgres the database is made on:
	// status.database.adminSecretRef and its Postgres image.
	Platform *operatorv1alpha1.Platform
	// Owner owns the Secret and the Job, in the Platform's namespace.
	Owner client.Object
	// Identifier is the name of the role and of the database, from
	// Identifier.
	Identifier string
	// SecretName is the Secret the URL and the password are kept in, and
	// SecretLabels its labels.
	SecretName   string
	SecretLabels map[string]string
	// JobLabels label the Job and its pod, and select the owner's
	// provisioning Jobs: they carry no app.kubernetes.io/name, which the
	// owner's own workloads select on.
	JobLabels map[string]string
	// JobName names the Job for the inputs that hash to its argument.
	JobName func(hash string) string
}

// Result is where the database stands.
type Result struct {
	// Ready is true once the role and the database exist; Database then
	// names the URL.
	Ready    bool
	Database *corev1.SecretKeySelector
	// Reason and Message describe it: what is waited for, or, when Ready,
	// where the URL is.
	Reason  string
	Message string
	// After, for a failed Job, is when it is run again.
	After time.Duration
}

// Provision gives req's consumer its own role and database on the Platform's
// Postgres.
func Provision(ctx context.Context, jobs jobrunner.Runner, req Request) (Result, error) {
	platform := req.Platform
	namespace := req.Owner.GetNamespace()

	if platform.Status.Database == nil || platform.Status.Database.AdminSecretRef == nil {
		return Result{Reason: ReasonAdminDatabaseNotReady, Message: fmt.Sprintf(
			"Platform %s reports no database to create one in", platform.Name)}, nil
	}
	adminRef := platform.Status.Database.AdminSecretRef
	adminSecret := &corev1.Secret{}
	err := jobs.Client.Get(ctx, client.ObjectKey{Namespace: namespace, Name: adminRef.Name}, adminSecret)
	if err != nil && !apierrors.IsNotFound(err) {
		return Result{}, err
	}
	// The admin URL carries a password, and so does the error of parsing
	// it: neither is ever part of a message.
	admin, err := url.Parse(strings.TrimSpace(string(adminSecret.Data[adminRef.Key])))
	if err != nil || (admin.Scheme != "postgres" && admin.Scheme != "postgresql") || admin.Host == "" {
		return Result{Reason: ReasonAdminDatabaseNotReady, Message: fmt.Sprintf(
			"Secret %s has no postgres:// URL with a host under %q", adminRef.Name, adminRef.Key)}, nil
	}

	name := req.Identifier
	password, err := ensureSecret(ctx, jobs, req, func(password string) string {
		// The consumer's URL is the admin's with another user, password
		// and database: the host, the port and every parameter (sslmode, a
		// CA) are the server's and stay.
		own := *admin
		own.User = url.UserPassword(name, password)
		own.Path, own.RawPath = "/"+name, ""
		return own.String()
	})
	if err != nil {
		return Result{}, err
	}

	// The Platform's own Postgres image, so that the client is the
	// server's version.
	image := resources.PostgresImage(platform)
	passwordSum := sha256.Sum256([]byte(password))
	hash, err := jobrunner.HashOf(map[string]any{
		"image":    image,
		"admin":    adminRef,
		"host":     admin.Host,
		"name":     name,
		"password": hex.EncodeToString(passwordSum[:]),
		"command":  provisionCommand,
	})
	if err != nil {
		return Result{}, err
	}

	job := &batchv1.Job{
		ObjectMeta: metav1.ObjectMeta{
			Namespace: namespace,
			Name:      req.JobName(hash),
			Labels:    req.JobLabels,
		},
		Spec: batchv1.JobSpec{
			BackoffLimit: ptr.To[int32](jobrunner.BackoffLimit),
			Template: corev1.PodTemplateSpec{
				ObjectMeta: metav1.ObjectMeta{Labels: req.JobLabels},
				Spec: corev1.PodSpec{
					RestartPolicy:                corev1.RestartPolicyNever,
					AutomountServiceAccountToken: ptr.To(false),
					SecurityContext:              resources.RestrictedPodSecurityContext(postgresUID),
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
							{Name: "ADDON_PASSWORD", ValueFrom: secretKey(req.SecretName, PasswordKey)},
						},
						SecurityContext: resources.RestrictedContainerSecurityContext(),
						// The pod's log is not copied into its status:
						// psql quotes the statement an error is in, and
						// one statement has the password.
						TerminationMessagePolicy: corev1.TerminationMessageReadFile,
					}},
				},
			},
		},
	}
	outcome, err := jobs.Run(ctx, req.Owner, req.JobLabels, job, false)
	if err != nil {
		return Result{}, err
	}
	switch outcome.Phase {
	case jobrunner.Succeeded:
		return Result{
			Ready:    true,
			Database: &corev1.SecretKeySelector{LocalObjectReference: corev1.LocalObjectReference{Name: req.SecretName}, Key: resources.DatabaseURLKey},
			Message:  fmt.Sprintf("Database %s exists; its URL is in Secret %s", name, req.SecretName),
		}, nil
	case jobrunner.Failed:
		return Result{Reason: ReasonDatabaseProvisioningFailed, Message: outcome.Message, After: outcome.After}, nil
	default:
		return Result{Reason: ReasonDatabaseProvisioning, Message: outcome.Message}, nil
	}
}

// ensureSecret keeps the database Secret: the role's password, generated
// when the Secret is first made and never again, and the URL urlFor builds
// from it. It returns the password.
func ensureSecret(ctx context.Context, jobs jobrunner.Runner, req Request, urlFor func(password string) string) (string, error) {
	c, owner := jobs.Client, req.Owner
	secret := &corev1.Secret{}
	err := c.Get(ctx, client.ObjectKey{Namespace: owner.GetNamespace(), Name: req.SecretName}, secret)
	if apierrors.IsNotFound(err) {
		password, err := GeneratePassword()
		if err != nil {
			return "", err
		}
		secret = &corev1.Secret{
			ObjectMeta: metav1.ObjectMeta{Namespace: owner.GetNamespace(), Name: req.SecretName, Labels: req.SecretLabels},
			Type:       corev1.SecretTypeOpaque,
			Data: map[string][]byte{
				PasswordKey:              []byte(password),
				resources.DatabaseURLKey: []byte(urlFor(password)),
			},
		}
		if err := resources.SetOwner(owner, secret, jobs.Scheme); err != nil {
			return "", err
		}
		return password, c.Create(ctx, secret)
	}
	if err != nil {
		return "", err
	}

	password := string(secret.Data[PasswordKey])
	// A Secret of that name that was there before its owner, and that no
	// other controller holds, is adopted, so that it goes with the owner
	// like one made here. One another controller holds (an
	// external-secrets operator's) stays that controller's.
	changed := false
	if metav1.GetControllerOf(secret) == nil {
		if err := resources.SetOwner(owner, secret, jobs.Scheme); err != nil {
			return "", err
		}
		changed = true
	}
	if password == "" {
		// A Secret without the password is not one left here: it is
		// completed, and the Job sets the role's password to match.
		if password, err = GeneratePassword(); err != nil {
			return "", err
		}
		changed = true
	}
	if want := urlFor(password); string(secret.Data[resources.DatabaseURLKey]) != want || changed {
		if secret.Data == nil {
			secret.Data = map[string][]byte{}
		}
		secret.Data[PasswordKey] = []byte(password)
		secret.Data[resources.DatabaseURLKey] = []byte(want)
		if err := c.Update(ctx, secret); err != nil {
			return "", err
		}
	}
	return password, nil
}

// GeneratePassword is 24 random bytes in hex: nothing in it needs escaping
// in a URL or in SQL.
func GeneratePassword() (string, error) {
	raw := make([]byte, 24)
	if _, err := rand.Read(raw); err != nil {
		return "", fmt.Errorf("generating a password: %w", err)
	}
	return hex.EncodeToString(raw), nil
}

// Identifier is a role and database name made from raw: lower case letters,
// digits and underscores, cut to MaxIdentifierLength with a hash of raw that
// keeps two long names apart.
func Identifier(raw string) string {
	name := strings.Map(func(c rune) rune {
		switch {
		case c >= 'a' && c <= 'z', c >= '0' && c <= '9', c == '_':
			return c
		case c >= 'A' && c <= 'Z':
			return c + ('a' - 'A')
		}
		return '_'
	}, raw)
	if len(name) <= MaxIdentifierLength {
		return name
	}
	sum := sha256.Sum256([]byte(raw))
	tail := hex.EncodeToString(sum[:])[:8]
	return name[:MaxIdentifierLength-len(tail)-1] + "_" + tail
}

func secretKey(name, key string) *corev1.EnvVarSource {
	return &corev1.EnvVarSource{SecretKeyRef: &corev1.SecretKeySelector{
		LocalObjectReference: corev1.LocalObjectReference{Name: name}, Key: key,
	}}
}
