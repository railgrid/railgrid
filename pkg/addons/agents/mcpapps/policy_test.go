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

package mcpapps

import (
	"crypto/sha256"
	"encoding/hex"
	"strconv"
	"strings"
	"testing"
)

func TestParseApprovedDefaultsToDenyAndValidatesPins(t *testing.T) {
	if got, err := ParseApproved(""); err != nil || len(got) != 0 {
		t.Fatalf("empty MCP App allowlist = %#v, err=%v", got, err)
	}
	if (Approved{}).Approves("reports", strings.Repeat("a", 64)) || (Approved(nil)).Reviewed("reports") {
		t.Fatal("an empty allowlist approved an app")
	}
	digest := sha256.Sum256([]byte("reviewed HTML"))
	pin := hex.EncodeToString(digest[:])
	got, err := ParseApproved(`{"reports":["` + pin + `"]}`)
	if err != nil {
		t.Fatalf("parse valid allowlist: %v", err)
	}
	if !got.Approves("reports", pin) || got.Approves("other", pin) || got.Approves("reports", strings.ToUpper(pin)) {
		t.Fatalf("allowlist did not require the exact connection and lowercase digest: %#v", got)
	}
	if !got.Reviewed("reports") || got.Reviewed("other") {
		t.Fatalf("reviewed connections: %#v", got)
	}
	got["reports"][0] = strings.Repeat("0", 64)
	if !(Approved{"reports": {pin}}).Approves("reports", pin) {
		t.Fatal("parsed allowlist unexpectedly retained caller-owned slice storage")
	}
}

func TestParseApprovedRejectsMalformedConfiguration(t *testing.T) {
	valid := strings.Repeat("a", 64)
	tooMany := `{`
	for i := range approvedConnectionMaxCount + 1 {
		if i > 0 {
			tooMany += ","
		}
		tooMany += `"c` + strconv.Itoa(i) + `":["` + valid + `"]`
	}
	tooMany += `}`
	for name, raw := range map[string]string{
		"not JSON":             "{",
		"null":                 "null",
		"array":                `["` + valid + `"]`,
		"bad connection":       `{"Reports":["` + valid + `"]}`,
		"dotted connection":    `{"reports.example":["` + valid + `"]}`,
		"bad digest":           `{"reports":["` + strings.Repeat("A", 64) + `"]}`,
		"short digest":         `{"reports":["` + strings.Repeat("a", 63) + `"]}`,
		"empty pin list":       `{"reports":[]}`,
		"duplicate digest":     `{"reports":["` + valid + `","` + valid + `"]}`,
		"duplicate connection": `{"reports":["` + valid + `"],"reports":["` + strings.Repeat("b", 64) + `"]}`,
		"trailing data":        `{"reports":["` + valid + `"]} {}`,
		"too many connections": tooMany,
		"too large":            `{"reports":["` + strings.Repeat("a", 64) + `"]}` + strings.Repeat(" ", approvedDigestsConfigMaxBytes),
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := ParseApproved(raw); err == nil {
				t.Fatal("malformed MCP App allowlist was accepted")
			}
		})
	}
}
