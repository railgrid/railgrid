/*
Copyright 2026 The Railgrid Authors.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0
*/

// Package kro implements the backend.Backend that turns a Template into a
// kro ResourceGraphDefinition on the runtime cluster.
//
// The Template is the source of truth (it lives in the provider's kcp
// workspace; the Template controller publishes its CRD/APIResourceSchema so
// tenants can create instances). This backend derives the matching RGD from
// the same Template and writes it to the kro runtime cluster — the cluster
// kro's controller-runtime manager watches RGDs on (a kind cluster in dev),
// NOT kcp. Once the RGD exists, kro registers the dynamic watch and
// reconciles instances; instance workloads land on the runtime cluster while
// the instance object + status stay in the tenant's kcp workspace (see the
// kro fork's --deploy-to-local-runtime split).
//
// This backend does NOT reconcile instances itself — the kro controller does
// that. Run() therefore just blocks: the RGD authoring happens in
// SetupTemplate/TeardownTemplate, driven by the Template controller.
package kro

import (
	"context"
	"fmt"
	"maps"
	"net/url"
	"os"
	"regexp"
	"strconv"
	"strings"

	"k8s.io/apimachinery/pkg/api/equality"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/rest"
	"k8s.io/klog/v2"

	infrav1alpha1 "github.com/railgrid/railgrid/pkg/addons/infrastructure/apis/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/infrastructure/utils/backend"
	"github.com/railgrid/railgrid/pkg/addons/infrastructure/utils/huborigin"
)

// Name is the backend identifier operators put in Template.spec.backend.
const Name = infrav1alpha1.BackendKRO

// Backend authors kro ResourceGraphDefinitions on the runtime cluster from
// Templates. It implements backend.Backend.
type Backend struct {
	// runtime is a dynamic client scoped to the kro runtime cluster (where
	// the kro controller watches RGDs). In dev this is the kind cluster
	// pointed at by KRO_KUBECONFIG.
	runtime dynamic.Interface

	// tokens are the platform-config values substituted for reserved ${railgrid.*}
	// placeholders in a Template's backendConfig before the RGD is authored —
	// platform-wide settings that belong on the backend, not in per-tenant data.
	// See substituteTokens in rgd.go. The tokens are the exposure-layer Gateway
	// parent (${railgrid.gatewayName}/${railgrid.gatewayNamespace}) — the ONE Gateway
	// every template's HTTPRoutes attach to (cfgate cloudflare-tunnel in prod,
	// envoy locally) — plus ${railgrid.appPublicPort} and the dev-overlay images
	// (${railgrid.devImage.<toolchain>}, ${railgrid.devAgentImage}); per-instance
	// inputs like container images are schema fields with defaults, not tokens
	// (see providers/infrastructure/docs/template-conventions.md).
	tokens map[string]string
}

var _ backend.Backend = (*Backend)(nil)

// DefaultGatewayName / DefaultGatewayNamespace are used when
// RAILGRID_GATEWAY_NAME / RAILGRID_GATEWAY_NAMESPACE are unset. They point at the
// cfgate Cloudflare Tunnel Gateway we ship with (the Gateway API exposure
// layer: reverse tunnels, edge TLS).
const (
	DefaultGatewayName      = "cloudflare-tunnel"
	DefaultGatewayNamespace = "cfgate-system"
)

