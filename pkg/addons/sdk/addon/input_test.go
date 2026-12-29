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
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestInputValid(t *testing.T) {
	type payload struct {
		Message string `json:"message"`
		Count   int    `json:"count"`
	}

	cases := []struct {
		name string
		body string
		want payload
	}{
		{name: "empty body", body: "", want: payload{}},
		{name: "whitespace only", body: "   \n\t  ", want: payload{}},
		{name: "empty object", body: "{}", want: payload{}},
		{name: "empty object with whitespace", body: " { \n } ", want: payload{}},
		{name: "null input", body: `{"input": null}`, want: payload{}},
		{name: "empty input object", body: `{"input": {}}`, want: payload{}},
		{name: "valid object input", body: `{"input": {"message": "hello", "count": 3}}`, want: payload{Message: "hello", Count: 3}},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodPost, "/verb", strings.NewReader(tc.body))
			var got payload
			if err := Input(req, &got); err != nil {
				t.Fatalf("Input(%q) unexpected error: %v", tc.body, err)
			}
			if got != tc.want {
				t.Fatalf("Input(%q) = %+v, want %+v", tc.body, got, tc.want)
			}
		})
	}

	t.Run("http.NoBody", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodPost, "/verb", nil)
		var got payload
		if err := Input(req, &got); err != nil {
			t.Fatalf("Input(http.NoBody) unexpected error: %v", err)
		}
		if got != (payload{}) {
			t.Fatalf("Input(http.NoBody) = %+v, want zero value", got)
		}
	})

	t.Run("nil r.Body directly", func(t *testing.T) {
		req := &http.Request{}
		var got payload
		if err := Input(req, &got); err != nil {
			t.Fatalf("Input(&http.Request{}) unexpected error: %v", err)
		}
		if got != (payload{}) {
			t.Fatalf("Input(&http.Request{}) = %+v, want zero value", got)
		}
	})

	t.Run("nil request", func(t *testing.T) {
		var got payload
		if err := Input(nil, &got); err != nil {
			t.Fatalf("Input(nil, &got) unexpected error: %v", err)
		}
	})

	t.Run("null input with nil destination", func(t *testing.T) {
		for _, body := range []string{"", "{}", `{"input": null}`, `{"input":   null  }`} {
			req := httptest.NewRequest(http.MethodPost, "/verb", strings.NewReader(body))
			if err := Input(req, nil); err != nil {
				t.Fatalf("Input(%q, nil) unexpected error: %v", body, err)
			}
		}
	})

	t.Run("null input preserves pre-populated defaults", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodPost, "/verb", strings.NewReader(`{"input": null}`))
		got := map[string]string{"default": "kept"}
		if err := Input(req, &got); err != nil {
			t.Fatalf("Input(null, &map) unexpected error: %v", err)
		}
		if got == nil || got["default"] != "kept" {
			t.Fatalf("Input(null, &map) clobbered default: %#v", got)
		}

		req2 := httptest.NewRequest(http.MethodPost, "/verb", strings.NewReader(`{"input": null}`))
		sliceDefault := []string{"a", "b"}
		if err := Input(req2, &sliceDefault); err != nil {
			t.Fatalf("Input(null, &slice) unexpected error: %v", err)
		}
		if len(sliceDefault) != 2 || sliceDefault[0] != "a" || sliceDefault[1] != "b" {
			t.Fatalf("Input(null, &slice) clobbered default: %#v", sliceDefault)
		}
	})

	t.Run("exact maxInputBytes body succeeds", func(t *testing.T) {
		prefix := `{"input":{"message":"`
		suffix := `"}}`
		padLen := maxInputBytes - len(prefix) - len(suffix)
		body := prefix + strings.Repeat("a", padLen) + suffix
		req := httptest.NewRequest(http.MethodPost, "/verb", strings.NewReader(body))
		var got payload
		if err := Input(req, &got); err != nil {
			t.Fatalf("Input(exact 1MiB) unexpected error: %v", err)
		}
		if len(got.Message) != padLen {
			t.Fatalf("len(got.Message) = %d, want %d", len(got.Message), padLen)
		}
	})

	t.Run("non-object input value", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodPost, "/verb", strings.NewReader(`{"input": "direct"}`))
		var got string
		if err := Input(req, &got); err != nil {
			t.Fatalf("Input string unexpected error: %v", err)
		}
		if got != "direct" {
			t.Fatalf("Input string = %q, want %q", got, "direct")
		}
	})
}

