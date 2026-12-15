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

// Package metering is the Platform sub-reconciler for metering: it installs
// contrib-metering, from spec.metering, as a platform service the operator
// runs itself. It owns the MeteringReady condition and status.metering; the
// contract it implements is in the documentation of package platform.
//
// It runs after the hub, which provisions metering's workspace. A pass:
//
//   - asks the hub for the SystemWorkspace "metering" (package
//     systemworkspace, as the PlatformService controller does) and keeps
//     the kubeconfig the hub mints for it, addressed at
//     root:railgrid:system:services:metering the way the Platform's pods
//     reach kcp, in the Secret resources.MeteringKubeconfigSecretName;
//   - keeps the bearer token of metering's operator API in
//     resources.MeteringAdminTokenSecretName, generated once and never
//     rotated: init publishes it into the workspace, where the hub reads it;
//   - resolves the ledger's database: spec.metering.databaseSecretRef, or a
//     role and database of its own on the Platform's Postgres, provisioned
//     as an add-on's is (package dbprovision);
//   - keeps the enforcement webhook's serving certificate, signed by the
//     internal authority that every kcp shard trusts as the webhook's
//     caBundle;
//   - applies the controller, the webhook and the audit sink: a Deployment
//     and a ClusterIP Service each, on the ports of resources.Metering*Port.
//
// The controller's pods run `metering init` first, in every pod: it is
// idempotent, applies metering's APIs into the workspace and publishes the
// ConfigMap metering-endpoints and the Secret metering-admin there, which is
// how the hub finds metering. Nothing on the hub is configured for it.
//
// kcp is not watched, so it is polled: every workspacePoll until the
// workspace is Ready, every workspaceRecheck after that.
//
// Without spec.metering, MeteringReady is True and status.metering is unset.
// The workloads, their Services, the webhook's certificate and the database
// Secret and Jobs of an earlier spec are deleted. The kubeconfig and admin
// token Secrets stay, and so does the SystemWorkspace with everything in it,
// as a PlatformService's with deletionPolicy Retain: a platform manager
// deletes the workspace when metering is to go for good. The database's role
// and data stay on Postgres. What the kcp sub-reconciler writes for the
// shards (resources.MeteringShardConfigName) is that sub-reconciler's.
package metering

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/builder"
	"sigs.k8s.io/controller-runtime/pkg/client"

	operatorv1alpha1 "github.com/railgrid/railgrid/apis/operator/v1alpha1"
	"github.com/railgrid/railgrid/pkg/operator/dbprovision"
	"github.com/railgrid/railgrid/pkg/operator/jobrunner"
	"github.com/railgrid/railgrid/pkg/operator/platform"
	"github.com/railgrid/railgrid/pkg/operator/resources"
	"github.com/railgrid/railgrid/pkg/operator/systemworkspace"
)

// Reasons of the MeteringReady condition.
const (
	// ReasonNotConfigured: spec.metering is unset; the condition is True.
	ReasonNotConfigured = "NotConfigured"

	// ReasonKCPKubeconfigNotFound: the Secret status.kcp names has no
	// admin kubeconfig to ask the hub for the workspace with.
	ReasonKCPKubeconfigNotFound = "KCPKubeconfigNotFound"

	// ReasonWorkspaceNotReady: the hub has not provisioned metering's
	// workspace yet, or kcp did not answer.
	ReasonWorkspaceNotReady = "WorkspaceNotReady"

	// ReasonDatabaseSecretNotReady: spec.metering.databaseSecretRef names
	// a Secret or a key that is not there.
	ReasonDatabaseSecretNotReady = "DatabaseSecretNotReady"

	// ReasonBillingSecretNotReady: the Secret spec.metering.billing names
	// lacks apiKey or webhookSecret.
	ReasonBillingSecretNotReady = "BillingSecretNotReady"

	// ReasonMeteringNotAvailable: a workload is not rolled out, or its pods
	// do not answer their readiness probe yet.
	ReasonMeteringNotAvailable = "MeteringNotAvailable"
)