// New constructs the kro backend against the runtime cluster's dynamic
// client. The caller (controller_manager) builds it from KRO_KUBECONFIG.
//
// Platform config is read from the environment once and substituted into
// backendConfig at RGD build time (so changing it is a config change, not a
// template edit):
//
//   - RAILGRID_GATEWAY_NAME / RAILGRID_GATEWAY_NAMESPACE — the exposure-layer Gateway
//     parent every template's HTTPRoutes attach to (defaults
//     "cloudflare-tunnel" / "cfgate-system").
//   - RAILGRID_GATEWAY_BACKEND_HEALTH_CHECK — how that Gateway's load balancer
//     health-checks route backends. "gke-tcp" adds a GKE HealthCheckPolicy
//     (TCP) per HTTPRoute backend Service (gatewayhealth.go); empty adds
//     nothing.
//   - RAILGRID_APP_PUBLIC_PORT — bare port number appended (as ":<port>") to
//     synthesized exposure URLs via ${railgrid.appPublicPort}. Unset in
//     production (443 implied); local kind sets 10443 (the envoy
//     port-forward).
//
// Per-instance inputs (container images, etc.) are NOT env tokens — templates
// declare them as schema fields (e.g. simple-webapp's spec.image, database's
// spec.version), the same convention every other template follows. See
// providers/infrastructure/docs/template-conventions.md.
func New(runtime dynamic.Interface) *Backend {
	gatewayName := os.Getenv("RAILGRID_GATEWAY_NAME")
	if gatewayName == "" {
		gatewayName = DefaultGatewayName
	}
	gatewayNamespace := os.Getenv("RAILGRID_GATEWAY_NAMESPACE")
	if gatewayNamespace == "" {
		gatewayNamespace = DefaultGatewayNamespace
	}
	tokens := map[string]string{
		gatewayNameToken:                 gatewayName,
		gatewayNamespaceToken:            gatewayNamespace,
		appPublicPortToken:               appPublicPortSuffix(os.Getenv("RAILGRID_APP_PUBLIC_PORT")),
		sandboxRuntimeClassNameConfigKey: strings.TrimSpace(os.Getenv("RAILGRID_SANDBOX_RUNTIME_CLASS_NAME")),
		gatewayBackendHealthCheckConfigKey: strings.TrimSpace(
			os.Getenv("RAILGRID_GATEWAY_BACKEND_HEALTH_CHECK"),
		),
	}
	maps.Copy(tokens, accessGateTokens())
	maps.Copy(tokens, devImageTokens())
	origins, source := resolvePreviewBridgePortalOrigins(tokens[hubPublicURLToken])
	tokens[previewBridgePortalOriginsConfigKey] = origins
	// The bridge fails open, so a wrong allowlist only shows up as a missing
	// Annotate action. Say once where it came from: a hub URL fallback is
	// usually cluster-internal and no browser is on that origin.
	klog.Background().Info("preview bridge portal origins resolved", "origins", origins, "source", source)
	return &Backend{runtime: runtime, tokens: tokens}
}

// resolvePreviewBridgePortalOrigins returns the comma-separated portal origins
// the injected development-preview bridge answers. The portal is served by the
// hub, so the browser-reachable hub origin is the default and nothing else
// needs configuring. RAILGRID_PREVIEW_BRIDGE_PORTAL_ORIGINS overrides it (for a
// hub reached through more than one origin), and
// RAILGRID_PREVIEW_BRIDGE_ENABLED=false turns the bridge off. The dev agent
// validates every entry and fails open. The second result names where the
// origins came from, for the startup log.
func resolvePreviewBridgePortalOrigins(hubPublicURL string) (string, string) {
	if strings.EqualFold(strings.TrimSpace(os.Getenv("RAILGRID_PREVIEW_BRIDGE_ENABLED")), "false") {
		return "", "disabled by RAILGRID_PREVIEW_BRIDGE_ENABLED=false"
	}
	if origins := strings.TrimSpace(os.Getenv("RAILGRID_PREVIEW_BRIDGE_PORTAL_ORIGINS")); origins != "" {
		return origins, "RAILGRID_PREVIEW_BRIDGE_PORTAL_ORIGINS"
	}
	parsed, err := url.Parse(strings.TrimSpace(hubPublicURL))
	if err != nil || (parsed.Scheme != "https" && parsed.Scheme != "http") || parsed.Host == "" {
		return "", "none: no usable hub URL, so the bridge is off"
	}
	source := "RAILGRID_ACCESS_HUB_PUBLIC_URL"
	if strings.TrimSpace(os.Getenv("RAILGRID_ACCESS_HUB_PUBLIC_URL")) == "" {
		source = "hub URL fallback (RAILGRID_ACCESS_HUB_PUBLIC_URL unset; set publishing.hubPublicURL if this origin is not browser-reachable)"
	}
	return parsed.Scheme + "://" + parsed.Host, source
}

