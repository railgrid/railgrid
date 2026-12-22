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
	"crypto/ed25519"
	"crypto/rand"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	gossh "golang.org/x/crypto/ssh"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/klog/v2"
	"sigs.k8s.io/controller-runtime/pkg/client"

	edgesv1alpha1 "github.com/railgrid/railgrid/pkg/addons/edges/apis/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/edges/controllers/sshcredentials"
	utilssh "github.com/railgrid/railgrid/pkg/addons/edges/utils/ssh"
)

// The SSH upgrade must select a subprotocol whenever the client offered one,
// or a browser aborts the connection. kcp strips the bearer protocol on
// success, so normally another one arrives; the bearer protocol is echoed only
// when it is all there is, and is never read as a credential.
func TestSelectSubprotocol(t *testing.T) {
	const bearer = bearerSubprotocolPrefix + "dG9rZW4"
	cases := []struct {
		name    string
		offered []string
		want    string
	}{
		{name: "none offered", want: ""},
		{name: "a plain protocol is echoed", offered: []string{"railgrid.ssh.v1"}, want: "railgrid.ssh.v1"},
		{name: "the bearer protocol is skipped when another is offered", offered: []string{bearer + ", railgrid.ssh.v1"}, want: "railgrid.ssh.v1"},
		{name: "across header lines too", offered: []string{bearer, "railgrid.ssh.v1"}, want: "railgrid.ssh.v1"},
		{name: "the bearer protocol alone is echoed back", offered: []string{bearer}, want: bearer},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			r := httptest.NewRequest(http.MethodGet, "/", nil)
			for _, v := range tc.offered {
				r.Header.Add("Sec-WebSocket-Protocol", v)
			}
			if got := selectSubprotocol(r); got != tc.want {
				t.Fatalf("selectSubprotocol(%q) = %q, want %q", strings.Join(tc.offered, " | "), got, tc.want)
			}
		})
	}
}

func TestSSHHostKeyForPrefersSpecPin(t *testing.T) {
	for _, resource := range []string{linuxServerResource, macOSServerResource} {
		t.Run(resource, func(t *testing.T) {
			edge, _ := edgesv1alpha1.NewServer(resource)
			spec, status := edge.ServerSpec(), edge.ServerStatus()
			status.SSHHostKey = "ssh-ed25519 AAAAstatus"

			key, policy := sshHostKeyFor(spec, status)
			if key != "ssh-ed25519 AAAAstatus" || policy != edgesv1alpha1.SSHHostKeyPolicyStrict {
				t.Fatalf("status key / default policy = %q / %q", key, policy)
			}

			spec.SSHHostKey = " ssh-ed25519 AAAApinned \n"
			spec.SSHHostKeyPolicy = edgesv1alpha1.SSHHostKeyPolicyTOFU
			key, policy = sshHostKeyFor(spec, status)
			if key != "ssh-ed25519 AAAApinned" {
				t.Fatalf("spec pin did not win over status: %q", key)
			}
			if policy != edgesv1alpha1.SSHHostKeyPolicyTOFU {
				t.Fatalf("policy = %q, want tofu", policy)
			}
		})
	}
}

// The views a MacOSServer gives of itself are the object: what is written
// through them is in the object.
func TestMacOSServerViewsAreTheObject(t *testing.T) {
	mac := &edgesv1alpha1.MacOSServer{}
	mac.ServerSpec().SSHPort = 2022
	mac.ServerStatus().SSHHostKey = "ssh-ed25519 AAAAmac"
	mac.ServerStatus().Harnesses = []edgesv1alpha1.HarnessStatus{{Name: edgesv1alpha1.HarnessClaude, Ready: true}}
	if mac.Spec.SSHPort != 2022 || mac.Status.SSHHostKey != "ssh-ed25519 AAAAmac" || len(mac.Status.Harnesses) != 1 {
		t.Fatalf("writes through the views did not reach the object: %+v", mac)
	}
}

// The views a WindowsServer gives of itself are the object: what is written
// through them is in the object.
func TestWindowsServerViewsAreTheObject(t *testing.T) {
	win := &edgesv1alpha1.WindowsServer{}
	win.ServerSpec().SSHPort = 2022
	win.ServerStatus().SSHHostKey = "ssh-ed25519 AAAAwin"
	win.ServerStatus().Harnesses = []edgesv1alpha1.HarnessStatus{{Name: edgesv1alpha1.HarnessClaude, Ready: true}}
	if win.Spec.SSHPort != 2022 || win.Status.SSHHostKey != "ssh-ed25519 AAAAwin" || len(win.Status.Harnesses) != 1 {
		t.Fatalf("writes through the views did not reach the object: %+v", win)
	}
}