const (
	// workspaceName and workspaceDisplayName are metering's
	// SystemWorkspace.
	workspaceName        = "metering"
	workspaceDisplayName = "Metering"

	// workspacePoll is how often kcp is asked for a workspace the hub has
	// not provisioned yet; workspaceRecheck how often it is asked again for
	// one that is Ready, which re-reads the token the hub minted.
	workspacePoll    = 5 * time.Second
	workspaceRecheck = 5 * time.Minute

	// Billing's Secret keys (MeteringBilling.SecretRef).
	billingAPIKeyKey        = "apiKey"
	billingWebhookSecretKey = "webhookSecret"

	// The components, which label the objects of each workload and the
	// database Jobs.
	componentController = "metering"
	componentWebhook    = "metering-webhook"
	componentAudit      = "metering-audit"
	componentDatabase   = "metering-database"
)

// WorkspacePath is metering's kcp workspace.
var WorkspacePath = systemworkspace.Path(workspaceName)

// reconciler is the metering sub-reconciler.
type reconciler struct {
	deps platform.Dependencies
	// kcp asks the hub, through kcp, for metering's workspace.
	kcp systemworkspace.Workspaces
}

// New returns the metering sub-reconciler.
func New(deps platform.Dependencies) platform.SubReconciler {
	return &reconciler{deps: deps, kcp: systemworkspace.KCP{}}
}

// Setup adds no watch: the Platform controller owns Deployments, Services and
// Jobs and watches the Secrets of its namespace, and kcp is polled.
func (r *reconciler) Setup(ctrl.Manager, *builder.Builder) error {
	return nil
}

// inputs is what metering's workloads are made from besides the Platform.
type inputs struct {
	// kubeconfigHash, adminTokenHash, databaseHash, billingHash and
	// webhookCertHash change with the Secrets the pods read, so that the
	// pods are replaced when one does.
	kubeconfigHash  string
	adminTokenHash  string
	databaseHash    string
	billingHash     string
	webhookCertHash string
	// database is the controller's postgres:// URL.
	database *corev1.SecretKeySelector
}

// Reconcile installs metering when spec.metering asks for it, and removes
// its workloads when it no longer does.
func (r *reconciler) Reconcile(ctx context.Context, p *operatorv1alpha1.Platform) (platform.Result, error) {
	// What is not in place is not handed on.
	p.Status.Metering = nil
	if p.Spec.Metering == nil {
		if err := r.uninstall(ctx, p); err != nil {
			return platform.Result{}, err
		}
		return platform.Result{Ready: true, Reason: ReasonNotConfigured, Message: "spec.metering is not set"}, nil
	}
	if p.Status.KCP == nil || p.Status.KCP.AdminKubeconfigSecretRef == nil {
		return platform.Result{}, errors.New("the metering sub-reconciler ran without status.kcp.adminKubeconfigSecretRef, which the kcp sub-reconciler sets")
	}

	var in inputs
	if blocked, err := r.reconcileWorkspace(ctx, p, &in); err != nil || blocked != nil {
		return deref(blocked), err
	}
	// The kubeconfig is in place: what an administrator applies into the
	// workspace can go through it while the workloads roll out.
	p.Status.Metering = &operatorv1alpha1.PlatformMeteringStatus{
		WorkspacePath:       WorkspacePath,
		KubeconfigSecretRef: &operatorv1alpha1.SecretKeyReference{Name: resources.MeteringKubeconfigSecretName(p), Key: resources.KubeconfigKey},
	}

	hash, err := r.ensureAdminToken(ctx, p)
	if err != nil {
		return platform.Result{}, err
	}
	in.adminTokenHash = hash

	if blocked, err := r.reconcileDatabase(ctx, p, &in); err != nil || blocked != nil {
		return deref(blocked), err
	}
	if billing := p.Spec.Metering.Billing; billing != nil {
		hash, missing, err := r.secretHash(ctx, p, billing.SecretRef.Name, billingAPIKeyKey, billingWebhookSecretKey)
		if err != nil {
			return platform.Result{}, err
		}
		if missing != "" {
			return platform.NotReady(ReasonBillingSecretNotReady, fmt.Sprintf(
				"Secret %s (spec.metering.billing.secretRef) has no value under %q", billing.SecretRef.Name, missing)), nil
		}
		in.billingHash = hash
	}

	pki := resources.PKI{Client: r.deps.Client, APIReader: r.deps.APIReader, Scheme: r.deps.Scheme}
	cert, err := pki.EnsureServingCert(ctx, p, resources.ServingCertRequest{
		SecretName: resources.MeteringWebhookCertSecretName(p),
		Component:  componentWebhook,
		DNSNames:   resources.ServiceDNSNames(resources.MeteringWebhookName(p), p.Namespace),
	})
	if err != nil {
		return platform.Result{}, err
	}
	in.webhookCertHash = cert.Hash

	var waiting []string
	for _, w := range workloads(p, in) {
		if err := r.applyService(ctx, p, w); err != nil {
			return platform.Result{}, err
		}
		deployment, err := r.applyDeployment(ctx, p, w)
		if err != nil {
			return platform.Result{}, err
		}
		if message := resources.DeploymentWaiting(deployment); message != "" {
			waiting = append(waiting, message)
		}
	}
	if len(waiting) > 0 {
		return platform.NotReady(ReasonMeteringNotAvailable, strings.Join(waiting, "; ")).After(workspaceRecheck), nil
	}
	// The certificate is issued again by the first pass after it is due,
	// and nothing in the cluster changes at that moment to cause one.
	return platform.Ready().After(min(workspaceRecheck, max(time.Until(cert.RenewAt), time.Minute))), nil
}

