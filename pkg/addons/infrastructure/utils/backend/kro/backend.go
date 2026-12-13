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
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/rest"
	"k8s.io/klog/v2"

	infrav1alpha1 "github.com/railgrid/railgrid/pkg/addons/infrastructure/apis/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/infrastructure/utils/backend"
	"github.com/railgrid/railgrid/pkg/addons/infrastructure/utils/huborigin"
	runtimekro "github.com/railgrid/railgrid/pkg/addons/infrastructure/utils/kro"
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

// AddonGatewayNamespace is the namespace of the Gateway kcp reaches add-ons
// through, resolved the way ${railgrid.addonGatewayNamespace} is: empty
// when add-ons share the exposure Gateway.
func AddonGatewayNamespace() string {
	if strings.TrimSpace(os.Getenv("RAILGRID_ADDON_GATEWAY_NAME")) == "" {
		return ""
	}
	return strings.TrimSpace(os.Getenv("RAILGRID_ADDON_GATEWAY_NAMESPACE"))
}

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
//   - RAILGRID_ADDON_GATEWAY_NAME / RAILGRID_ADDON_GATEWAY_NAMESPACE /
//     RAILGRID_ADDON_PUBLIC_PORT — the Gateway an add-on Template's TLSRoute
//     attaches to and the port of its TLS listener
//     (${railgrid.addonGatewayName}, ${railgrid.addonGatewayNamespace},
//     ${railgrid.addonPublicPort}). Unset, the exposure Gateway and its port.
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
		addonGatewayNameToken:            strings.TrimSpace(os.Getenv("RAILGRID_ADDON_GATEWAY_NAME")),
		addonGatewayNamespaceToken:       strings.TrimSpace(os.Getenv("RAILGRID_ADDON_GATEWAY_NAMESPACE")),
		addonPublicPortToken:             appPublicPortSuffix(os.Getenv("RAILGRID_ADDON_PUBLIC_PORT")),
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
// the injected development-preview bridge answers. The console is served on
// an address of its own, RAILGRID_CONSOLE_URL, and that origin is the default
// when the variable is set; without it the browser-reachable hub origin is
// taken, for a console served on the hub's address.
// RAILGRID_PREVIEW_BRIDGE_PORTAL_ORIGINS overrides either (for a console
// reached through more than one origin), and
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
	if console := strings.TrimSpace(os.Getenv("RAILGRID_CONSOLE_URL")); console != "" {
		if parsed, err := url.Parse(console); err == nil && (parsed.Scheme == "https" || parsed.Scheme == "http") && parsed.Host != "" {
			return parsed.Scheme + "://" + parsed.Host, "RAILGRID_CONSOLE_URL"
		}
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

// AccessProxyImageRepository is where a release publishes the access gate
// (pkg/addons/infrastructure/access-proxy), tagged with the release's version.
const AccessProxyImageRepository = "ghcr.io/railgrid/railgrid-access-proxy"

// DefaultAccessProxyImage backs ${railgrid.accessProxyImage} in a build that
// is not a release, when RAILGRID_ACCESS_PROXY_IMAGE is unset. A release build
// defaults to AccessProxyImageRepository:<version>, see defaultAccessProxyImage.
// Production should pin a digest: the gate fronts every published app.
const DefaultAccessProxyImage = AccessProxyImageRepository + ":latest"

// defaultAccessProxyImage is the gate's image when RAILGRID_ACCESS_PROXY_IMAGE
// is unset: the one published with this release, or :latest in a build that
// is not one.
func defaultAccessProxyImage() string {
	if IsReleaseVersion(releaseVersion) {
		return AccessProxyImageRepository + ":" + releaseVersion
	}
	return DefaultAccessProxyImage
}

// accessGateTokens resolves the access-gate token family (see rgd.go). The
// hub URLs may legitimately be empty on hubs that never publish privately;
// the gate only requires them in private mode, so empty substitution renders
// a public-only gate rather than failing template setup.
func accessGateTokens() map[string]string {
	image := strings.TrimSpace(os.Getenv("RAILGRID_ACCESS_PROXY_IMAGE"))
	if image == "" {
		image = defaultAccessProxyImage()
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

// DefaultNodeDevImage / DefaultGoDevImage / DefaultUniversalDevImage / DefaultDevAgentImage back
// the dev-overlay images when the env knobs are unset, so a stock deployment
// (and local dev) can run node, go or universal coding sandboxes out of the box.
// Production should pin digests via RAILGRID_DEV_IMAGE_NODE,
// RAILGRID_DEV_IMAGE_UNIVERSAL, and RAILGRID_DEV_AGENT_IMAGE (they run tenant code —
// see docs/app-studio-template-sandboxes.md §9).
const (
	// DefaultNodeDevImage is a plain node toolchain image — the dev agent is
	// injected by init container, so nothing railgrid-specific is baked in
	// (bookworm, not slim: dev flows need git and the usual build tools).
	DefaultNodeDevImage = "docker.io/library/node:22-bookworm"
	// DefaultGoDevImage is the Go toolchain, for add-ons and other Go
	// services developed in a sandbox, on the same terms as node.
	DefaultGoDevImage        = "docker.io/library/golang:1.26-bookworm"
	DefaultUniversalDevImage = "ghcr.io/railgrid/railgrid-universal-dev:latest"
	// AddonDevImageRepository is where a release publishes the add-on
	// sandbox's toolchain image (deploy/Dockerfile.addon-dev: Go and Node,
	// for an add-on and its pages), tagged with the release's version.
	AddonDevImageRepository = "ghcr.io/railgrid/railgrid-addon-dev"
	// DefaultAddonDevImage is its default for non-release builds; the dev
	// loop loads one built from the checkout instead (addon-dev-kind-load).
	DefaultAddonDevImage = AddonDevImageRepository + ":latest"
	// DevAgentImageRepository is where a release publishes the dev agent
	// (pkg/addons/infrastructure/dev-agent), tagged with the release's
	// version (vX.Y.Z).
	DevAgentImageRepository = "ghcr.io/railgrid/railgrid-dev-agent"
	// DefaultDevAgentImage is the dev-agent default for non-release builds
	// (local `go build`, Tilt, kind side-loading). Release builds default to
	// DevAgentImageRepository:<version> instead — see defaultDevAgentImage.
	DefaultDevAgentImage = DevAgentImageRepository + ":latest"
)

// releaseVersion is the version this binary was built as, handed over by
// serve (pkg/version.Version, stamped by deploy/Dockerfile.infrastructure's
// VERSION build arg). Empty or "dev" for local builds.
var releaseVersion string

// releaseVersionRE matches the versions a release publishes images under
// (the tag vX.Y.Z, optionally with a dot-separated prerelease such as
// -rc1 / -rc.1). It deliberately rejects
// `git describe` output (v1.2.3-4-gabcdef, -dirty) so an ad-hoc local build
// stamped from git never defaults to a registry tag that was never pushed.
var releaseVersionRE = regexp.MustCompile(`^v[0-9]+\.[0-9]+\.[0-9]+(-[0-9A-Za-z]+(\.[0-9A-Za-z]+)*)?$`)

// SetVersion records the version this binary was built as. Call it once
// before constructing the backend.
func SetVersion(version string) { releaseVersion = strings.TrimSpace(version) }

// IsReleaseVersion reports whether version is a published release
// (vX.Y.Z[-prerelease]), that is, one whose companion images exist in the
// registry under that exact tag.
func IsReleaseVersion(version string) bool {
	return releaseVersionRE.MatchString(version) && !strings.HasSuffix(version, "-dirty")
}

// defaultDevAgentImage is the dev-agent injector image used when
// RAILGRID_DEV_AGENT_IMAGE is unset. A release build pins the dev agent shipped
// in the SAME release (DevAgentImageRepository:<version>): a mutable :latest
// combined with the injector's IfNotPresent pull policy would keep whatever
// :latest a node cached first, so upgrades would never reach sandboxes. Non-release builds keep :latest so kind/Tilt flows that
// side-load a locally built :latest keep working.
func defaultDevAgentImage() string {
	if IsReleaseVersion(releaseVersion) {
		return DevAgentImageRepository + ":" + releaseVersion
	}
	return DefaultDevAgentImage
}

// defaultAddonDevImage is ${railgrid.devImage.addon} when
// RAILGRID_DEV_IMAGE_ADDON is unset: the image of the same release, for the
// reason defaultDevAgentImage gives.
func defaultAddonDevImage() string {
	if IsReleaseVersion(releaseVersion) {
		return AddonDevImageRepository + ":" + releaseVersion
	}
	return DefaultAddonDevImage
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
		devImageTokenPrefix + "go}":        DefaultGoDevImage,
		devImageTokenPrefix + "universal}": DefaultUniversalDevImage,
		devImageTokenPrefix + "addon}":     defaultAddonDevImage(),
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

// TeardownTemplate removes the Template's RGD from the runtime cluster, once
// no runtime CR of the Template is left.
//
// kro, on an RGD's deletion, stops the instance controller it ran for the
// RGD's kind and deletes the generated CRD only when it runs with
// --allow-crd-deletion (off by default, and railgrid does not set it). So the
// runtime CRs outlive their RGD, nobody reconciles them any more, and
// deleting one then hangs on kro's instance finalizer that no controller
// removes — every Instance finalizer waiting on it would hang with it. (With
// CRD deletion on, the CRD's deletion would cascade to every tenant's runtime
// CR at once.) The RGD is therefore deleted only after the last runtime CR
// went, which the instance controller does as each Instance is finalized;
// until then this returns an error wrapping backend.ErrInstancesRemain.
//
// An RGD of the Template's name that this backend did not author is left
// alone. 404 is success. Idempotent.
func (b *Backend) TeardownTemplate(ctx context.Context, tmpl *infrav1alpha1.Template) error {
	if remaining, err := b.runtimeInstances(ctx, tmpl); err != nil {
		return err
	} else if remaining {
		return fmt.Errorf("%w: runtime %s objects of template %q still exist on the runtime cluster", backend.ErrInstancesRemain, tmpl.Spec.InstanceCRD.Kind, tmpl.Name)
	}
	existing, err := b.runtime.Resource(rgdGVR).Get(ctx, tmpl.Name, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("getting RGD %q: %w", tmpl.Name, err)
	}
	if !authoredRGD(existing, tmpl) {
		klog.FromContext(ctx).WithName("backend.kro").Info("ResourceGraphDefinition was not authored for this template; leaving it", "rgd", tmpl.Name)
		return nil
	}
	uid := existing.GetUID()
	err = b.runtime.Resource(rgdGVR).Delete(ctx, tmpl.Name, metav1.DeleteOptions{Preconditions: &metav1.Preconditions{UID: &uid}})
	if err != nil && !apierrors.IsNotFound(err) {
		return fmt.Errorf("deleting RGD %q: %w", tmpl.Name, err)
	}
	return nil
}

// RuntimeInstanceSelector selects the runtime objects the instance controller
// wrote for a template: its template label and the add-on's managed-by label.
// The Template controller's deletion watch maps the same two labels, so what
// holds a teardown is exactly what can release it.
func RuntimeInstanceSelector(template string) labels.Selector {
	return labels.SelectorFromSet(labels.Set{
		runtimekro.LabelTemplate:  template,
		runtimekro.LabelManagedBy: runtimekro.ManagedByValue,
	})
}

// runtimeInstances reports whether any runtime CR of tmpl — any object of
// its instance kind carrying RuntimeInstanceSelector's labels — exists on
// the runtime cluster. A kind the runtime cluster
// does not serve has none.
func (b *Backend) runtimeInstances(ctx context.Context, tmpl *infrav1alpha1.Template) (bool, error) {
	crd := tmpl.Spec.InstanceCRD
	if crd.Resource == "" || crd.Version == "" {
		return false, nil
	}
	gvr := schema.GroupVersionResource{Group: crd.Group, Version: crd.Version, Resource: crd.Resource}
	list, err := b.runtime.Resource(gvr).List(ctx, metav1.ListOptions{
		LabelSelector: RuntimeInstanceSelector(tmpl.Name).String(),
		Limit:         1,
	})
	if apierrors.IsNotFound(err) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("listing runtime %s objects of template %q: %w", crd.Kind, tmpl.Name, err)
	}
	return len(list.Items) > 0, nil
}

// rgdManagedByLabel / rgdManagedByValue mark the RGDs this backend authors
// (buildRGD); runtimekro.LabelTemplate names the Template.
const (
	rgdManagedByLabel = "app.kubernetes.io/managed-by"
	rgdManagedByValue = "railgrid-infrastructure"
)

// authoredRGD reports whether rgd was authored by this backend for tmpl: it
// carries the managed-by and template labels buildRGD stamps. Only such an
// RGD is updated or deleted; a name match alone adopts nothing.
func authoredRGD(rgd *unstructured.Unstructured, tmpl *infrav1alpha1.Template) bool {
	labels := rgd.GetLabels()
	return labels[rgdManagedByLabel] == rgdManagedByValue && labels[runtimekro.LabelTemplate] == tmpl.Name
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
// off its status; nil when the object was racing another creator. An RGD of
// that name this backend did not author is an error, never adopted.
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
	if existing.GetLabels()[rgdManagedByLabel] != rgdManagedByValue || existing.GetLabels()[runtimekro.LabelTemplate] != rgd.GetLabels()[runtimekro.LabelTemplate] {
		return nil, fmt.Errorf("a ResourceGraphDefinition named %q exists on the runtime cluster and was not authored for this template; it is not adopted", rgd.GetName())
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
