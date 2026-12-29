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

package bindings

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/netip"
	"regexp"
	"sort"
	"strconv"
	"strings"

	appsv1alpha1 "github.com/railgrid/railgrid/pkg/addons/apps/apis/v1alpha1"
)

// productionInstanceNameMaxBase bounds the project's part of a production
// Instance name, which the Template's child resources suffix further.
const productionInstanceNameMaxBase = 30

// DefaultPublishedImageInput is the single-image input name used by add-on
// and single-container Templates ("image").
const DefaultPublishedImageInput = "image"

// OCI container image reference validation patterns following the OCI
// Distribution Specification grammar.
var (
	ociDigestRe      = regexp.MustCompile(`^(?:sha256:[a-f0-9]{64}|sha512:[a-f0-9]{128})$`)
	ociTagRe         = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9._-]{0,127}$`)
	ociPathSegmentRe = regexp.MustCompile(`^[a-z0-9]+(?:(?:\.|_|__|-+)[a-z0-9]+)*$`)
	ociDomainLabelRe = regexp.MustCompile(`^[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?$`)
)

// IsPublished reports whether p is configured in lightweight published-image
// mode (deploying pre-built container images directly to production without a
// development sandbox or code repository).
func IsPublished(p *appsv1alpha1.Project) bool {
	return p != nil && p.Spec.Published != nil
}

// EffectiveTemplateName returns the Template backing p: spec.template when
// present, otherwise spec.published.template for a published-image project.
func EffectiveTemplateName(p *appsv1alpha1.Project) string {
	if p == nil {
		return ""
	}
	if p.Spec.Template != nil {
		if name := strings.TrimSpace(p.Spec.Template.Name); name != "" {
			return name
		}
	}
	if p.Spec.Published != nil {
		return strings.TrimSpace(p.Spec.Published.Template)
	}
	return ""
}

// ProductionInstanceName is "<project>-prod", the project's part shortened
// with a hash when it exceeds productionInstanceNameMaxBase.
func ProductionInstanceName(p *appsv1alpha1.Project) string {
	if p == nil || strings.TrimSpace(p.Name) == "" {
		return ""
	}
	base := strings.TrimSpace(p.Name)
	if len(base) > productionInstanceNameMaxBase {
		sum := sha256.Sum256([]byte(base))
		base = strings.TrimRight(base[:productionInstanceNameMaxBase-9], "-") + "-" + hex.EncodeToString(sum[:4])
	}
	return base + "-prod"
}

// PullConnectionRef returns the code Connection name used to mint registry
// pull credentials for p's production images: spec.repository.connectionRef
// for repository-backed projects, or spec.published.connectionRef for
// published-image projects.
func PullConnectionRef(p *appsv1alpha1.Project) string {
	if p == nil {
		return ""
	}
	if p.Spec.Repository != nil {
		if ref := strings.TrimSpace(p.Spec.Repository.ConnectionRef); ref != "" {
			return ref
		}
	}
	if p.Spec.Published != nil {
		return strings.TrimSpace(p.Spec.Published.ConnectionRef)
	}
	return ""
}

// ValidatePublished checks that p.Spec.Published is well-formed and does not
// conflict with spec.template or spec.repository.
func ValidatePublished(p *appsv1alpha1.Project) error {
	if p == nil || p.Spec.Published == nil {
		return nil
	}
	if p.Spec.Template != nil || p.Spec.Repository != nil {
		return fmt.Errorf("spec.published cannot be combined with spec.template or spec.repository")
	}
	pub := p.Spec.Published
	if strings.TrimSpace(pub.Template) == "" {
		return fmt.Errorf("spec.published.template is required")
	}
	hasImage := strings.TrimSpace(pub.Image) != ""
	hasImages := len(pub.Images) > 0
	if !hasImage && !hasImages {
		return fmt.Errorf("at least one of spec.published.image or spec.published.images is required")
	}
	if hasImage {
		if _, _, _, ok := ParsePublishedImageRef(pub.Image); !ok {
			return fmt.Errorf("spec.published.image %q must be a valid container image reference with a tag or digest", pub.Image)
		}
	}
	keys := make([]string, 0, len(pub.Images))
	for k := range pub.Images {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		if strings.TrimSpace(k) == "" {
			return fmt.Errorf("spec.published.images contains an empty input name")
		}
		v := pub.Images[k]
		if _, _, _, ok := ParsePublishedImageRef(v); !ok {
			return fmt.Errorf("spec.published.images[%q] = %q must be a valid container image reference with a tag or digest", k, v)
		}
	}
	return nil
}

// ParsePublishedImageRef validates a published container image reference
// following strict OCI Distribution reference syntax and carrying a tag, a
// digest, or both (for example
// "ghcr.io/acme/my-addon/addon@sha256:<64-hex>" or
// "ghcr.io/acme/my-addon/addon:v1.2.3").
func ParsePublishedImageRef(raw string) (image, digest, tag string, ok bool) {
	value := strings.TrimSpace(raw)
	if value == "" || len(value) > 1024 {
		return "", "", "", false
	}
	for i := 0; i < len(value); i++ {
		if value[i] <= 0x20 || value[i] >= 0x7f {
			return "", "", "", false
		}
	}
	if repoAndTag, digestPart, hasDigest := strings.Cut(value, "@"); hasDigest {
		if !validImageDigest(digestPart) {
			return "", "", "", false
		}
		repo := repoAndTag
		lastSlash := strings.LastIndex(repoAndTag, "/")
		if lastColon := strings.LastIndex(repoAndTag, ":"); lastColon > lastSlash {
			tagPart := repoAndTag[lastColon+1:]
			if !validImageTag(tagPart) {
				return "", "", "", false
			}
			tag = tagPart
			repo = repoAndTag[:lastColon]
		}
		if !validImageRepo(repo) {
			return "", "", "", false
		}
		return value, digestPart, tag, true
	}
	lastSlash := strings.LastIndex(value, "/")
	lastColon := strings.LastIndex(value, ":")
	if lastColon <= lastSlash || lastColon == len(value)-1 {
		return "", "", "", false
	}
	repoPart := value[:lastColon]
	tagPart := value[lastColon+1:]
	if !validImageRepo(repoPart) || !validImageTag(tagPart) {
		return "", "", "", false
	}
	return value, "", tagPart, true
}

func validImageTag(tag string) bool {
	return ociTagRe.MatchString(tag)
}

func validImageDigest(digest string) bool {
	return ociDigestRe.MatchString(digest)
}

func validImageRepo(repo string) bool {
	if repo == "" || strings.HasPrefix(repo, "/") || strings.HasSuffix(repo, "/") || strings.Contains(repo, "//") {
		return false
	}
	first, rest, hasSlash := strings.Cut(repo, "/")
	pathPart := repo
	if hasSlash && (strings.ContainsAny(first, ".:") || first == "localhost") {
		if !validRegistryDomain(first) {
			return false
		}
		pathPart = rest
	}
	if pathPart == "" || len(pathPart) > 255 {
		return false
	}
	for _, seg := range strings.Split(pathPart, "/") {
		if !ociPathSegmentRe.MatchString(seg) {
			return false
		}
	}
	return true
}

func validRegistryDomain(domain string) bool {
	if domain == "" || len(domain) > 253 {
		return false
	}
	if strings.HasPrefix(domain, "[") {
		hostPart, rest, ok := strings.Cut(domain[1:], "]")
		if !ok {
			return false
		}
		addr, err := netip.ParseAddr(hostPart)
		if err != nil || !addr.Is6() {
			return false
		}
		if rest == "" {
			return true
		}
		if !strings.HasPrefix(rest, ":") {
			return false
		}
		return validRegistryPort(rest[1:])
	}
	host, port, hasPort := strings.Cut(domain, ":")
	if hasPort && !validRegistryPort(port) {
		return false
	}
	if host == "" {
		return false
	}
	for _, label := range strings.Split(host, ".") {
		if !ociDomainLabelRe.MatchString(label) {
			return false
		}
	}
	return true
}

func validRegistryPort(port string) bool {
	if len(port) == 0 || len(port) > 5 || port[0] == '0' {
		return false
	}
	for i := 0; i < len(port); i++ {
		if port[i] < '0' || port[i] > '9' {
			return false
		}
	}
	n, err := strconv.Atoi(port)
	return err == nil && n >= 1 && n <= 65535
}

// PublishedComponent pairs a Template component name with the production
// image input key it populates (for example Name="web", ImageInput="image").
type PublishedComponent struct {
	Name       string
	ImageInput string
}

// PublishedImageFor resolves the configured image reference for comp from pub,
// preferring spec.published.images[comp.ImageInput], then
// spec.published.images[comp.Name], and finally spec.published.image when
// single is true or comp.ImageInput is DefaultPublishedImageInput.
func PublishedImageFor(pub *appsv1alpha1.ProjectPublishedSpec, comp PublishedComponent, single bool) string {
	if pub == nil {
		return ""
	}
	if v := strings.TrimSpace(pub.Images[comp.ImageInput]); v != "" {
		return v
	}
	if v := strings.TrimSpace(pub.Images[comp.Name]); v != "" {
		return v
	}
	if single || comp.ImageInput == DefaultPublishedImageInput {
		return strings.TrimSpace(pub.Image)
	}
	return ""
}

// WithPublishedImages validates p.Spec.Published and overlays its configured
// container image reference(s) onto a production binding. When components is
// non-empty, only each component's ImageInput key is populated (resolving
// imageInput, component-name alias, or bare spec.published.image via
// PublishedImageFor) so binding values match promote's exact input keys and
// never inject spurious aliases or schema-filtered keys. When components is
// empty (for example when the Template could not be read), it falls back to
// overlaying DefaultPublishedImageInput and spec.published.images directly.
func WithPublishedImages(p *appsv1alpha1.Project, environment string, binding appsv1alpha1.ProjectProviderBindingSpec, components ...PublishedComponent) (appsv1alpha1.ProjectProviderBindingSpec, error) {
	if p == nil || p.Spec.Published == nil || !IsProduction(environment, binding) {
		return binding, nil
	}
	if err := ValidatePublished(p); err != nil {
		return binding, err
	}
	values, err := Values(binding)
	if err != nil {
		return binding, err
	}
	pub := p.Spec.Published
	changed := false
	comps := normalizePublishedComponents(components)
	if len(comps) > 0 {
		for _, comp := range comps {
			if img := PublishedImageFor(pub, comp, len(comps) == 1); img != "" {
				values[comp.ImageInput] = img
				changed = true
			}
		}
		if len(comps) > 1 {
			var missing []string
			seen := make(map[string]struct{}, len(comps))
			for _, comp := range comps {
				if _, ok := seen[comp.ImageInput]; ok {
					continue
				}
				seen[comp.ImageInput] = struct{}{}
				v, _ := values[comp.ImageInput].(string)
				if strings.TrimSpace(v) == "" {
					missing = append(missing, comp.ImageInput)
				}
			}
			if len(missing) > 0 {
				sort.Strings(missing)
				return binding, fmt.Errorf("spec.published.images is missing image reference(s) for template %q input(s): %s",
					EffectiveTemplateName(p), strings.Join(missing, ", "))
			}
		}
	} else {
		if img := strings.TrimSpace(pub.Image); img != "" {
			values[DefaultPublishedImageInput] = img
			changed = true
		}
		keys := make([]string, 0, len(pub.Images))
		for input := range pub.Images {
			keys = append(keys, input)
		}
		sort.Strings(keys)
		for _, k := range keys {
			input, img := strings.TrimSpace(k), strings.TrimSpace(pub.Images[k])
			if input != "" && img != "" {
				values[input] = img
				changed = true
			}
		}
	}
	if !changed {
		return binding, nil
	}
	return withValues(binding, values)
}

func normalizePublishedComponents(raw []PublishedComponent) []PublishedComponent {
	if len(raw) == 0 {
		return nil
	}
	out := make([]PublishedComponent, 0, len(raw))
	for _, c := range raw {
		input := strings.TrimSpace(c.ImageInput)
		if input == "" {
			continue
		}
		out = append(out, PublishedComponent{
			Name:       strings.TrimSpace(c.Name),
			ImageInput: input,
		})
	}
	return out
}