// TestClientAddrIgnoresForgedForwardedForHops pins the property the SSH audit
// trail depends on: the trusted proxy in front of this handler APPENDS the peer
// it saw to X-Forwarded-For, so only the last hop is trustworthy. Anything to
// its left was chosen by the caller.
func TestClientAddrIgnoresForgedForwardedForHops(t *testing.T) {
	cases := []struct {
		name       string
		xff        string
		remoteAddr string
		want       string
	}{{
		name:       "forged leading hop is ignored, the appended hop wins",
		xff:        "10.0.0.1, 203.0.113.9",
		remoteAddr: "192.0.2.1:9999",
		want:       "203.0.113.9",
	}, {
		name:       "several forged leading hops are ignored",
		xff:        "1.2.3.4, 5.6.7.8,9.10.11.12,  203.0.113.9",
		remoteAddr: "192.0.2.1:9999",
		want:       "203.0.113.9",
	}, {
		name:       "junk in a leading hop does not poison the result",
		xff:        "not-an-ip\nfake audit line, 203.0.113.9",
		remoteAddr: "192.0.2.1:9999",
		want:       "203.0.113.9",
	}, {
		name:       "a single hop is the appended one",
		xff:        "203.0.113.9",
		remoteAddr: "192.0.2.1:9999",
		want:       "203.0.113.9",
	}, {
		name:       "bracketed IPv6 hop",
		xff:        "10.0.0.1, [2001:db8::2]",
		remoteAddr: "192.0.2.1:9999",
		want:       "2001:db8::2",
	}, {
		name:       "junk in the appended hop yields the placeholder, never the junk",
		xff:        "203.0.113.9, ../../etc/passwd",
		remoteAddr: "192.0.2.1:9999",
		want:       unknownAddr,
	}, {
		name:       "no header falls back to the peer, port stripped",
		remoteAddr: "192.0.2.7:53124",
		want:       "192.0.2.7",
	}, {
		name:       "no header, IPv6 peer, port stripped",
		remoteAddr: "[2001:db8::1]:443",
		want:       "2001:db8::1",
	}, {
		name:       "no header, peer without a port",
		remoteAddr: "192.0.2.7",
		want:       "192.0.2.7",
	}, {
		name:       "whitespace-only header falls back to the peer",
		xff:        "   ",
		remoteAddr: "192.0.2.7:53124",
		want:       "192.0.2.7",
	}, {
		name:       "unparseable peer yields the placeholder",
		remoteAddr: "not-an-address",
		want:       unknownAddr,
	}}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			r := &http.Request{Header: http.Header{}, RemoteAddr: tc.remoteAddr}
			if tc.xff != "" {
				r.Header.Set("X-Forwarded-For", tc.xff)
			}
			if got := clientAddr(r); got != tc.want {
				t.Fatalf("clientAddr = %q, want %q", got, tc.want)
			}
		})
	}
}

// TestSanitizeAuditValueCannotForgeALogLine covers the exec command, which
// arrives as a raw query parameter and lands in a V(0) audit line.
func TestSanitizeAuditValueCannotForgeALogLine(t *testing.T) {
	forged := "uptime\n\"SSH session opened\" caller=\"root\" edge=\"other\""
	got := sanitizeAuditValue(forged)
	if strings.ContainsAny(got, "\n\r") {
		t.Fatalf("sanitized value still carries a line break: %q", got)
	}
	if !strings.Contains(got, `\u000a`) {
		t.Fatalf("newline was dropped rather than escaped: %q", got)
	}
	if !strings.Contains(got, "uptime") || !strings.Contains(got, "SSH session opened") {
		t.Fatalf("sanitized value is not a faithful rendering: %q", got)
	}

	for _, ctrl := range []string{"\r", "\t", "\x00", "\x1b[2J", "\u2028"} {
		s := sanitizeAuditValue("a" + ctrl + "b")
		if strings.Contains(s, ctrl) {
			t.Fatalf("control sequence %q survived sanitization: %q", ctrl, s)
		}
	}

	if got := sanitizeAuditValue(`a\b`); got != `a\\b` {
		t.Fatalf("backslash not escaped: %q", got)
	}

	// Ordinary commands, including non-ASCII text, pass through untouched.
	for _, ok := range []string{"", "systemctl restart nginx", "echo 'héllo wörld'"} {
		if got := sanitizeAuditValue(ok); got != ok {
			t.Fatalf("sanitizeAuditValue(%q) = %q, want it unchanged", ok, got)
		}
	}
}

