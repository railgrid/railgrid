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

package identity

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"

	"golang.org/x/crypto/bcrypt"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	"k8s.io/apimachinery/pkg/api/equality"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/intstr"
	"k8s.io/apimachinery/pkg/util/uuid"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client"

	operatorv1alpha1 "github.com/railgrid/railgrid/apis/operator/v1alpha1"
	"github.com/railgrid/railgrid/pkg/operator/platform"
	"github.com/railgrid/railgrid/pkg/operator/resources"
)

const (
	// StaticUserEmail is the local user the managed Dex has when no
	// connector is configured. The hub names users by their email, so this
	// is what status.identity.localUserEmail carries and the hub's
	// --management-users lists to make that user a platform manager.
	StaticUserEmail = "admin@railgrid.local"

	// Keys of the local user's Secret. The password is the Secret's own:
	// generated once, or whatever an administrator put there. The hash and
	// the user ID are kept beside it because neither can be derived the
	// same way twice: a bcrypt hash is salted, and Dex makes the subject
	// of the user's tokens from the ID.
	StaticUserEmailKey    = "email"
	StaticUserPasswordKey = "password"
	StaticUserHashKey     = "hash"
	StaticUserIDKey       = "user-id"

	staticUsername = "admin"

	// ConfigHashAnnotation, on the pod template, is the hash of the
	// rendered configuration: a change to it rolls the pods.
	ConfigHashAnnotation = operatorv1alpha1.GroupName + "/dex-config-hash"

	// DexStorageGroup is the API group of the objects Dex keeps its state
	// in.
	DexStorageGroup = "dex.coreos.com"

	dexPort     = 5556
	dexPortName = "http"

	// dexUID is the user of the Dex image (hack/dex/Dockerfile).
	dexUID = 1001

	containerName = "dex"
	configVolume  = "config"
	configDir     = "/etc/dex"

	// passwordBytes is the entropy of a generated password, written in hex.
	passwordBytes = 16
)

// dexStorageKind is one of the kinds Dex keeps its state in; the cluster
// serves all of them or none.
var dexStorageKind = schema.GroupVersionKind{Group: DexStorageGroup, Version: "v1", Kind: "SigningKey"}

// staticUser is the local user as the Dex configuration has it.
type staticUser struct {
	email    string
	username string
	userID   string
	hash     string
}