func deref(result *platform.Result) platform.Result {
	if result == nil {
		return platform.Result{}
	}
	return *result
}

// owner is what systemworkspace.CreatedForAnnotation says of the
// SystemWorkspace the operator creates for the Platform's metering.
func owner(p *operatorv1alpha1.Platform) string {
	return "Platform " + p.Namespace + "/" + p.Name
}

// reconcileWorkspace asks the hub for metering's workspace and keeps its
// kubeconfig in a Secret. A Result is returned while the workspace is not
// there to be used.
func (r *reconciler) reconcileWorkspace(ctx context.Context, p *operatorv1alpha1.Platform, in *inputs) (*platform.Result, error) {
	blocked := func(reason, message string) (*platform.Result, error) {
		result := platform.NotReady(reason, message).After(workspacePoll)
		return &result, nil
	}
	ref := p.Status.KCP.AdminKubeconfigSecretRef
	admin := &corev1.Secret{}
	if err := r.deps.Client.Get(ctx, types.NamespacedName{Namespace: p.Namespace, Name: ref.Name}, admin); err != nil && !apierrors.IsNotFound(err) {
		return nil, err
	}
	adminKubeconfig := admin.Data[ref.Key]
	if len(adminKubeconfig) == 0 {
		return blocked(ReasonKCPKubeconfigNotFound, fmt.Sprintf("Secret %s has no kcp admin kubeconfig under %q yet", ref.Name, ref.Key))
	}

	token, ready, message, err := r.kcp.EnsureWorkspace(ctx, adminKubeconfig, workspaceName, workspaceDisplayName, owner(p))
	if err != nil {
		// kcp not answering takes nothing from a metering that runs: it
		// keeps the kubeconfig it has, and kcp is asked again later.
		hash, kept, keepErr := r.keptKubeconfig(ctx, p)
		if keepErr != nil {
			return nil, keepErr
		}
		if kept {
			ctrl.LoggerFrom(ctx).V(2).Info("kcp did not answer for metering's SystemWorkspace; asking again later", "error", err.Error())
			in.kubeconfigHash = hash
			return nil, nil
		}
		// kcp not answering is not an error of this cluster's API: it is
		// asked again, at the poll's pace.
		return blocked(ReasonWorkspaceNotReady, fmt.Sprintf("kcp did not answer for SystemWorkspace %s: %v", workspaceName, err))
	}
	if !ready {
		return blocked(ReasonWorkspaceNotReady, message)
	}

	kubeconfig, err := systemworkspace.Kubeconfig(adminKubeconfig, workspaceName, token)
	if err != nil {
		return blocked(ReasonWorkspaceNotReady, err.Error())
	}
	secret := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Namespace: p.Namespace, Name: resources.MeteringKubeconfigSecretName(p)}}
	if _, err := resources.Apply(ctx, r.deps.Client, r.deps.Scheme, p, secret, func() error {
		secret.Labels = resources.MergeLabels(secret.Labels, resources.Labels(p, componentController))
		secret.Type = corev1.SecretTypeOpaque
		secret.Data = map[string][]byte{resources.KubeconfigKey: kubeconfig}
		return nil
	}); err != nil {
		return nil, err
	}
	in.kubeconfigHash = hashOf(kubeconfig)
	return nil, nil
}