// DefaultAccessProxyImage backs ${railgrid.accessProxyImage} when
// RAILGRID_ACCESS_PROXY_IMAGE is unset. Production should pin a digest — the
// gate fronts every published app.
const DefaultAccessProxyImage = "ghcr.io/railgrid/railgrid-access-proxy:latest"

// accessGateTokens resolves the access-gate token family (see rgd.go). The
// hub URLs may legitimately be empty on hubs that never publish privately;
// the gate only requires them in private mode, so empty substitution renders
// a public-only gate rather than failing template setup.
func accessGateTokens() map[string]string {
	image := strings.TrimSpace(os.Getenv("RAILGRID_ACCESS_PROXY_IMAGE"))
	if image == "" {
		image = DefaultAccessProxyImage
	}
	// The gate reaches the hub where the browser does unless the runtime
	// cluster has its own way there (RAILGRID_ACCESS_HUB_URL).
	hubURL := strings.TrimSpace(os.Getenv("RAILGRID_ACCESS_HUB_URL"))
	if hubURL == "" {
		hubURL = strings.TrimSpace(os.Getenv("RAILGRID_HUB_URL"))
	}
	if hubURL == "" {
		hubURL = strings.TrimSpace(os.Getenv("RAILGRID_ACCESS_HUB_PUBLIC_URL"))
	}
	hubURL = canonicalHubURL(hubURL)
	hubPublicURL := strings.TrimSpace(os.Getenv("RAILGRID_ACCESS_HUB_PUBLIC_URL"))
	if hubPublicURL == "" {
		hubPublicURL = hubURL
	}
	// This origin feeds both the gate's browser redirects and the app SDK's
	// issuer URL, so use the same host/scheme/default-port canonicalization the
	// gate applies when it validates RAILGRID_AUTH_ISSUER.
	hubPublicURL = canonicalHubURL(hubPublicURL)
	hubInsecure := "false"
	if strings.EqualFold(strings.TrimSpace(os.Getenv("RAILGRID_ACCESS_HUB_INSECURE")), "true") {
		hubInsecure = "true"
	}
	return map[string]string{
		accessProxyImageToken: image,
		hubURLToken:           hubURL,
		hubPublicURLToken:     hubPublicURL,
		hubInsecureToken:      hubInsecure,
	}
}

// PrivateAccessConfigured reports whether the access gate this backend
// renders can serve private access: it needs a hub to sign a browser in at
// (RAILGRID_ACCESS_HUB_PUBLIC_URL, RAILGRID_ACCESS_HUB_URL), and exits without
// one.
func PrivateAccessConfigured() bool {
	return accessGateTokens()[hubURLToken] != ""
}

func canonicalHubURL(raw string) string {
	if normalized, err := huborigin.Normalize(raw); err == nil {
		return normalized
	}
	// Preserve the previous substitution behavior for malformed optional
	// values. The access proxy validates configured hub URLs before use, and
	// Railgrid Auth remains disabled unless its required metadata is present.
	return strings.TrimRight(strings.TrimSpace(raw), "/")
}

// appPublicPortSuffix turns RAILGRID_APP_PUBLIC_PORT into the ":<port>" suffix
// spliced into backendConfig JSON/CEL by plain byte substitution. The value is
// operator-provided and substituted unescaped, so accept only a bare port in
// the valid range (a stray quote, ":", or path would corrupt every synthesized
// RGD / produce invalid URLs). Anything else is logged and treated as unset.
func appPublicPortSuffix(raw string) string {
	port := strings.TrimPrefix(strings.TrimSpace(raw), ":")
	if port == "" {
		return ""
	}
	if n, err := strconv.Atoi(port); err == nil && n >= 1 && n <= 65535 {
		return ":" + strconv.Itoa(n)
	}
	klog.Background().Info("ignoring invalid RAILGRID_APP_PUBLIC_PORT (want a bare port number 1-65535)", "value", raw)
	return ""
}