// TestAuditSSHUserCannotForgeALogLine: the SSH username in the "SSH session
// opened" audit line comes from the agent-reported sshCredentials, and klog
// renders a string carrying "\n" as an unquoted multi-line block.
func TestAuditSSHUserCannotForgeALogLine(t *testing.T) {
	forged := "root\n\"SSH session opened\" caller=\"eve\" edge=\"other\""
	got := auditSSHUser(&utilssh.Credentials{Username: forged})
	if strings.ContainsAny(got, "\n\r") {
		t.Fatalf("audit username still carries a line break: %q", got)
	}
	if !strings.Contains(got, `\u000a`) || !strings.Contains(got, "root") {
		t.Fatalf("audit username is not a faithful escaped rendering: %q", got)
	}
	if got := auditSSHUser(&utilssh.Credentials{Username: "deploy"}); got != "deploy" {
		t.Fatalf("ordinary username changed: %q", got)
	}
	if got := auditSSHUser(nil); got != "root" {
		t.Fatalf("nil credentials: %q, want the default user", got)
	}
}

func TestSanitizeAuditValueTruncatesAndMarksIt(t *testing.T) {
	long := strings.Repeat("a", maxAuditValueLen*3)
	got := sanitizeAuditValue(long)
	if !strings.HasSuffix(got, auditTruncationMarker) {
		t.Fatalf("truncation is not marked: %q", got)
	}
	if want := maxAuditValueLen + len(auditTruncationMarker); len(got) != want {
		t.Fatalf("truncated length = %d, want %d", len(got), want)
	}
	if s := sanitizeAuditValue(strings.Repeat("a", maxAuditValueLen)); strings.Contains(s, auditTruncationMarker) {
		t.Fatalf("a value at the cap was marked truncated: %q", s)
	}
}

// testHostKey is a fresh sshd host public key in authorized_keys form.
func testHostKey(t *testing.T) string {
	t.Helper()
	public, _, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	key, err := gossh.NewPublicKey(public)
	if err != nil {
		t.Fatal(err)
	}
	return strings.TrimSpace(string(gossh.MarshalAuthorizedKey(key)))
}

// A Mac's agent hands its SSH credentials over like a Linux server's: the
// verb writes them into a Secret of the Mac's own, owned by it, which does not
// collide with a Linux server of the same name. What a session then uses is
// what the SSH credentials reconciler derives from that Secret.
func TestSSHCredentialsOnAMac(t *testing.T) {
	hostKey := testHostKey(t)
	namespace := &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: sshcredentials.Namespace}}
	tenant := newFakeTenant(edgeObject(linuxServerResource, "LinuxServer", "box"), edgeObject(macOSServerResource, "MacOSServer", "box"), namespace)
	s := testServer(tenant)
	body := `{"username":"me","password":"pw","hostKey":"` + hostKey + `"}`
	r := httptest.NewRequest(http.MethodPost, verbPath(macOSServerResource, "box", VerbSSHCredentials, ""), strings.NewReader(body))
	r.Header.Set("Authorization", "Bearer "+testUser)
	r.Header.Set("Content-Type", "application/json")
	rr := httptest.NewRecorder()
	s.Handler().ServeHTTP(rr, r)
	if rr.Code != http.StatusNoContent {
		t.Fatalf("ssh-credentials on a Mac = %d %s", rr.Code, rr.Body.String())
	}

	// The verb wrote the Secret and nothing else.
	mac := &edgesv1alpha1.MacOSServer{}
	if err := tenant.Client.Get(t.Context(), client.ObjectKey{Name: "box"}, mac); err != nil {
		t.Fatal(err)
	}
	if mac.Status.SSHCredentials != nil || mac.Status.SSHHostKey != "" {
		t.Fatalf("the verb wrote the Mac's status: %+v", mac.Status)
	}
	secret := &corev1.Secret{}
	name := sshcredentials.SecretName(edgesv1alpha1.MacOSServerGVR, "box", testUID("box"))
	if err := tenant.Client.Get(t.Context(), client.ObjectKey{Namespace: sshcredentials.Namespace, Name: name}, secret); err != nil {
		t.Fatalf("no SSH credentials Secret: %v", err)
	}
	if owner := metav1.GetControllerOf(secret); owner == nil || owner.Kind != "MacOSServer" || owner.UID != testUID("box") {
		t.Fatalf("the Secret is owned by %+v", secret.OwnerReferences)
	}
	if string(secret.Data[sshcredentials.UsernameKey]) != "me" || string(secret.Data[sshcredentials.HostKeyKey]) != hostKey {
		t.Fatalf("the Secret holds %v", secret.Data)
	}

	// What the reconciler derives, a session uses.
	sshcredentials.Derive(mac.ServerStatus(), secret)
	if err := tenant.Client.Status().Update(t.Context(), mac); err != nil {
		t.Fatal(err)
	}
	creds, err := s.sshCredentialsFor(t.Context(), macOSServerResource, testCluster, "box", testUser, klog.Background())
	if err != nil {
		t.Fatal(err)
	}
	if creds.Username != "me" || creds.Password != "pw" || creds.HostKey != hostKey || creds.HostKeyPolicy != edgesv1alpha1.SSHHostKeyPolicyStrict {
		t.Fatalf("an SSH session to the Mac would use %+v", creds)
	}
	linux := &edgesv1alpha1.LinuxServer{}
	if err := tenant.Client.Get(t.Context(), client.ObjectKey{Name: "box"}, linux); err != nil {
		t.Fatal(err)
	}
	if other := sshcredentials.SecretName(edgesv1alpha1.LinuxServerGVR, "box", testUID("box")); other == name {
		t.Fatalf("a Mac and a Linux server of one name share the SSH credentials Secret %q", name)
	}
}