// reconcileDex runs the managed Dex.
func (r *reconciler) reconcileDex(ctx context.Context, p *operatorv1alpha1.Platform) (platform.Result, error) {
	// What does not hold up is not handed on.
	p.Status.Identity = nil
	setDexService(p, nil)

	issuer, routeHost, problem := dexIssuer(p)
	if problem != "" {
		return platform.NotReady(ReasonHostnameInvalid, problem), nil
	}
	connectors, result, err := r.connectors(ctx, p)
	if err != nil || result != nil {
		return ptr.Deref(result, platform.Result{}), err
	}
	var linked []string
	if dex := p.Spec.Identity.Dex; dex != nil {
		if linked, result = linkedIssuers(dex.LinkVerifiedEmailIssuers, "spec.identity.dex.linkVerifiedEmailIssuers"); result != nil {
			return *result, nil
		}
	}
	// Dex is served through the Gateway, so the certificate at its issuer
	// is the Gateway's. A CA that does not hold up stops here, before
	// anything runs that the hub could not sign anybody in with.
	ca, result, err := r.caSecretRef(ctx, p, p.Spec.Gateway.CASecretRef, "spec.gateway.caSecretRef")
	if err != nil || result != nil {
		return ptr.Deref(result, platform.Result{}), err
	}
	var static *staticUser
	if len(connectors) == 0 {
		static, result, err = r.ensureStaticUser(ctx, p)
		if err != nil || result != nil {
			return ptr.Deref(result, platform.Result{}), err
		}
	}
	clientID, err := r.ensureClientSecret(ctx, p)
	if err != nil {
		return platform.Result{}, err
	}

	rendered, err := dexConfig{
		issuer:      issuer,
		clientID:    clientID,
		externalURL: p.Spec.APIURL,
		consoleURL:  p.Spec.ExternalURL,
		connectors:  connectors,
		static:      static,
	}.render()
	if err != nil {
		return platform.Result{}, err
	}
	if err := r.applyConfigSecret(ctx, p, rendered); err != nil {
		return platform.Result{}, err
	}
	if err := r.applyRBAC(ctx, p); err != nil {
		return platform.Result{}, err
	}
	if err := r.applyService(ctx, p); err != nil {
		return platform.Result{}, err
	}
	deployment, err := r.applyDeployment(ctx, p, configHash(rendered))
	if err != nil {
		return platform.Result{}, err
	}

	// The issuer is the public URL and its certificate the Gateway's: the
	// hub and kcp verify it against spec.gateway.caSecretRef, or against
	// the system roots when the spec names none.
	p.Status.Identity = &operatorv1alpha1.PlatformIdentityStatus{
		IssuerURL:                issuer,
		ClientID:                 clientID,
		CASecretRef:              ca,
		LinkVerifiedEmailIssuers: linked,
	}
	if static != nil {
		// Only while Dex has the user: with a connector configured the
		// local password database is off and nobody signs in as it.
		p.Status.Identity.LocalUserEmail = static.email
	}
	setDexService(p, &operatorv1alpha1.ServiceReference{Name: resources.DexServiceName(p), Port: dexPort})

	if resources.RoutesManaged(p) {
		err := resources.EnsureHTTPRoute(ctx, r.deps.Client, r.deps.Scheme, p, p, resources.HTTPRoute{
			Name:      resources.RouteName(p, resources.ComponentDex),
			Component: resources.ComponentDex,
			Hostnames: []string{routeHost},
			Rules:     []resources.HTTPRouteRule{{PathPrefix: issuerPath, ServiceName: resources.DexServiceName(p), Port: dexPort}},
		})
		if errors.Is(err, resources.ErrGatewayKindNotServed) {
			return platform.NotReady(ReasonGatewayAPINotInstalled,
				"spec.gateway.manageRoutes is true and the cluster does not serve HTTPRoute: install Gateway API, "+
					"or set manageRoutes to false and route to the Services in status.services"), nil
		}
		if err != nil {
			return platform.Result{}, err
		}
	} else if err := r.deleteRoute(ctx, p); err != nil {
		return platform.Result{}, err
	}

	// An available Deployment is the proof that Dex's storage answers: its
	// probes ask Dex, and Dex asks its storage.
	name := p.Namespace + "/" + deployment.Name
	switch {
	case deployment.Status.ObservedGeneration < deployment.Generation:
		return platform.NotReady(ReasonDexNotAvailable, fmt.Sprintf("Deployment %s has not been observed at its current generation yet", name)), nil
	case deploymentAvailable(deployment):
	case !r.storageServed():
		return platform.NotReady(ReasonDexStorageNotInstalled, fmt.Sprintf(
			"The cluster does not serve the %s kinds Dex keeps its state in, and Deployment %s does not become ready without them. "+
				"Install the CustomResourceDefinitions that come with the operator", DexStorageGroup, name)), nil
	default:
		return platform.NotReady(ReasonDexNotAvailable, fmt.Sprintf("Deployment %s has no available replica yet", name)), nil
	}

	ready := platform.Ready()
	if static != nil {
		ready.Message = fmt.Sprintf("No connector is configured: sign in as %s with the password under key %q of Secret %s/%s",
			static.email, StaticUserPasswordKey, p.Namespace, resources.DexLocalUserSecretName(p))
	}
	return ready, nil
}

// storageServed is whether the cluster serves the kinds Dex stores its state
// in. Only a kind that is known to be missing counts as missing.
func (r *reconciler) storageServed() bool {
	_, err := r.deps.Client.RESTMapper().RESTMapping(dexStorageKind.GroupKind(), dexStorageKind.Version)
	return !meta.IsNoMatchError(err)
}

func deploymentAvailable(deployment *appsv1.Deployment) bool {
	for _, condition := range deployment.Status.Conditions {
		if condition.Type == appsv1.DeploymentAvailable {
			return condition.Status == corev1.ConditionTrue
		}
	}
	return false
}

// getSecret reads a Secret the operator generates into. A Secret this
// controller created a moment ago may not be in the cache yet, and a second
// one must never be generated: the API server is asked before it is believed
// that there is none.
func (r *reconciler) getSecret(ctx context.Context, key types.NamespacedName) (*corev1.Secret, error) {
	var secret corev1.Secret
	err := r.deps.Client.Get(ctx, key, &secret)
	if apierrors.IsNotFound(err) {
		err = r.deps.APIReader.Get(ctx, key, &secret)
	}
	if apierrors.IsNotFound(err) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("reading Secret %s: %w", key, err)
	}
	return &secret, nil
}