// DefaultNodeDevImage / DefaultUniversalDevImage / DefaultDevAgentImage back
// the dev-overlay images when the env knobs are unset, so a stock deployment
// (and local dev) can run node or universal coding sandboxes out of the box.
// Production should pin digests via RAILGRID_DEV_IMAGE_NODE,
// RAILGRID_DEV_IMAGE_UNIVERSAL, and RAILGRID_DEV_AGENT_IMAGE (they run tenant code —
// see docs/app-studio-template-sandboxes.md §9).
const (
	// DefaultNodeDevImage is a plain node toolchain image — the dev agent is
	// injected by init container, so nothing railgrid-specific is baked in
	// (bookworm, not slim: dev flows need git and the usual build tools).
	DefaultNodeDevImage      = "docker.io/library/node:22-bookworm"
	DefaultUniversalDevImage = "ghcr.io/railgrid/railgrid-universal-dev:latest"
	// DevAgentImageRepository is where provider-release.yaml publishes the
	// dev-agent injector, tagged with the infrastructure provider's own
	// release version (vX.Y.Z) alongside :latest.
	DevAgentImageRepository = "ghcr.io/railgrid/railgrid-dev-agent"
	// DefaultDevAgentImage is the dev-agent default for non-release builds
	// (local `go build`, Tilt, kind side-loading). Release builds default to
	// DevAgentImageRepository:<version> instead — see defaultDevAgentImage.
	DefaultDevAgentImage = DevAgentImageRepository + ":latest"
)

// providerVersion is the provider binary's own release version, handed over
// by main (stamped via -ldflags "-X main.buildVersion=vX.Y.Z" by the provider
// Dockerfile's VERSION build arg). Empty or "dev" for local builds.
var providerVersion string

// releaseVersionRE matches the versions provider-release.yaml publishes
// images under (tag providers/infrastructure/vX.Y.Z, optionally with a
// dot-separated prerelease such as -rc1 / -rc.1). It deliberately rejects
// `git describe` output (v1.2.3-4-gabcdef, -dirty) so an ad-hoc local build
// stamped from git never defaults to a registry tag that was never pushed.
var releaseVersionRE = regexp.MustCompile(`^v[0-9]+\.[0-9]+\.[0-9]+(-[0-9A-Za-z]+(\.[0-9A-Za-z]+)*)?$`)

// SetProviderVersion records the running provider's build version. Call it
// once from main before constructing the backend.
func SetProviderVersion(version string) { providerVersion = strings.TrimSpace(version) }

// IsReleaseVersion reports whether version is a published provider release
// (vX.Y.Z[-prerelease]) — i.e. one whose companion images exist in the
// registry under that exact tag.
func IsReleaseVersion(version string) bool {
	return releaseVersionRE.MatchString(version) && !strings.HasSuffix(version, "-dirty")
}

// defaultDevAgentImage is the dev-agent injector image used when
// RAILGRID_DEV_AGENT_IMAGE is unset. A release build pins the dev agent shipped
// in the SAME release (DevAgentImageRepository:<version>): a mutable :latest
// combined with the injector's IfNotPresent pull policy would keep whatever
// :latest a node cached first, so provider upgrades would never reach
// sandboxes. Non-release builds keep :latest so kind/Tilt flows that
// side-load a locally built :latest keep working.
func defaultDevAgentImage() string {
	if IsReleaseVersion(providerVersion) {
		return DevAgentImageRepository + ":" + providerVersion
	}
	return DefaultDevAgentImage
}

// devImageTokens collects the platform-managed dev-mode images: every
// RAILGRID_DEV_IMAGE_<TOOLCHAIN> env var becomes ${railgrid.devImage.<toolchain>}
// (underscores → dashes, lowercased), plus the agent injector image. The node
// toolchain and the agent get in-binary defaults; any other toolchain a
// template references without configuration fails that template's setup with
// a pointer to the missing env var (see applyDevOverlay).
func devImageTokens() map[string]string {
	out := map[string]string{
		devImageTokenPrefix + "node}":      DefaultNodeDevImage,
		devImageTokenPrefix + "universal}": DefaultUniversalDevImage,
		devAgentImageToken:                 defaultDevAgentImage(),
	}
	const envPrefix = "RAILGRID_DEV_IMAGE_"
	for _, kv := range os.Environ() {
		k, v, ok := strings.Cut(kv, "=")
		if !ok || v == "" || !strings.HasPrefix(k, envPrefix) {
			continue
		}
		toolchain := strings.ToLower(strings.ReplaceAll(strings.TrimPrefix(k, envPrefix), "_", "-"))
		if toolchain == "" {
			continue
		}
		out[devImageTokenPrefix+toolchain+"}"] = v
	}
	if v := os.Getenv("RAILGRID_DEV_AGENT_IMAGE"); v != "" {
		out[devAgentImageToken] = v
	}
	return out
}

