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

package storeutil

import (
	"encoding/json"
	"testing"
)

func TestSanitizeText(t *testing.T) {
	tests := []struct {
		name string
		in   string
		want string
	}{
		{name: "empty", in: "", want: ""},
		{name: "clean fast path", in: "hello world ✓", want: "hello world ✓"},
		{name: "strips vite nul byte", in: "transforming (3) \x00vite/modulepreload-polyfill.js", want: "transforming (3) vite/modulepreload-polyfill.js"},
		{name: "strips multiple nuls", in: "\x00a\x00\x00b\x00", want: "ab"},
		{name: "replaces invalid utf8", in: "ok\xff\xfe!", want: "ok\uFFFD!"},
		{name: "strips nul and replaces invalid utf8", in: "a\x00b\xffc", want: "ab\uFFFDc"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := SanitizeText(tc.in); got != tc.want {
				t.Fatalf("SanitizeText(%q) = %q, want %q", tc.in, got, tc.want)
			}
		})
	}
}

func TestSanitizeJSON(t *testing.T) {
	tests := []struct {
		name string
		in   string
		want string
	}{
		{name: "empty", in: "", want: ""},
		{name: "clean fast path", in: `{"a":"b","n":1}`, want: `{"a":"b","n":1}`},
		{name: "strips escaped nul in value", in: `{"output":"a\u0000b"}`, want: `{"output":"ab"}`},
		{name: "strips escaped nul in key", in: `{"k\u0000ey":"v\u0000al"}`, want: `{"key":"val"}`},
		{name: "preserves literal backslash u0000", in: `{"escaped":"a\\u0000b"}`, want: `{"escaped":"a\\u0000b"}`},
		{name: "triple backslash u0000 keeps escaped backslash", in: `{"s":"a\\\u0000b"}`, want: `{"s":"a\\b"}`},
		{name: "strips raw nul byte", in: "{\"a\":\"x\x00y\"}", want: `{"a":"xy"}`},
		{name: "backslash followed by raw nul drops both", in: "{\"a\":\"x\\\x00\"}", want: `{"a":"x"}`},
		{name: "nested structures remain valid", in: `{"arr":["\u0000x",{"k":"y\u0000z","lit":"\\u0000"}]}`, want: `{"arr":["x",{"k":"yz","lit":"\\u0000"}]}`},
		{name: "replaces invalid utf8", in: "{\"a\":\"x\xffy\"}", want: "{\"a\":\"x\uFFFDy\"}"},
		{name: "invalid utf8 right after backslash", in: "{\"a\":\"x\\\xffy\"}", want: "{\"a\":\"x\\\uFFFDy\"}"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			var raw json.RawMessage
			if tc.in != "" {
				raw = json.RawMessage(tc.in)
			}
			got := SanitizeJSON(raw)
			if tc.in == "" {
				if got != nil {
					t.Fatalf("SanitizeJSON(empty) = %q, want nil", got)
				}
				return
			}
			if string(got) != tc.want {
				t.Fatalf("SanitizeJSON(%q) = %q, want %q", tc.in, got, tc.want)
			}
			if json.Valid(raw) && !json.Valid(got) {
				t.Fatalf("SanitizeJSON produced invalid JSON: %q", got)
			}
		})
	}
}