func TestInputRejectsInvalidBodies(t *testing.T) {
	type payload struct {
		Status string `json:"status"`
		Count  int    `json:"count"`
	}

	cases := []struct {
		name    string
		body    string
		wantSub string
	}{
		{
			name:    "flat unwrapped single key",
			body:    `{"status":"resolved"}`,
			wantSub: `{"input": ...}`,
		},
		{
			name:    "flat unwrapped single key names key",
			body:    `{"status":"resolved"}`,
			wantSub: "status",
		},
		{
			name:    "flat unwrapped multiple keys sorted",
			body:    `{"z":1,"a":2}`,
			wantSub: "a, z",
		},
		{
			name:    "wrong case Input key",
			body:    `{"Input":{"status":"resolved"}}`,
			wantSub: "Input",
		},
		{
			name:    "unknown sibling key alongside input",
			body:    `{"input":{"status":"resolved"},"extra":true}`,
			wantSub: "extra",
		},
		{
			name:    "unknown sibling keys alongside null input",
			body:    `{"input":null,"z":1,"a":2}`,
			wantSub: "a, z",
		},
		{
			name:    "unknown sibling key mentions envelope",
			body:    `{"input":{},"extra":1}`,
			wantSub: `{"input": ...}`,
		},
		{
			name:    "json null body",
			body:    `null`,
			wantSub: "null",
		},
		{
			name:    "json array body",
			body:    `[1, 2, 3]`,
			wantSub: `{"input": ...}`,
		},
		{
			name:    "json string body",
			body:    `"hello"`,
			wantSub: `{"input": ...}`,
		},
		{
			name:    "json number body",
			body:    `42`,
			wantSub: `{"input": ...}`,
		},
		{
			name:    "json boolean body",
			body:    `true`,
			wantSub: `{"input": ...}`,
		},
		{
			name:    "malformed json",
			body:    `{"input":`,
			wantSub: `{"input": ...}`,
		},
		{
			name:    "trailing content after envelope",
			body:    `{"input":{}} garbage`,
			wantSub: `{"input": ...}`,
		},
		{
			name:    "input payload type mismatch",
			body:    `{"input":{"count":"not-a-number"}}`,
			wantSub: "cannot unmarshal string",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodPost, "/verb", strings.NewReader(tc.body))
			var got payload
			err := Input(req, &got)
			if err == nil {
				t.Fatalf("Input(%q) succeeded, want error containing %q", tc.body, tc.wantSub)
			}
			if !strings.Contains(err.Error(), tc.wantSub) {
				t.Fatalf("Input(%q) error = %q, want substring %q", tc.body, err.Error(), tc.wantSub)
			}
		})
	}

	t.Run("body exceeds maxInputBytes", func(t *testing.T) {
		prefix := `{"input":{"message":"`
		suffix := `"}}`
		padLen := maxInputBytes + 1 - len(prefix) - len(suffix)
		body := prefix + strings.Repeat("a", padLen) + suffix
		req := httptest.NewRequest(http.MethodPost, "/verb", strings.NewReader(body))
		var got payload
		err := Input(req, &got)
		if err == nil {
			t.Fatalf("Input(>1MiB) succeeded, want body-too-large error")
		}
		if !errors.Is(err, ErrInputTooLarge) {
			t.Fatalf("Input(>1MiB) error = %v, want errors.Is(ErrInputTooLarge)", err)
		}
		var maxBytesErr *http.MaxBytesError
		if !errors.As(err, &maxBytesErr) || maxBytesErr.Limit != maxInputBytes {
			t.Fatalf("Input(>1MiB) error = %v, want *http.MaxBytesError{Limit: %d}", err, maxInputBytes)
		}
	})
}