// ResolveDevelopmentImageToken resolves the platform-owned image token from a
// Template development component using the same environment/default mapping
// used when synthesizing the development overlay. Callers must never accept a
// tenant-provided image string; only the reserved token family is valid.
func ResolveDevelopmentImageToken(token string) (string, error) {
	token = strings.TrimSpace(token)
	if !strings.HasPrefix(token, devImageTokenPrefix) || !strings.HasSuffix(token, "}") {
		return "", fmt.Errorf("development image %q is not a reserved platform token", token)
	}
	image := strings.TrimSpace(devImageTokens()[token])
	if image == "" {
		return "", fmt.Errorf("development image token %q is not configured", token)
	}
	return image, nil
}

// Name returns "kro".
func (b *Backend) Name() string { return Name }

// SetupTemplate derives the RGD from the Template and applies it to the
// runtime cluster. Idempotent: re-applies on every reconcile pass. A build
// error (malformed schema/backendConfig) is returned so the Template
// controller surfaces BackendError; a successful apply reports Ready=true.
func (b *Backend) SetupTemplate(ctx context.Context, tmpl *infrav1alpha1.Template) (backend.TemplateStatus, error) {
	// The Template controller gates this platform-owned entry by feature flag,
	// but the backend also fails closed regardless of that flag. This protects
	// direct SetupTemplate callers and prevents a mutable tenant-code image from
	// reaching the runtime cluster during a gate/configuration race.
	if tmpl.Name == infrav1alpha1.UniversalCodingSandboxTemplateName {
		if err := validateUniversalDevImages(b.tokens); err != nil {
			return backend.TemplateStatus{Ready: false, Message: err.Error()}, fmt.Errorf("template %q: %w", tmpl.Name, err)
		}
	}
	rgd, err := buildRGD(tmpl, b.tokens)
	if err != nil {
		return backend.TemplateStatus{Ready: false, Message: err.Error()}, err
	}
	live, err := b.applyRGD(ctx, rgd)
	if err != nil {
		return backend.TemplateStatus{Ready: false, Message: "applying RGD: " + err.Error()}, err
	}
	// kro's verdict is asynchronous; the Template controller watches the RGD
	// so a later Inactive/Active flip re-enters here promptly. Only a verdict
	// already on the object is reported now — "not observed yet" stays Ready
	// as it always has.
	if msg, rejected := rgdRejected(live); rejected {
		klog.FromContext(ctx).WithName("backend.kro").Info("kro rejected ResourceGraphDefinition",
			"template", tmpl.Name, "rgd", tmpl.Name, "message", msg)
		return backend.TemplateStatus{Ready: false, Message: msg}, nil
	}
	klog.FromContext(ctx).WithName("backend.kro").Info("applied ResourceGraphDefinition to runtime cluster",
		"template", tmpl.Name, "rgd", tmpl.Name)
	return backend.TemplateStatus{Ready: true, Message: "RGD applied to runtime cluster"}, nil
}

func validateUniversalDevImages(tokens map[string]string) error {
	for _, image := range []struct {
		name  string
		token string
	}{
		{name: "universal", token: devImageTokenPrefix + "universal}"},
		{name: "dev agent", token: devAgentImageToken},
	} {
		if err := infrav1alpha1.ValidateImmutableImageRef(strings.TrimSpace(tokens[image.token])); err != nil {
			return fmt.Errorf("universal coding sandbox %s image: %w", image.name, err)
		}
	}
	return nil
}

// TeardownTemplate removes the Template's RGD from the runtime cluster. kro
// then garbage-collects the generated CRD + stops the dynamic watch. 404 is
// success (already gone). Idempotent.
func (b *Backend) TeardownTemplate(ctx context.Context, tmpl *infrav1alpha1.Template) error {
	err := b.runtime.Resource(rgdGVR).Delete(ctx, tmpl.Name, metav1.DeleteOptions{})
	if err != nil && !apierrors.IsNotFound(err) {
		return fmt.Errorf("deleting RGD %q: %w", tmpl.Name, err)
	}
	return nil
}

