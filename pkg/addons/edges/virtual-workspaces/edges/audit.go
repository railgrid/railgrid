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

package edges

import (
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"strings"
	"unicode"
	"unicode/utf8"

	utilssh "github.com/railgrid/railgrid/pkg/addons/edges/utils/ssh"
)

// unknownAddr is recorded when no address can be trusted or the candidate is
// not an IP. Better a placeholder than junk echoed into the audit trail.
const unknownAddr = "unknown"

// clientAddr returns the caller's address for audit lines.
//
// Exactly one trusted proxy fronts this handler (kcp), and a
// forwarding proxy APPENDS the peer it saw to X-Forwarded-For. So the LAST hop
// is the address that proxy observed, and every entry to its left is whatever
// the client chose to send — an attacker can prepend anything. Taking the last
// hop is what makes the audit line worth writing. If several trusted proxies
// were ever chained in front of this handler, the rule would become "count back
// from the right by the number of trusted hops" — the leading entries stay
// untrustworthy either way.
//
// With no XFF header the immediate peer (r.RemoteAddr) is the client; its port
// is stripped since only the host identifies the caller. The result is always a
// parsed IP or unknownAddr.
func clientAddr(r *http.Request) string {
	if xff := r.Header.Get("X-Forwarded-For"); strings.TrimSpace(xff) != "" {
		hops := strings.Split(xff, ",")
		return auditIP(hops[len(hops)-1])
	}
	if host, _, err := net.SplitHostPort(r.RemoteAddr); err == nil {
		return auditIP(host)
	}
	return auditIP(r.RemoteAddr)
}

// auditIP validates that s is an IP address and returns its canonical form, or
// unknownAddr. Bracketed IPv6 ("[::1]") is accepted.
func auditIP(s string) string {
	s = strings.TrimSpace(s)
	if strings.HasPrefix(s, "[") && strings.HasSuffix(s, "]") {
		s = s[1 : len(s)-1]
	}
	addr, err := netip.ParseAddr(s)
	if err != nil {
		return unknownAddr
	}
	return addr.String()
}

// maxAuditValueLen bounds a caller-controlled value in an audit line, in runes.
const maxAuditValueLen = 256

// auditTruncationMarker is appended when sanitizeAuditValue cuts a value short,
// so a reader never mistakes a truncated command for the whole one.
const auditTruncationMarker = "...[truncated]"

// sanitizeAuditValue makes a caller-controlled string safe to place in an audit
// line. Newlines and other control characters would otherwise let a caller
// forge additional audit records, and an unbounded value can carry a lot of
// (possibly sensitive) argument text into the log.
//
// Non-printable runes are escaped rather than dropped: this is an audit record,
// so it must stay a faithful, reversible rendering of what was requested.
func sanitizeAuditValue(s string) string {
	var b strings.Builder
	runes := 0
	for _, r := range s {
		if runes >= maxAuditValueLen {
			b.WriteString(auditTruncationMarker)
			break
		}
		runes++
		switch {
		case r == '\\':
			b.WriteString(`\\`)
		case r == utf8.RuneError:
			// Invalid UTF-8 in the input; range yields RuneError per bad byte.
			b.WriteString(`�`)
		case unicode.IsPrint(r):
			b.WriteRune(r)
		default:
			fmt.Fprintf(&b, `\u%04x`, r)
		}
	}
	return b.String()
}

// auditSSHUser renders the SSH username for the audit line. The name is not
// operator-typed: it is what the agent reported in sshCredentials
// (edge_status.go), so a compromised or misbehaving edge could put a newline
// in it and forge audit records exactly like the exec command could.
func auditSSHUser(creds *utilssh.Credentials) string {
	return sanitizeAuditValue(utilssh.Username(creds))
}
