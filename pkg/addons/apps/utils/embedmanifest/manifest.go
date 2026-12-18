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

// Package embedmanifest parses, validates, and converts Project
// railgrid-embed.json manifests for work-suite embedding.
package embedmanifest

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	apiextensionsv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"

	appsv1alpha1 "github.com/railgrid/railgrid/pkg/addons/apps/apis/v1alpha1"
)

const (
	FileName          = "railgrid-embed.json"
	Version1          = 1
	MaxBytes          = 32 * 1024
	MaxWidgets        = 24
	MaxProps          = 16
	MaxEnumItems      = 32
	MinHeight         = 160
	MaxHeight         = 1200
	MaxTitleLen       = 80
	MaxDescriptionLen = 240
	MaxRouteLen       = 256
)

var (
	widgetIDPattern = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,62}$`)
	propKeyPattern  = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_-]{0,63}$`)
)

// HeightSpec represents either "auto" or a fixed pixel height in [160, 1200].
type HeightSpec struct {
	Auto   bool
	Pixels int32
}

// AutoHeight returns an automatic height specification.
func AutoHeight() *HeightSpec {
	return &HeightSpec{Auto: true}
}

// FixedHeight returns a pixel height specification.
func FixedHeight(px int32) *HeightSpec {
	return &HeightSpec{Pixels: px}
}

// String returns "auto" or the decimal pixel height.
func (h *HeightSpec) String() string {
	if h == nil || h.Auto {
		return "auto"
	}
	return strconv.FormatInt(int64(h.Pixels), 10)
}

// MarshalJSON encodes "auto" or an integer pixel value.
func (h HeightSpec) MarshalJSON() ([]byte, error) {
	if h.Auto {
		return json.Marshal("auto")
	}
	return json.Marshal(h.Pixels)
}

// UnmarshalJSON decodes "auto" or an integer pixel height.
func (h *HeightSpec) UnmarshalJSON(data []byte) error {
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return errors.New("defaultHeight cannot be null")
	}
	if trimmed[0] == '"' {
		var s string
		if err := json.Unmarshal(trimmed, &s); err != nil {
			return err
		}
		if s != "auto" {
			return fmt.Errorf("defaultHeight string must be \"auto\", got %q", s)
		}
		*h = HeightSpec{Auto: true}
		return nil
	}
	dec := json.NewDecoder(bytes.NewReader(trimmed))
	dec.UseNumber()
	var num json.Number
	if err := dec.Decode(&num); err != nil {
		return fmt.Errorf("defaultHeight must be \"auto\" or an integer in [%d, %d]", MinHeight, MaxHeight)
	}
	val, err := strconv.ParseInt(num.String(), 10, 32)
	if err != nil {
		return fmt.Errorf("defaultHeight must be \"auto\" or an integer in [%d, %d]", MinHeight, MaxHeight)
	}
	if val < MinHeight || val > MaxHeight {
		return fmt.Errorf("defaultHeight %d is outside [%d, %d]", val, MinHeight, MaxHeight)
	}
	*h = HeightSpec{Pixels: int32(val)}
	return nil
}

// Manifest is the parsed railgrid-embed.json document.
type Manifest struct {
	Version int      `json:"version"`
	Widgets []Widget `json:"widgets"`
}

// Widget declares one embeddable route inside a Project.
type Widget struct {
	ID            string       `json:"id"`
	Title         string       `json:"title"`
	Description   string       `json:"description,omitempty"`
	Route         string       `json:"route"`
	DefaultHeight *HeightSpec  `json:"defaultHeight,omitempty"`
	Props         *PropsSchema `json:"props,omitempty"`
}

// PropsSchema is the bounded JSON Schema subset for widget configuration.
type PropsSchema struct {
	Type                 string                `json:"type"`
	AdditionalProperties *bool                 `json:"additionalProperties,omitempty"`
	Properties           map[string]PropSchema `json:"properties,omitempty"`
}

// PropSchema defines one scalar configuration field.
type PropSchema struct {
	Type        string   `json:"type"`
	Title       string   `json:"title,omitempty"`
	Description string   `json:"description,omitempty"`
	Default     any      `json:"default,omitempty"`
	Enum        []any    `json:"enum,omitempty"`
	Minimum     *float64 `json:"minimum,omitempty"`
	Maximum     *float64 `json:"maximum,omitempty"`
	MinLength   *int     `json:"minLength,omitempty"`
	MaxLength   *int     `json:"maxLength,omitempty"`
}