// keptKubeconfig is the hash of the kubeconfig metering's Secret holds, and
// whether it holds one. The hash is hashOf, as reconcileWorkspace computes it
// for the kubeconfig it writes: kcp not answering must not change the pods'
// inputs hash and roll them.
func (r *reconciler) keptKubeconfig(ctx context.Context, p *operatorv1alpha1.Platform) (string, bool, error) {
	secret := &corev1.Secret{}
	err := r.deps.Client.Get(ctx, types.NamespacedName{Namespace: p.Namespace, Name: resources.MeteringKubeconfigSecretName(p)}, secret)
	if apierrors.IsNotFound(err) {
		return "", false, nil
	}
	if err != nil {
		return "", false, err
	}
	kubeconfig := secret.Data[resources.KubeconfigKey]
	if len(kubeconfig) == 0 {
		return "", false, nil
	}
	return hashOf(kubeconfig), true, nil
}

// ensureAdminToken keeps the operator API's token: 24 random bytes in hex,
// generated when the Secret is first made, or when an administrator emptied
// it, and never otherwise. It returns the token's hash.
func (r *reconciler) ensureAdminToken(ctx context.Context, p *operatorv1alpha1.Platform) (string, error) {
	secret := &corev1.Secret{}
	key := types.NamespacedName{Namespace: p.Namespace, Name: resources.MeteringAdminTokenSecretName(p)}
	err := r.deps.Client.Get(ctx, key, secret)
	if err != nil && !apierrors.IsNotFound(err) {
		return "", err
	}
	if token := secret.Data[resources.MeteringAdminTokenKey]; len(token) > 0 {
		return hashOf(token), nil
	}
	raw := make([]byte, 24)
	if _, err := rand.Read(raw); err != nil {
		return "", fmt.Errorf("generating metering's admin token: %w", err)
	}
	token := []byte(hex.EncodeToString(raw))
	if apierrors.IsNotFound(err) {
		secret = &corev1.Secret{
			ObjectMeta: metav1.ObjectMeta{Namespace: key.Namespace, Name: key.Name, Labels: resources.Labels(p, componentController)},
			Type:       corev1.SecretTypeOpaque,
			Data:       map[string][]byte{resources.MeteringAdminTokenKey: token},
		}
		if err := resources.SetOwner(p, secret, r.deps.Scheme); err != nil {
			return "", err
		}
		if err := r.deps.Client.Create(ctx, secret); err != nil {
			return "", err
		}
		return hashOf(token), nil
	}
	if secret.Data == nil {
		secret.Data = map[string][]byte{}
	}
	secret.Data[resources.MeteringAdminTokenKey] = token
	if err := r.deps.Client.Update(ctx, secret); err != nil {
		return "", err
	}
	return hashOf(token), nil
}

// reconcileDatabase resolves the controller's postgres:// URL. A Result is
// returned while there is none to be had.
func (r *reconciler) reconcileDatabase(ctx context.Context, p *operatorv1alpha1.Platform, in *inputs) (*platform.Result, error) {
	if ref := p.Spec.Metering.DatabaseSecretRef; ref != nil {
		hash, missing, err := r.secretHash(ctx, p, ref.Name, ref.Key)
		if err != nil {
			return nil, err
		}
		if missing != "" {
			result := platform.NotReady(ReasonDatabaseSecretNotReady, fmt.Sprintf(
				"Secret %s has no database URL under %q (spec.metering.databaseSecretRef)", ref.Name, ref.Key))
			return &result, nil
		}
		in.database = &corev1.SecretKeySelector{LocalObjectReference: corev1.LocalObjectReference{Name: ref.Name}, Key: ref.Key}
		in.databaseHash = hash
		// One provisioned for an earlier spec is not used any more; its
		// Jobs go, and its Secret and the database stay.
		return nil, r.jobs().DeleteSuperseded(ctx, p, databaseJobLabels(p), "")
	}

	result, err := dbprovision.Provision(ctx, r.jobs(), dbprovision.Request{
		Platform: p,
		Owner:    p,
		// Two underscores: an add-on's identifier is <platform>_<add-on>,
		// and an add-on's name has no underscore to make this one.
		Identifier:   dbprovision.Identifier(p.Name + "__metering"),
		SecretName:   resources.MeteringDatabaseSecretName(p),
		SecretLabels: resources.Labels(p, componentController),
		JobLabels:    databaseJobLabels(p),
		JobName:      func(hash string) string { return resources.MeteringDatabaseJobName(p, hash) },
	})
	if err != nil {
		return nil, err
	}
	if !result.Ready {
		blocked := platform.NotReady(result.Reason, result.Message).After(result.After)
		return &blocked, nil
	}
	hash, _, err := r.secretHash(ctx, p, result.Database.Name, result.Database.Key)
	if err != nil {
		return nil, err
	}
	in.database, in.databaseHash = result.Database, hash
	return nil, nil
}