// createSecret creates a Secret owned by the Platform. Create, never update:
// when another pass got here first this fails with AlreadyExists and the next
// pass reads what that one generated.
func (r *reconciler) createSecret(ctx context.Context, p *operatorv1alpha1.Platform, key types.NamespacedName, data map[string][]byte) error {
	secret := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Namespace: key.Namespace, Name: key.Name, Labels: resources.Labels(p, resources.ComponentDex)},
		Type:       corev1.SecretTypeOpaque,
		Data:       data,
	}
	if err := resources.SetOwner(p, secret, r.deps.Scheme); err != nil {
		return err
	}
	if err := r.deps.Client.Create(ctx, secret); err != nil {
		return fmt.Errorf("creating Secret %s: %w", key, err)
	}
	return nil
}

// updateSecret writes updated when it differs from secret, after putting the
// operator's labels and owner reference on it.
func (r *reconciler) updateSecret(ctx context.Context, p *operatorv1alpha1.Platform, secret, updated *corev1.Secret) error {
	updated.Labels = resources.MergeLabels(updated.Labels, resources.Labels(p, resources.ComponentDex))
	if err := resources.SetOwner(p, updated, r.deps.Scheme); err != nil {
		return err
	}
	if equality.Semantic.DeepEqual(secret, updated) {
		return nil
	}
	if err := r.deps.Client.Update(ctx, updated); err != nil {
		return fmt.Errorf("updating Secret %s/%s: %w", updated.Namespace, updated.Name, err)
	}
	return nil
}

// ensureStaticUser makes sure the local user's Secret holds a password, the
// hash of that password and a user ID, generating what has never been there.
// It returns a Result only when the user cannot be used.
func (r *reconciler) ensureStaticUser(ctx context.Context, p *operatorv1alpha1.Platform) (*staticUser, *platform.Result, error) {
	key := types.NamespacedName{Namespace: p.Namespace, Name: resources.DexLocalUserSecretName(p)}
	secret, err := r.getSecret(ctx, key)
	if err != nil {
		return nil, nil, err
	}
	if secret == nil {
		raw := make([]byte, passwordBytes)
		if _, err := rand.Read(raw); err != nil {
			return nil, nil, fmt.Errorf("generating the Dex local user's password: %w", err)
		}
		password := hex.EncodeToString(raw)
		hash, err := hashPassword(password)
		if err != nil {
			return nil, nil, err
		}
		user := &staticUser{email: StaticUserEmail, username: staticUsername, userID: string(uuid.NewUUID()), hash: hash}
		return user, nil, r.createSecret(ctx, p, key, map[string][]byte{
			StaticUserEmailKey:    []byte(user.email),
			StaticUserPasswordKey: []byte(password),
			StaticUserHashKey:     []byte(user.hash),
			StaticUserIDKey:       []byte(user.userID),
		})
	}

	password := secret.Data[StaticUserPasswordKey]
	if len(password) == 0 {
		return nil, ptr.To(platform.NotReady(ReasonStaticUserSecretInvalid, fmt.Sprintf(
			"Secret %s has no value under key %q, the password of the Dex local user. Put a password there, or delete the Secret to have one generated",
			key, StaticUserPasswordKey))), nil
	}
	user := &staticUser{
		email:    string(secret.Data[StaticUserEmailKey]),
		username: staticUsername,
		userID:   string(secret.Data[StaticUserIDKey]),
		hash:     string(secret.Data[StaticUserHashKey]),
	}
	if user.email == "" {
		user.email = StaticUserEmail
	}
	if user.userID == "" {
		user.userID = string(uuid.NewUUID())
	}
	// A hash that is not the password's is the mark of a password an
	// administrator changed. One that is stays as it is: hashing again
	// would give other bytes and roll the pods for nothing.
	if bcrypt.CompareHashAndPassword([]byte(user.hash), password) != nil {
		if user.hash, err = hashPassword(string(password)); err != nil {
			return nil, nil, err
		}
	}
	updated := secret.DeepCopy()
	updated.Data[StaticUserEmailKey] = []byte(user.email)
	updated.Data[StaticUserIDKey] = []byte(user.userID)
	updated.Data[StaticUserHashKey] = []byte(user.hash)
	return user, nil, r.updateSecret(ctx, p, secret, updated)
}