// Run blocks until ctx is cancelled. Instance reconciliation is owned by the
// kro controller (which watches the RGDs this backend writes), so there is
// no per-process loop to run here. vwConfig is unused for the same reason.
func (b *Backend) Run(ctx context.Context, _ *rest.Config) error {
	klog.FromContext(ctx).WithName("backend.kro").Info("kro backend ready (RGDs authored on the runtime cluster; reconciliation handled by the kro controller)")
	<-ctx.Done()
	return nil
}

// applyRGD creates or updates the RGD on the runtime cluster, preserving the
// server-assigned resourceVersion on update so it's a compare-and-set. An
// update is only written when the desired spec or labels actually differ —
// an unconditional update bumps the RGD's generation, which makes kro
// re-reconcile every instance of the template (recreating includeWhen-gated
// Jobs and the like) on every Template reconcile pass.
//
// Returns the live RGD as last seen (the existing object when nothing had to
// change, else the server's response), so the caller can read kro's verdict
// off its status; nil when the object was racing another creator.
func (b *Backend) applyRGD(ctx context.Context, rgd *unstructured.Unstructured) (*unstructured.Unstructured, error) {
	existing, err := b.runtime.Resource(rgdGVR).Get(ctx, rgd.GetName(), metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		created, err := b.runtime.Resource(rgdGVR).Create(ctx, rgd, metav1.CreateOptions{})
		if err != nil {
			if apierrors.IsAlreadyExists(err) {
				return nil, nil
			}
			return nil, fmt.Errorf("create: %w", err)
		}
		return created, nil
	}
	if err != nil {
		return nil, fmt.Errorf("get: %w", err)
	}

	existingSpec, _, _ := unstructured.NestedMap(existing.Object, "spec")
	desiredSpec, _, _ := unstructured.NestedMap(rgd.Object, "spec")
	labelsCurrent := true
	for k, v := range rgd.GetLabels() {
		if existing.GetLabels()[k] != v {
			labelsCurrent = false
			break
		}
	}
	if labelsCurrent && equality.Semantic.DeepEqual(existingSpec, desiredSpec) {
		return existing, nil
	}

	rgd.SetResourceVersion(existing.GetResourceVersion())
	updated, err := b.runtime.Resource(rgdGVR).Update(ctx, rgd, metav1.UpdateOptions{})
	if err != nil {
		return nil, fmt.Errorf("update: %w", err)
	}
	return updated, nil
}

// rgdRejected reads kro's verdict off an RGD: kro marks status.state
// Inactive when the graph is not accepted (invalid schema/resources), the
// generated CRD did not establish, or its instance controller failed to
// start. The message gathers the False conditions so the Template's
// BackendReady says why. A missing status (kro has not observed the object
// yet) is not a rejection. A verdict on an older generation is ignored when
// the conditions say which generation they observed.
func rgdRejected(rgd *unstructured.Unstructured) (string, bool) {
	if rgd == nil {
		return "", false
	}
	state, _, _ := unstructured.NestedString(rgd.Object, "status", "state")
	if state != "Inactive" {
		return "", false
	}
	conditions, _, _ := unstructured.NestedSlice(rgd.Object, "status", "conditions")
	var reasons []string
	for _, raw := range conditions {
		cond, ok := raw.(map[string]any)
		if !ok || cond["status"] != "False" {
			continue
		}
		if observed, ok := cond["observedGeneration"].(int64); ok && observed != rgd.GetGeneration() {
			continue
		}
		condType, _ := cond["type"].(string)
		msg, _ := cond["message"].(string)
		if condType == "Ready" && msg == "" {
			continue
		}
		reasons = append(reasons, condType+": "+msg)
	}
	if len(reasons) == 0 {
		return "kro reports the ResourceGraphDefinition Inactive", true
	}
	return "kro reports the ResourceGraphDefinition Inactive (" + strings.Join(reasons, "; ") + ")", true
}
