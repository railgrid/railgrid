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

package embedmanifest

import (
	"fmt"
	"strings"
	"testing"
)

func TestParseValidAndRoundTrip(t *testing.T) {
	raw := []byte(`{
		"version": 1,
		"widgets": [
			{
				"id": "margin-model",
				"title": "Margin Model",
				"description": "Interactive seat and tier simulator",
				"route": "/margin-model",
				"defaultHeight": 480,
				"props": {
					"type": "object",
					"additionalProperties": false,
					"properties": {
						"seats": {
							"type": "integer",
							"title": "Enterprise Seats",
							"default": 500,
							"minimum": 50,
							"maximum": 2000
						},
						"discount": {
							"type": "number",
							"default": 12.5,
							"minimum": 0,
							"maximum": 35
						},
						"tier": {
							"type": "string",
							"default": "shared",
							"enum": ["shared", "dedicated"],
							"minLength": 3,
							"maxLength": 16
						},
						"showChart": {
							"type": "boolean",
							"default": true
						}
					}
				}
			},
			{
				"id": "overview",
				"title": "Overview",
				"route": "/"
			}
		]
	}`)

	m, digest, err := Parse(raw)
	if err != nil {
		t.Fatalf("Parse failed: %v", err)
	}
	if !strings.HasPrefix(digest, "sha256:") || len(digest) != 71 {
		t.Fatalf("unexpected digest %q", digest)
	}
	if m.Widgets[1].DefaultHeight == nil || !m.Widgets[1].DefaultHeight.Auto {
		t.Fatalf("expected omitted defaultHeight to normalize to auto, got %+v", m.Widgets[1].DefaultHeight)
	}

	spec, err := ToProjectEmbedSpec(m, digest)
	if err != nil {
		t.Fatalf("ToProjectEmbedSpec failed: %v", err)
	}
	rt, rtDigest, err := FromProjectEmbedSpec(spec)
	if err != nil {
		t.Fatalf("FromProjectEmbedSpec failed: %v", err)
	}
	if rtDigest != digest || len(rt.Widgets) != 2 || rt.Widgets[0].DefaultHeight.Pixels != 480 {
		t.Fatalf("unexpected round-trip manifest: %+v digest=%s", rt, rtDigest)
	}
	if rt.Widgets[0].Props.Properties["seats"].Default != int64(500) {
		t.Fatalf("expected integer default 500, got %#v", rt.Widgets[0].Props.Properties["seats"].Default)
	}
}

func TestParseRejectsInvalidManifests(t *testing.T) {
	cases := []struct {
		name string
		raw  string
	}{
		{
			name: "oversized",
			raw:  `{"version":1,"widgets":[{"id":"a","title":"a","route":"/","description":"` + strings.Repeat("x", MaxBytes) + `"}]}`,
		},
		{
			name: "bad version",
			raw:  `{"version":2,"widgets":[]}`,
		},
		{
			name: "missing widgets",
			raw:  `{"version":1}`,
		},
		{
			name: "trailing json",
			raw:  `{"version":1,"widgets":[]}{}`,
		},
		{
			name: "duplicate widget ids",
			raw:  `{"version":1,"widgets":[{"id":"a","title":"A","route":"/a"},{"id":"a","title":"B","route":"/b"}]}`,
		},
		{
			name: "bad widget id",
			raw:  `{"version":1,"widgets":[{"id":"Bad_ID","title":"A","route":"/a"}]}`,
		},
		{
			name: "route missing slash",
			raw:  `{"version":1,"widgets":[{"id":"a","title":"A","route":"margin"}]}`,
		},
		{
			name: "route scheme-relative",
			raw:  `{"version":1,"widgets":[{"id":"a","title":"A","route":"//evil.example/x"}]}`,
		},
		{
			name: "route traversal",
			raw:  `{"version":1,"widgets":[{"id":"a","title":"A","route":"/foo/../bar"}]}`,
		},
		{
			name: "route query",
			raw:  `{"version":1,"widgets":[{"id":"a","title":"A","route":"/foo?bar=1"}]}`,
		},
		{
			name: "height out of bounds",
			raw:  `{"version":1,"widgets":[{"id":"a","title":"A","route":"/","defaultHeight":120}]}`,
		},
		{
			name: "height bad string",
			raw:  `{"version":1,"widgets":[{"id":"a","title":"A","route":"/","defaultHeight":"full"}]}`,
		},
		{
			name: "unsupported $ref in props",
			raw:  `{"version":1,"widgets":[{"id":"a","title":"A","route":"/","props":{"type":"object","properties":{"x":{"type":"string","$ref":"#/foo"}}}}]}`,
		},
		{
			name: "additionalProperties true",
			raw:  `{"version":1,"widgets":[{"id":"a","title":"A","route":"/","props":{"type":"object","additionalProperties":true}}]}`,
		},
		{
			name: "unsupported array type",
			raw:  `{"version":1,"widgets":[{"id":"a","title":"A","route":"/","props":{"type":"object","properties":{"x":{"type":"array"}}}}]}`,
		},
		{
			name: "default outside enum",
			raw:  `{"version":1,"widgets":[{"id":"a","title":"A","route":"/","props":{"type":"object","properties":{"tier":{"type":"string","enum":["a","b"],"default":"c"}}}}]}`,
		},
		{
			name: "integer prop with float default",
			raw:  `{"version":1,"widgets":[{"id":"a","title":"A","route":"/","props":{"type":"object","properties":{"n":{"type":"integer","default":1.5}}}}]}`,
		},
		{
			name: "minimum exceeds maximum",
			raw:  `{"version":1,"widgets":[{"id":"a","title":"A","route":"/","props":{"type":"object","properties":{"n":{"type":"number","minimum":10,"maximum":5}}}}]}`,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if _, _, err := Parse([]byte(tc.raw)); err == nil {
				t.Fatalf("expected error for %s, got nil", tc.name)
			}
		})
	}
}