// hashPassword is the bcrypt hash Dex's configuration takes.
func hashPassword(password string) (string, error) {
	hash, err := bcrypt.GenerateFromPassword([]byte(password), bcrypt.DefaultCost)
	if err != nil {
		return "", fmt.Errorf("hashing the Dex local user's password: %w", err)
	}
	return string(hash), nil
}

// ensureClientSecret makes sure the client Secret names the client the
// platform is registered as, and returns its ID. An ID an administrator put
// there is kept. The Secret holds no client secret: the client is public.
func (r *reconciler) ensureClientSecret(ctx context.Context, p *operatorv1alpha1.Platform) (string, error) {
	key := types.NamespacedName{Namespace: p.Namespace, Name: resources.DexClientSecretName(p)}
	secret, err := r.getSecret(ctx, key)
	if err != nil {
		return "", err
	}
	if secret == nil {
		return DefaultClientID, r.createSecret(ctx, p, key, map[string][]byte{resources.DexClientIDKey: []byte(DefaultClientID)})
	}
	clientID := string(secret.Data[resources.DexClientIDKey])
	if clientID == "" {
		clientID = DefaultClientID
	}
	updated := secret.DeepCopy()
	if updated.Data == nil {
		updated.Data = map[string][]byte{}
	}
	updated.Data[resources.DexClientIDKey] = []byte(clientID)
	return clientID, r.updateSecret(ctx, p, secret, updated)
}

// applyConfigSecret keeps the rendered configuration.
func (r *reconciler) applyConfigSecret(ctx context.Context, p *operatorv1alpha1.Platform, rendered []byte) error {
	secret := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Namespace: p.Namespace, Name: resources.DexConfigSecretName(p)}}
	_, err := resources.Apply(ctx, r.deps.Client, r.deps.Scheme, p, secret, func() error {
		secret.Labels = resources.MergeLabels(secret.Labels, resources.Labels(p, resources.ComponentDex))
		secret.Type = corev1.SecretTypeOpaque
		secret.Data = map[string][]byte{resources.DexConfigKey: rendered}
		return nil
	})
	if err != nil {
		return fmt.Errorf("applying Secret %s/%s: %w", secret.Namespace, secret.Name, err)
	}
	return nil
}

// applyRBAC keeps the identity Dex's pods store its state as: a
// ServiceAccount that may read and write the objects of dex.coreos.com in
// the Platform's namespace, and nothing else.
func (r *reconciler) applyRBAC(ctx context.Context, p *operatorv1alpha1.Platform) error {
	// The three share a name (resources.DexServiceAccountName and
	// resources.DexRoleName are the same string).
	objectMeta := metav1.ObjectMeta{Namespace: p.Namespace, Name: resources.DexRoleName(p)}
	labels := resources.Labels(p, resources.ComponentDex)

	account := &corev1.ServiceAccount{ObjectMeta: metav1.ObjectMeta{Namespace: p.Namespace, Name: resources.DexServiceAccountName(p)}}
	if _, err := resources.Apply(ctx, r.deps.Client, r.deps.Scheme, p, account, func() error {
		account.Labels = resources.MergeLabels(account.Labels, labels)
		return nil
	}); err != nil {
		return fmt.Errorf("applying ServiceAccount %s/%s: %w", objectMeta.Namespace, objectMeta.Name, err)
	}

	role := &rbacv1.Role{ObjectMeta: objectMeta}
	if _, err := resources.Apply(ctx, r.deps.Client, r.deps.Scheme, p, role, func() error {
		role.Labels = resources.MergeLabels(role.Labels, labels)
		// Every resource of the group: which kinds there are depends on
		// the Dex release. The verbs are the ones its client sends.
		role.Rules = []rbacv1.PolicyRule{{
			APIGroups: []string{DexStorageGroup},
			Resources: []string{"*"},
			Verbs:     []string{"get", "list", "create", "update", "delete"},
		}}
		return nil
	}); err != nil {
		return fmt.Errorf("applying Role %s/%s: %w", objectMeta.Namespace, objectMeta.Name, err)
	}

	binding := &rbacv1.RoleBinding{ObjectMeta: objectMeta}
	if _, err := resources.Apply(ctx, r.deps.Client, r.deps.Scheme, p, binding, func() error {
		binding.Labels = resources.MergeLabels(binding.Labels, labels)
		binding.RoleRef = rbacv1.RoleRef{APIGroup: rbacv1.GroupName, Kind: "Role", Name: objectMeta.Name}
		binding.Subjects = []rbacv1.Subject{{Kind: rbacv1.ServiceAccountKind, Name: account.Name, Namespace: account.Namespace}}
		return nil
	}); err != nil {
		return fmt.Errorf("applying RoleBinding %s/%s: %w", objectMeta.Namespace, objectMeta.Name, err)
	}
	return nil
}