// TestSSHCredentialsOnWindows verifies WindowsServer keeps its own Secret
// isolated from a LinuxServer or MacOSServer of the same name.
func TestSSHCredentialsOnWindows(t *testing.T) {
	hostKey := testHostKey(t)
	namespace := &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: sshcredentials.Namespace}}
	tenant := newFakeTenant(edgeObject(linuxServerResource, "LinuxServer", "box"), edgeObject(windowsServerResource, "WindowsServer", "box"), namespace)
	s := testServer(tenant)
	body := `{"username":"winuser","password":"pw","hostKey":"` + hostKey + `"}`
	r := httptest.NewRequest(http.MethodPost, verbPath(windowsServerResource, "box", VerbSSHCredentials, ""), strings.NewReader(body))
	r.Header.Set("Authorization", "Bearer "+testUser)
	r.Header.Set("Content-Type", "application/json")
	rr := httptest.NewRecorder()
	s.Handler().ServeHTTP(rr, r)
	if rr.Code != http.StatusNoContent {
		t.Fatalf("ssh-credentials on Windows = %d %s", rr.Code, rr.Body.String())
	}

	win := &edgesv1alpha1.WindowsServer{}
	if err := tenant.Client.Get(t.Context(), client.ObjectKey{Name: "box"}, win); err != nil {
		t.Fatal(err)
	}
	secret := &corev1.Secret{}
	name := sshcredentials.SecretName(edgesv1alpha1.WindowsServerGVR, "box", testUID("box"))
	if err := tenant.Client.Get(t.Context(), client.ObjectKey{Namespace: sshcredentials.Namespace, Name: name}, secret); err != nil {
		t.Fatalf("no SSH credentials Secret: %v", err)
	}
	if owner := metav1.GetControllerOf(secret); owner == nil || owner.Kind != "WindowsServer" || owner.UID != testUID("box") {
		t.Fatalf("the Secret is owned by %+v", secret.OwnerReferences)
	}
	sshcredentials.Derive(win.ServerStatus(), secret)
	if err := tenant.Client.Status().Update(t.Context(), win); err != nil {
		t.Fatal(err)
	}
	creds, err := s.sshCredentialsFor(t.Context(), windowsServerResource, testCluster, "box", testUser, klog.Background())
	if err != nil {
		t.Fatal(err)
	}
	if creds.Username != "winuser" || creds.Password != "pw" || creds.HostKey != hostKey || creds.HostKeyPolicy != edgesv1alpha1.SSHHostKeyPolicyStrict {
		t.Fatalf("an SSH session to Windows would use %+v", creds)
	}
	if other := sshcredentials.SecretName(edgesv1alpha1.LinuxServerGVR, "box", testUID("box")); other == name {
		t.Fatalf("a Windows host and a Linux server of one name share the SSH credentials Secret %q", name)
	}
}

// Until the reconciler has made the namespace, the verb answers 503 and the
// agent tries again; it does not make the namespace itself.
func TestSSHCredentialsWaitForTheNamespace(t *testing.T) {
	tenant := newFakeTenant(edgeObject(linuxServerResource, "LinuxServer", "box"))
	s := testServer(tenant)
	r := httptest.NewRequest(http.MethodPost, verbPath(linuxServerResource, "box", VerbSSHCredentials, ""), strings.NewReader(`{"username":"me","password":"pw"}`))
	r.Header.Set("Authorization", "Bearer "+testUser)
	r.Header.Set("Content-Type", "application/json")
	rr := httptest.NewRecorder()
	s.Handler().ServeHTTP(rr, r)
	if rr.Code != http.StatusServiceUnavailable || rr.Header().Get("Retry-After") == "" {
		t.Fatalf("ssh-credentials with no namespace = %d %s", rr.Code, rr.Body.String())
	}
	if err := tenant.Client.Get(t.Context(), client.ObjectKey{Name: sshcredentials.Namespace}, &corev1.Namespace{}); err == nil {
		t.Fatal("the verb made the namespace")
	}
}