func TestParseRejectsTooManyWidgetsAndProps(t *testing.T) {
	widgets := make([]string, 0, MaxWidgets+1)
	for i := 0; i < MaxWidgets+1; i++ {
		widgets = append(widgets, fmt.Sprintf(`{"id":"w-%d","title":"W %d","route":"/%d"}`, i, i, i))
	}
	raw := `{"version":1,"widgets":[` + strings.Join(widgets, ",") + `]}`
	if _, _, err := Parse([]byte(raw)); err == nil {
		t.Fatal("expected error for > MaxWidgets")
	}

	props := make([]string, 0, MaxProps+1)
	for i := 0; i < MaxProps+1; i++ {
		props = append(props, fmt.Sprintf(`"p%d":{"type":"string"}`, i))
	}
	rawProps := `{"version":1,"widgets":[{"id":"w","title":"W","route":"/","props":{"type":"object","properties":{` + strings.Join(props, ",") + `}}}]}`
	if _, _, err := Parse([]byte(rawProps)); err == nil {
		t.Fatal("expected error for > MaxProps")
	}
}

func TestParseRejectsEncodedRouteTraversalAndInt64FloatOverflow(t *testing.T) {
	cases := []struct {
		name string
		raw  string
	}{
		{
			name: "encoded dot-dot traversal",
			raw:  `{"version":1,"widgets":[{"id":"a","title":"A","route":"/app/%2e%2e/secret"}]}`,
		},
		{
			name: "encoded slash in segment",
			raw:  `{"version":1,"widgets":[{"id":"a","title":"A","route":"/%2f/evil"}]}`,
		},
		{
			name: "invalid percent encoding",
			raw:  `{"version":1,"widgets":[{"id":"a","title":"A","route":"/%ZZ"}]}`,
		},
		{
			name: "double quote in route",
			raw:  `{"version":1,"widgets":[{"id":"a","title":"A","route":"/app\"evil"}]}`,
		},
		{
			name: "single quote in route",
			raw:  `{"version":1,"widgets":[{"id":"a","title":"A","route":"/app'evil"}]}`,
		},
		{
			name: "encoded double quote in route",
			raw:  `{"version":1,"widgets":[{"id":"a","title":"A","route":"/%22evil"}]}`,
		},
		{
			name: "float64 2^63 integer type mismatch",
			raw:  `{"version":1,"widgets":[{"id":"a","title":"A","route":"/","props":{"type":"object","properties":{"n":{"type":"integer","minimum":0,"default":9223372036854775808}}}}]}`,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if _, _, err := Parse([]byte(tc.raw)); err == nil {
				t.Fatalf("expected error for %s, got nil", tc.name)
			}
		})
	}
}