// applyService keeps the Service in front of Dex.
func (r *reconciler) applyService(ctx context.Context, p *operatorv1alpha1.Platform) error {
	service := &corev1.Service{ObjectMeta: metav1.ObjectMeta{Namespace: p.Namespace, Name: resources.DexServiceName(p)}}
	_, err := resources.Apply(ctx, r.deps.Client, r.deps.Scheme, p, service, func() error {
		service.Labels = resources.MergeLabels(service.Labels, resources.Labels(p, resources.ComponentDex))
		service.Spec.Type = corev1.ServiceTypeClusterIP
		service.Spec.Selector = resources.SelectorLabels(p, resources.ComponentDex)
		service.Spec.Ports = []corev1.ServicePort{{
			Name:       dexPortName,
			Protocol:   corev1.ProtocolTCP,
			Port:       dexPort,
			TargetPort: intstr.FromString(dexPortName),
		}}
		return nil
	})
	if err != nil {
		return fmt.Errorf("applying Service %s/%s: %w", service.Namespace, service.Name, err)
	}
	return nil
}

// applyDeployment keeps Dex and returns it as the cluster has it.
func (r *reconciler) applyDeployment(ctx context.Context, p *operatorv1alpha1.Platform, hash string) (*appsv1.Deployment, error) {
	labels := resources.Labels(p, resources.ComponentDex)
	deployment := &appsv1.Deployment{ObjectMeta: metav1.ObjectMeta{Namespace: p.Namespace, Name: resources.DexDeploymentName(p)}}
	_, err := resources.Apply(ctx, r.deps.Client, r.deps.Scheme, p, deployment, func() error {
		deployment.Labels = resources.MergeLabels(deployment.Labels, labels)
		// The selector is immutable: it is set when the Deployment is
		// created. One the cluster does not have yet has no
		// resourceVersion.
		if deployment.ResourceVersion == "" {
			deployment.Spec.Selector = &metav1.LabelSelector{MatchLabels: resources.SelectorLabels(p, resources.ComponentDex)}
		}
		// One replica: the API has no field for more. Dex's storage
		// would allow them.
		deployment.Spec.Replicas = ptr.To[int32](1)
		deployment.Spec.Template = podTemplate(p, labels, hash, deployment.Spec.Template)
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("applying Deployment %s/%s: %w", deployment.Namespace, deployment.Name, err)
	}
	return deployment, nil
}

// podTemplate is the Dex pod. Fields the API server defaults are set to those
// defaults, so that an unchanged spec is an unchanged object. The labels and
// annotations others put on have's metadata are kept.
func podTemplate(p *operatorv1alpha1.Platform, labels map[string]string, hash string, have corev1.PodTemplateSpec) corev1.PodTemplateSpec {
	// Dex's health endpoint is below its issuer's path, and reports
	// whether its storage answers.
	probe := func(period, failures int32) *corev1.Probe {
		return &corev1.Probe{
			ProbeHandler: corev1.ProbeHandler{HTTPGet: &corev1.HTTPGetAction{
				Path:   issuerPath + "/healthz",
				Port:   intstr.FromString(dexPortName),
				Scheme: corev1.URISchemeHTTP,
			}},
			TimeoutSeconds:   5,
			PeriodSeconds:    period,
			SuccessThreshold: 1,
			FailureThreshold: failures,
		}
	}
	annotations := make(map[string]string, len(have.Annotations)+1)
	for k, v := range have.Annotations {
		annotations[k] = v
	}
	annotations[ConfigHashAnnotation] = hash

	return corev1.PodTemplateSpec{
		ObjectMeta: metav1.ObjectMeta{
			Labels:      resources.MergeLabels(have.Labels, labels),
			Annotations: annotations,
		},
		Spec: corev1.PodSpec{
			RestartPolicy:                 corev1.RestartPolicyAlways,
			DNSPolicy:                     corev1.DNSClusterFirst,
			SchedulerName:                 corev1.DefaultSchedulerName,
			TerminationGracePeriodSeconds: ptr.To[int64](30),
			// Dex stores its state through the cluster's API, as this
			// account.
			ServiceAccountName:           resources.DexServiceAccountName(p),
			DeprecatedServiceAccount:     resources.DexServiceAccountName(p),
			AutomountServiceAccountToken: ptr.To(true),
			SecurityContext: &corev1.PodSecurityContext{
				RunAsNonRoot:   ptr.To(true),
				RunAsUser:      ptr.To[int64](dexUID),
				RunAsGroup:     ptr.To[int64](dexUID),
				SeccompProfile: &corev1.SeccompProfile{Type: corev1.SeccompProfileTypeRuntimeDefault},
			},
			Containers: []corev1.Container{{
				Name:            containerName,
				Image:           resources.Image(p, resources.ComponentDex),
				ImagePullPolicy: corev1.PullIfNotPresent,
				// The binary itself, not the image's entrypoint, which
				// runs the configuration through a template engine
				// first.
				Command: []string{"/usr/local/bin/dex", "serve", configDir + "/" + resources.DexConfigKey},
				Env: []corev1.EnvVar{{
					// The namespace Dex keeps its objects in.
					Name: "KUBERNETES_POD_NAMESPACE",
					ValueFrom: &corev1.EnvVarSource{FieldRef: &corev1.ObjectFieldSelector{
						APIVersion: "v1", FieldPath: "metadata.namespace",
					}},
				}},
				Ports: []corev1.ContainerPort{{Name: dexPortName, ContainerPort: dexPort, Protocol: corev1.ProtocolTCP}},
				Resources: corev1.ResourceRequirements{Requests: corev1.ResourceList{
					corev1.ResourceCPU:    resource.MustParse("50m"),
					corev1.ResourceMemory: resource.MustParse("64Mi"),
				}},
				VolumeMounts:   []corev1.VolumeMount{{Name: configVolume, MountPath: configDir, ReadOnly: true}},
				StartupProbe:   probe(2, 60),
				ReadinessProbe: probe(5, 3),
				LivenessProbe:  probe(10, 6),
				SecurityContext: &corev1.SecurityContext{
					AllowPrivilegeEscalation: ptr.To(false),
					Capabilities:             &corev1.Capabilities{Drop: []corev1.Capability{"ALL"}},
				},
				TerminationMessagePath:   corev1.TerminationMessagePathDefault,
				TerminationMessagePolicy: corev1.TerminationMessageReadFile,
			}},
			Volumes: []corev1.Volume{{
				Name: configVolume,
				VolumeSource: corev1.VolumeSource{Secret: &corev1.SecretVolumeSource{
					SecretName:  resources.DexConfigSecretName(p),
					DefaultMode: ptr.To(corev1.SecretVolumeSourceDefaultMode),
				}},
			}},
		},
	}
}

// deleteRoute deletes Dex's HTTPRoute when the Platform controls it. A
// cluster without the kind has none.
func (r *reconciler) deleteRoute(ctx context.Context, p *operatorv1alpha1.Platform) error {
	if route, _ := resources.GatewayKindsServed(r.deps.Client.RESTMapper()); !route {
		return nil
	}
	obj := &unstructured.Unstructured{}
	obj.SetGroupVersionKind(resources.HTTPRouteGVK)
	obj.SetNamespace(p.Namespace)
	obj.SetName(resources.RouteName(p, resources.ComponentDex))
	return r.deleteControlled(ctx, p, obj)
}

// deleteControlled deletes obj, which carries its name and namespace, when it
// exists and the Platform is its controller. What an administrator created
// under the same name is left alone.
func (r *reconciler) deleteControlled(ctx context.Context, p *operatorv1alpha1.Platform, obj client.Object) error {
	kind := obj.GetObjectKind().GroupVersionKind().Kind
	if kind == "" {
		kind = fmt.Sprintf("%T", obj)
	}
	key := client.ObjectKeyFromObject(obj)
	if err := r.deps.Client.Get(ctx, key, obj); err != nil {
		if apierrors.IsNotFound(err) {
			return nil
		}
		return fmt.Errorf("reading %s %s: %w", kind, key, err)
	}
	if !metav1.IsControlledBy(obj, p) {
		return nil
	}
	if err := r.deps.Client.Delete(ctx, obj); err != nil && !apierrors.IsNotFound(err) {
		return fmt.Errorf("deleting %s %s: %w", kind, key, err)
	}
	return nil
}