// databaseJobLabels label the Jobs that provision metering's database. They
// carry no app.kubernetes.io/name: the workloads' Services select on it.
func databaseJobLabels(p *operatorv1alpha1.Platform) map[string]string {
	return map[string]string{
		resources.LabelComponent: componentDatabase,
		resources.LabelPartOf:    resources.PartOf,
		resources.LabelManagedBy: resources.ManagedBy,
		resources.LabelPlatform:  p.Name,
	}
}

func (r *reconciler) jobs() jobrunner.Runner {
	return jobrunner.Runner{Client: r.deps.Client, APIReader: r.deps.APIReader, Scheme: r.deps.Scheme}
}

// secretHash is a hash of the values of keys in the Secret name of the
// Platform's namespace. missing names the first key that is not there or
// empty, and the hash is empty then.
func (r *reconciler) secretHash(ctx context.Context, p *operatorv1alpha1.Platform, name string, keys ...string) (hash, missing string, err error) {
	secret := &corev1.Secret{}
	if err := r.deps.Client.Get(ctx, types.NamespacedName{Namespace: p.Namespace, Name: name}, secret); err != nil {
		if apierrors.IsNotFound(err) {
			return "", keys[0], nil
		}
		return "", "", fmt.Errorf("reading Secret %s/%s: %w", p.Namespace, name, err)
	}
	sum := sha256.New()
	for _, key := range keys {
		value := secret.Data[key]
		if len(value) == 0 {
			return "", key, nil
		}
		// A hash does not fail to write.
		_, _ = fmt.Fprintf(sum, "%s=%d:", key, len(value))
		_, _ = sum.Write(value)
	}
	return hex.EncodeToString(sum.Sum(nil)), "", nil
}

func hashOf(value []byte) string {
	sum := sha256.Sum256(value)
	return hex.EncodeToString(sum[:])
}

// uninstall deletes what an earlier spec.metering made that runs or serves:
// the workloads, their Services, the webhook's certificate, and the database
// Secret and Jobs. Only what the Platform controls is deleted.
func (r *reconciler) uninstall(ctx context.Context, p *operatorv1alpha1.Platform) error {
	objects := []client.Object{}
	for _, name := range []string{resources.MeteringControllerName(p), resources.MeteringWebhookName(p), resources.MeteringAuditName(p)} {
		objects = append(objects,
			&appsv1.Deployment{ObjectMeta: metav1.ObjectMeta{Namespace: p.Namespace, Name: name}},
			&corev1.Service{ObjectMeta: metav1.ObjectMeta{Namespace: p.Namespace, Name: name}})
	}
	for _, name := range []string{resources.MeteringWebhookCertSecretName(p), resources.MeteringDatabaseSecretName(p)} {
		objects = append(objects, &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Namespace: p.Namespace, Name: name}})
	}
	for _, obj := range objects {
		err := r.deps.Client.Get(ctx, client.ObjectKeyFromObject(obj), obj)
		if apierrors.IsNotFound(err) {
			continue
		}
		if err != nil {
			return err
		}
		if !metav1.IsControlledBy(obj, p) {
			continue
		}
		if err := r.deps.Client.Delete(ctx, obj); client.IgnoreNotFound(err) != nil {
			return err
		}
	}
	return r.jobs().DeleteSuperseded(ctx, p, databaseJobLabels(p), "")
}
