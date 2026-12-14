// Copyright 2026 The Railgrid Authors.
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
//     http://www.apache.org/licenses/LICENSE-2.0

package secretgen

import (
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"regexp"
	"strings"
	"testing"
)

func dbAnnotations() map[string]string {
	return map[string]string{
		AnnotationPrefix + "password": "random:lowernum:24",
		AnnotationPrefix + "uri":      "template:postgres://appuser:{{password}}@team-db:5432/appdb",
		"unrelated":                   "kept out",
	}
}

func TestFillGeneratesMissingKeysOnce(t *testing.T) {
	spec, err := Parse(dbAnnotations())
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	got, err := Fill(spec, map[string][]byte{"host": []byte("team-db")}, rand.Reader)
	if err != nil {
		t.Fatalf("Fill: %v", err)
	}
	pw := string(got["password"])
	if !regexp.MustCompile(`^[a-z0-9]{24}$`).MatchString(pw) {
		t.Fatalf("password = %q, want 24 of a-z0-9", pw)
	}
	if want := "postgres://appuser:" + pw + "@team-db:5432/appdb"; string(got["uri"]) != want {
		t.Fatalf("uri = %q, want %q", got["uri"], want)
	}
	if _, ok := got["host"]; ok {
		t.Fatal("Fill wrote a key it does not generate")
	}

	// A complete Secret is left alone: nothing rotates.
	data := map[string][]byte{"password": []byte(pw), "uri": got["uri"]}
	again, err := Fill(spec, data, rand.Reader)
	if err != nil || len(again) != 0 {
		t.Fatalf("Fill on a complete Secret = %v, %v; want nothing", again, err)
	}
}

func TestFillRendersOnlyAMissingTemplateFromTheStoredValue(t *testing.T) {
	spec, err := Parse(dbAnnotations())
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	got, err := Fill(spec, map[string][]byte{"password": []byte("kept")}, rand.Reader)
	if err != nil {
		t.Fatalf("Fill: %v", err)
	}
	if len(got) != 1 || string(got["uri"]) != "postgres://appuser:kept@team-db:5432/appdb" {
		t.Fatalf("Fill = %q, want only the uri over the stored password", got)
	}
}

func TestFillBytes(t *testing.T) {
	spec, err := Parse(map[string]string{
		AnnotationPrefix + "token":         "bytes:hex:32",
		AnnotationPrefix + "cookie-secret": "bytes:base64:32",
	})
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	got, err := Fill(spec, nil, rand.Reader)
	if err != nil {
		t.Fatalf("Fill: %v", err)
	}
	if b, err := hex.DecodeString(string(got["token"])); err != nil || len(b) != 32 {
		t.Fatalf("token = %q, want 32 hex-encoded bytes", got["token"])
	}
	if b, err := base64.StdEncoding.DecodeString(string(got["cookie-secret"])); err != nil || len(b) != 32 {
		t.Fatalf("cookie-secret = %q, want 32 base64-encoded bytes", got["cookie-secret"])
	}
}

func TestParseRejects(t *testing.T) {
	for name, tc := range map[string]struct {
		annotations map[string]string
		want        string
	}{
		"unknown kind":      {map[string]string{AnnotationPrefix + "pw": "uuid"}, "is not random"},
		"unknown alphabet":  {map[string]string{AnnotationPrefix + "pw": "random:emoji:8"}, "alphabet"},
		"zero length":       {map[string]string{AnnotationPrefix + "pw": "random:alnum:0"}, "between 1 and"},
		"too long":          {map[string]string{AnnotationPrefix + "pw": "random:alnum:999"}, "between 1 and"},
		"unknown encoding":  {map[string]string{AnnotationPrefix + "pw": "bytes:raw:8"}, "encoding"},
		"dangling ref":      {map[string]string{AnnotationPrefix + "uri": "template:x{{password}}"}, "names no random"},
		"template of templ": {map[string]string{AnnotationPrefix + "pw": "random:alnum:8", AnnotationPrefix + "a": "template:{{pw}}", AnnotationPrefix + "b": "template:{{a}}"}, "names no random"},
		"static template":   {map[string]string{AnnotationPrefix + "host": "template:team-db"}, "reads no generated key"},
		"bad key":           {map[string]string{AnnotationPrefix + "a/b": "random:alnum:8"}, "not a valid Secret key"},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := Parse(tc.annotations)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("Parse error = %v, want it to mention %q", err, tc.want)
			}
		})
	}
}