// Parse validates raw railgrid-embed.json bytes and returns the normalized
// Manifest alongside its canonical SHA-256 digest.
func Parse(raw []byte) (*Manifest, string, error) {
	if len(raw) > MaxBytes {
		return nil, "", fmt.Errorf("manifest exceeds %d bytes (%d)", MaxBytes, len(raw))
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	dec.UseNumber()

	var m Manifest
	if err := dec.Decode(&m); err != nil {
		return nil, "", fmt.Errorf("invalid JSON: %w", err)
	}
	if err := dec.Decode(&struct{}{}); err != io.EOF {
		return nil, "", errors.New("unexpected trailing JSON content")
	}

	if err := normalizeAndValidate(&m); err != nil {
		return nil, "", err
	}
	canonical, err := json.Marshal(m)
	if err != nil {
		return nil, "", fmt.Errorf("canonicalize manifest: %w", err)
	}
	sum := sha256.Sum256(canonical)
	return &m, "sha256:" + hex.EncodeToString(sum[:]), nil
}

func normalizeAndValidate(m *Manifest) error {
	if m.Version != Version1 {
		return fmt.Errorf("unsupported manifest version %d: want %d", m.Version, Version1)
	}
	if m.Widgets == nil {
		return errors.New("widgets array is required")
	}
	if len(m.Widgets) > MaxWidgets {
		return fmt.Errorf("too many widgets (%d): max %d", len(m.Widgets), MaxWidgets)
	}
	seenIDs := make(map[string]struct{}, len(m.Widgets))
	for i := range m.Widgets {
		w := &m.Widgets[i]
		if !widgetIDPattern.MatchString(w.ID) {
			return fmt.Errorf("widgets[%d].id %q must match %s", i, w.ID, widgetIDPattern.String())
		}
		if _, dup := seenIDs[w.ID]; dup {
			return fmt.Errorf("duplicate widget id %q", w.ID)
		}
		seenIDs[w.ID] = struct{}{}

		title := strings.TrimSpace(w.Title)
		if title == "" || utf8.RuneCountInString(title) > MaxTitleLen || hasControlChars(title) {
			return fmt.Errorf("widgets[%d].title must be 1..%d printable characters", i, MaxTitleLen)
		}
		w.Title = title

		if utf8.RuneCountInString(w.Description) > MaxDescriptionLen || hasControlChars(w.Description) {
			return fmt.Errorf("widgets[%d].description must be at most %d printable characters", i, MaxDescriptionLen)
		}
		if err := ValidateRoute(w.Route); err != nil {
			return fmt.Errorf("widgets[%d].route: %w", i, err)
		}
		if w.DefaultHeight == nil {
			w.DefaultHeight = AutoHeight()
		} else if !w.DefaultHeight.Auto && (w.DefaultHeight.Pixels < MinHeight || w.DefaultHeight.Pixels > MaxHeight) {
			return fmt.Errorf("widgets[%d].defaultHeight %d is outside [%d, %d]", i, w.DefaultHeight.Pixels, MinHeight, MaxHeight)
		}
		if w.Props != nil {
			if err := validatePropsSchema(w.Props); err != nil {
				return fmt.Errorf("widgets[%d].props: %w", i, err)
			}
		}
	}
	return nil
}

// ValidateRoute checks that a widget or embed route is a safe relative path
// starting with '/' with no scheme, host, query, fragment, or traversal.
func ValidateRoute(route string) error {
	if route == "" {
		return errors.New("route is required")
	}
	if len(route) > MaxRouteLen {
		return fmt.Errorf("route exceeds %d bytes", MaxRouteLen)
	}
	if !strings.HasPrefix(route, "/") {
		return errors.New("route must start with '/'")
	}
	if strings.HasPrefix(route, "//") {
		return errors.New("route cannot start with '//'")
	}
	if strings.ContainsAny(route, "?#\\\"'") {
		return errors.New("route cannot contain '?', '#', '\\', or quotes")
	}
	for _, r := range route {
		if unicode.IsSpace(r) || unicode.IsControl(r) {
			return errors.New("route cannot contain whitespace or control characters")
		}
	}
	for _, seg := range strings.Split(route[1:], "/") {
		if seg == "." || seg == ".." {
			return errors.New("route cannot contain '.' or '..' segments")
		}
		decoded, err := url.PathUnescape(seg)
		if err != nil {
			return errors.New("route contains invalid percent-encoding")
		}
		if decoded == "." || decoded == ".." || strings.ContainsAny(decoded, "/\\?#\"'") {
			return errors.New("route cannot contain encoded traversal or delimiter characters")
		}
		for _, r := range decoded {
			if unicode.IsSpace(r) || unicode.IsControl(r) {
				return errors.New("route cannot contain encoded whitespace or control characters")
			}
		}
	}
	return nil
}

func validatePropsSchema(ps *PropsSchema) error {
	if ps.Type != "object" {
		return fmt.Errorf("type must be \"object\", got %q", ps.Type)
	}
	if ps.AdditionalProperties != nil && *ps.AdditionalProperties {
		return errors.New("additionalProperties must be false when specified")
	}
	if len(ps.Properties) > MaxProps {
		return fmt.Errorf("too many properties (%d): max %d", len(ps.Properties), MaxProps)
	}
	for key, prop := range ps.Properties {
		if !propKeyPattern.MatchString(key) {
			return fmt.Errorf("property key %q must match %s", key, propKeyPattern.String())
		}
		norm, err := validatePropSchema(prop)
		if err != nil {
			return fmt.Errorf("properties.%s: %w", key, err)
		}
		ps.Properties[key] = norm
	}
	return nil
}

func validatePropSchema(p PropSchema) (PropSchema, error) {
	switch p.Type {
	case "string", "number", "integer", "boolean":
	default:
		return p, fmt.Errorf("unsupported type %q (allowed: string, number, integer, boolean)", p.Type)
	}
	if utf8.RuneCountInString(p.Title) > MaxTitleLen || hasControlChars(p.Title) {
		return p, fmt.Errorf("title must be at most %d printable characters", MaxTitleLen)
	}
	if utf8.RuneCountInString(p.Description) > MaxDescriptionLen || hasControlChars(p.Description) {
		return p, fmt.Errorf("description must be at most %d printable characters", MaxDescriptionLen)
	}
	if p.Minimum != nil || p.Maximum != nil {
		if p.Type != "number" && p.Type != "integer" {
			return p, errors.New("minimum/maximum are only valid on number or integer properties")
		}
		if p.Minimum != nil && (math.IsNaN(*p.Minimum) || math.IsInf(*p.Minimum, 0)) {
			return p, errors.New("minimum must be finite")
		}
		if p.Maximum != nil && (math.IsNaN(*p.Maximum) || math.IsInf(*p.Maximum, 0)) {
			return p, errors.New("maximum must be finite")
		}
		if p.Minimum != nil && p.Maximum != nil && *p.Minimum > *p.Maximum {
			return p, errors.New("minimum cannot exceed maximum")
		}
	}
	if p.MinLength != nil || p.MaxLength != nil {
		if p.Type != "string" {
			return p, errors.New("minLength/maxLength are only valid on string properties")
		}
		if p.MinLength != nil && *p.MinLength < 0 {
			return p, errors.New("minLength cannot be negative")
		}
		if p.MaxLength != nil && *p.MaxLength < 0 {
			return p, errors.New("maxLength cannot be negative")
		}
		if p.MinLength != nil && p.MaxLength != nil && *p.MinLength > *p.MaxLength {
			return p, errors.New("minLength cannot exceed maxLength")
		}
	}
	if len(p.Enum) > MaxEnumItems {
		return p, fmt.Errorf("enum exceeds %d items", MaxEnumItems)
	}
	normEnum := make([]any, 0, len(p.Enum))
	for i, item := range p.Enum {
		val, err := normalizeScalar(p.Type, item, p)
		if err != nil {
			return p, fmt.Errorf("enum[%d]: %w", i, err)
		}
		normEnum = append(normEnum, val)
	}
	if len(p.Enum) > 0 {
		p.Enum = normEnum
	}
	if p.Default != nil {
		val, err := normalizeScalar(p.Type, p.Default, p)
		if err != nil {
			return p, fmt.Errorf("default: %w", err)
		}
		if len(p.Enum) > 0 && !containsScalar(p.Enum, val) {
			return p, errors.New("default must be one of the declared enum values")
		}
		p.Default = val
	}
	return p, nil
}

func normalizeScalar(kind string, raw any, p PropSchema) (any, error) {
	switch kind {
	case "string":
		s, ok := raw.(string)
		if !ok {
			return nil, errors.New("expected string")
		}
		n := utf8.RuneCountInString(s)
		if p.MinLength != nil && n < *p.MinLength {
			return nil, fmt.Errorf("string length %d < minLength %d", n, *p.MinLength)
		}
		if p.MaxLength != nil && n > *p.MaxLength {
			return nil, fmt.Errorf("string length %d > maxLength %d", n, *p.MaxLength)
		}
		return s, nil
	case "boolean":
		b, ok := raw.(bool)
		if !ok {
			return nil, errors.New("expected boolean")
		}
		return b, nil
	case "integer":
		f, i, isInt, err := asNumber(raw)
		if err != nil || !isInt {
			return nil, errors.New("expected integer")
		}
		if p.Minimum != nil && f < *p.Minimum {
			return nil, fmt.Errorf("value %v < minimum %v", f, *p.Minimum)
		}
		if p.Maximum != nil && f > *p.Maximum {
			return nil, fmt.Errorf("value %v > maximum %v", f, *p.Maximum)
		}
		return i, nil
	case "number":
		f, _, _, err := asNumber(raw)
		if err != nil {
			return nil, errors.New("expected number")
		}
		if p.Minimum != nil && f < *p.Minimum {
			return nil, fmt.Errorf("value %v < minimum %v", f, *p.Minimum)
		}
		if p.Maximum != nil && f > *p.Maximum {
			return nil, fmt.Errorf("value %v > maximum %v", f, *p.Maximum)
		}
		return f, nil
	default:
		return nil, fmt.Errorf("unsupported type %q", kind)
	}
}

func asNumber(raw any) (float64, int64, bool, error) {
	switch v := raw.(type) {
	case json.Number:
		f, err := v.Float64()
		if err != nil || math.IsNaN(f) || math.IsInf(f, 0) {
			return 0, 0, false, errors.New("invalid number")
		}
		if i, err := strconv.ParseInt(v.String(), 10, 64); err == nil {
			return f, i, true, nil
		}
		return f, 0, false, nil
	case float64:
		if math.IsNaN(v) || math.IsInf(v, 0) {
			return 0, 0, false, errors.New("invalid number")
		}
		// float64(math.MaxInt64) rounds up to 2^63 (9223372036854775808.0),
		// which overflows int64 to MinInt64 if cast directly.
		const maxExactInt64Float = 9223372036854775808.0
		if math.Trunc(v) == v && v >= math.MinInt64 && v < maxExactInt64Float {
			return v, int64(v), true, nil
		}
		return v, 0, false, nil
	case int64:
		return float64(v), v, true, nil
	case int:
		return float64(v), int64(v), true, nil
	default:
		return 0, 0, false, errors.New("not a number")
	}
}

func containsScalar(list []any, target any) bool {
	for _, item := range list {
		if item == target {
			return true
		}
	}
	return false
}

func hasControlChars(s string) bool {
	for _, r := range s {
		if unicode.IsControl(r) {
			return true
		}
	}
	return false
}

// ToProjectEmbedSpec converts a validated Manifest into the CRD ProjectEmbedSpec.
func ToProjectEmbedSpec(m *Manifest, digest string) (*appsv1alpha1.ProjectEmbedSpec, error) {
	if m == nil {
		return nil, nil
	}
	spec := &appsv1alpha1.ProjectEmbedSpec{
		Version:        int32(m.Version),
		ManifestDigest: digest,
		Widgets:        make([]appsv1alpha1.ProjectEmbedWidgetSpec, 0, len(m.Widgets)),
	}
	for _, w := range m.Widgets {
		ws := appsv1alpha1.ProjectEmbedWidgetSpec{
			ID:            w.ID,
			Title:         w.Title,
			Description:   w.Description,
			Route:         w.Route,
			DefaultHeight: w.DefaultHeight.String(),
		}
		if w.Props != nil {
			ps := &appsv1alpha1.ProjectEmbedPropsSchema{
				Type:                 w.Props.Type,
				AdditionalProperties: w.Props.AdditionalProperties,
			}
			if len(w.Props.Properties) > 0 {
				ps.Properties = make(map[string]appsv1alpha1.ProjectEmbedPropSchema, len(w.Props.Properties))
				for k, p := range w.Props.Properties {
					cp := appsv1alpha1.ProjectEmbedPropSchema{
						Type:        p.Type,
						Title:       p.Title,
						Description: p.Description,
					}
					if p.Minimum != nil {
						v := strconv.FormatFloat(*p.Minimum, 'g', -1, 64)
						cp.Minimum = &v
					}
					if p.Maximum != nil {
						v := strconv.FormatFloat(*p.Maximum, 'g', -1, 64)
						cp.Maximum = &v
					}
					if p.MinLength != nil {
						v := int32(*p.MinLength)
						cp.MinLength = &v
					}
					if p.MaxLength != nil {
						v := int32(*p.MaxLength)
						cp.MaxLength = &v
					}
					if p.Default != nil {
						raw, err := json.Marshal(p.Default)
						if err != nil {
							return nil, fmt.Errorf("marshal default for %q: %w", k, err)
						}
						cp.Default = &apiextensionsv1.JSON{Raw: raw}
					}
					if len(p.Enum) > 0 {
						cp.Enum = make([]apiextensionsv1.JSON, 0, len(p.Enum))
						for _, item := range p.Enum {
							raw, err := json.Marshal(item)
							if err != nil {
								return nil, fmt.Errorf("marshal enum for %q: %w", k, err)
							}
							cp.Enum = append(cp.Enum, apiextensionsv1.JSON{Raw: raw})
						}
					}
					ps.Properties[k] = cp
				}
			}
			ws.Props = ps
		}
		spec.Widgets = append(spec.Widgets, ws)
	}
	return spec, nil
}

// FromProjectEmbedSpec converts a stored CRD ProjectEmbedSpec back into a Manifest.
func FromProjectEmbedSpec(spec *appsv1alpha1.ProjectEmbedSpec) (*Manifest, string, error) {
	if spec == nil {
		return nil, "", nil
	}
	m := &Manifest{
		Version: int(spec.Version),
		Widgets: make([]Widget, 0, len(spec.Widgets)),
	}
	for _, ws := range spec.Widgets {
		var h HeightSpec
		if strings.TrimSpace(ws.DefaultHeight) == "" || ws.DefaultHeight == "auto" {
			h = HeightSpec{Auto: true}
		} else {
			px, err := strconv.ParseInt(ws.DefaultHeight, 10, 32)
			if err != nil {
				return nil, "", fmt.Errorf("widget %q invalid defaultHeight %q: %w", ws.ID, ws.DefaultHeight, err)
			}
			h = HeightSpec{Pixels: int32(px)}
		}
		w := Widget{
			ID:            ws.ID,
			Title:         ws.Title,
			Description:   ws.Description,
			Route:         ws.Route,
			DefaultHeight: &h,
		}
		if ws.Props != nil {
			ps := &PropsSchema{
				Type:                 ws.Props.Type,
				AdditionalProperties: ws.Props.AdditionalProperties,
			}
			if len(ws.Props.Properties) > 0 {
				ps.Properties = make(map[string]PropSchema, len(ws.Props.Properties))
				for k, cp := range ws.Props.Properties {
					p := PropSchema{
						Type:        cp.Type,
						Title:       cp.Title,
						Description: cp.Description,
					}
					if cp.Minimum != nil {
						v, err := strconv.ParseFloat(*cp.Minimum, 64)
						if err != nil {
							return nil, "", fmt.Errorf("parse minimum for %q: %w", k, err)
						}
						p.Minimum = &v
					}
					if cp.Maximum != nil {
						v, err := strconv.ParseFloat(*cp.Maximum, 64)
						if err != nil {
							return nil, "", fmt.Errorf("parse maximum for %q: %w", k, err)
						}
						p.Maximum = &v
					}
					if cp.MinLength != nil {
						v := int(*cp.MinLength)
						p.MinLength = &v
					}
					if cp.MaxLength != nil {
						v := int(*cp.MaxLength)
						p.MaxLength = &v
					}
					if cp.Default != nil && len(cp.Default.Raw) > 0 {
						dec := json.NewDecoder(bytes.NewReader(cp.Default.Raw))
						dec.UseNumber()
						var val any
						if err := dec.Decode(&val); err != nil {
							return nil, "", fmt.Errorf("decode default for %q: %w", k, err)
						}
						p.Default = val
					}
					if len(cp.Enum) > 0 {
						p.Enum = make([]any, 0, len(cp.Enum))
						for _, raw := range cp.Enum {
							dec := json.NewDecoder(bytes.NewReader(raw.Raw))
							dec.UseNumber()
							var val any
							if err := dec.Decode(&val); err != nil {
								return nil, "", fmt.Errorf("decode enum for %q: %w", k, err)
							}
							p.Enum = append(p.Enum, val)
						}
					}
					ps.Properties[k] = p
				}
			}
			w.Props = ps
		}
		m.Widgets = append(m.Widgets, w)
	}
	if err := normalizeAndValidate(m); err != nil {
		return nil, "", err
	}
	return m, spec.ManifestDigest, nil
}
