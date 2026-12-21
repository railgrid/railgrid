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

package sshcredentials

import (
	"crypto/ed25519"
	"crypto/rand"
	"strings"
	"testing"

	gossh "golang.org/x/crypto/ssh"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/railgrid/railgrid/pkg/addons/edges/agentapi"
	edgesv1alpha1 "github.com/railgrid/railgrid/pkg/addons/edges/apis/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/edges/controllers/identity"
	"github.com/railgrid/railgrid/pkg/addons/edges/utils/clustertest"
	utilssh "github.com/railgrid/railgrid/pkg/addons/edges/utils/ssh"
)

const testUID = types.UID("uid-1")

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

func linuxKind() edgesv1alpha1.ConnectableKind {
	kind, _ := edgesv1alpha1.ConnectableFor(edgesv1alpha1.LinuxServerResource)
	return kind
}

// The reconciler makes the namespace, and derives the server's status from
// its Secret: the reference, the first host key, and nothing while there is
// no Secret.
func TestReconcileDerivesStatusFromTheSecret(t *testing.T) {
	ctx := t.Context()
	hostKey := testHostKey(t)
	server := &edgesv1alpha1.LinuxServer{ObjectMeta: metav1.ObjectMeta{Name: "box", UID: testUID}}
	workspace := clustertest.New("ws", clustertest.Reviews{}, server).Client
	r := &Reconciler{kind: linuxKind()}

	if _, err := r.reconcile(ctx, workspace, "box"); err != nil {
		t.Fatal(err)
	}
	if err := workspace.Get(ctx, client.ObjectKey{Name: Namespace}, &corev1.Namespace{}); err != nil {
		t.Fatalf("no namespace: %v", err)
	}

	secret := Secret(edgesv1alpha1.LinuxServerGVR, "LinuxServer", "box", testUID,
		agentapi.SSHCredentials{Username: "me", PrivateKey: []byte("key"), HostKey: hostKey})
	if err := workspace.Create(ctx, secret); err != nil {
		t.Fatal(err)
	}
	if _, err := r.reconcile(ctx, workspace, "box"); err != nil {
		t.Fatal(err)
	}
	got := &edgesv1alpha1.LinuxServer{}
	_ = workspace.Get(ctx, client.ObjectKey{Name: "box"}, got)
	creds := got.Status.SSHCredentials
	if creds == nil || creds.Username != "me" || creds.PrivateKeySecretRef == nil || creds.PrivateKeySecretRef.Name != secret.Name || creds.PasswordSecretRef != nil {
		t.Fatalf("sshCredentials = %+v", creds)
	}
	if got.Status.SSHHostKey != hostKey {
		t.Fatalf("sshHostKey = %q", got.Status.SSHHostKey)
	}

	// The Secret gone (deleted by hand): the reference goes; the recorded
	// host key stays, it is never cleared automatically.
	if err := workspace.Delete(ctx, secret); err != nil {
		t.Fatal(err)
	}
	if _, err := r.reconcile(ctx, workspace, "box"); err != nil {
		t.Fatal(err)
	}
	_ = workspace.Get(ctx, client.ObjectKey{Name: "box"}, got)
	if got.Status.SSHCredentials != nil || got.Status.SSHHostKey != hostKey {
		t.Fatalf("status without the Secret = %+v / %q", got.Status.SSHCredentials, got.Status.SSHHostKey)
	}
}

// A server created again under a deleted one's name does not inherit its
// predecessor's Secret.
func TestReconcileIgnoresAPredecessorsSecret(t *testing.T) {
	ctx := t.Context()
	server := &edgesv1alpha1.LinuxServer{ObjectMeta: metav1.ObjectMeta{Name: "box", UID: "uid-2"}}
	old := Secret(edgesv1alpha1.LinuxServerGVR, "LinuxServer", "box", testUID, agentapi.SSHCredentials{Username: "me", Password: "pw"})
	workspace := clustertest.New("ws", clustertest.Reviews{}, server, old).Client
	if _, err := (&Reconciler{kind: linuxKind()}).reconcile(ctx, workspace, "box"); err != nil {
		t.Fatal(err)
	}
	got := &edgesv1alpha1.LinuxServer{}
	_ = workspace.Get(ctx, client.ObjectKey{Name: "box"}, got)
	if got.Status.SSHCredentials != nil {
		t.Fatalf("the new server points at its predecessor's credentials: %+v", got.Status.SSHCredentials)
	}
}

// The Secret is the server's: labelled for the claim, owned by it, named
// apart per kind and per incarnation.
func TestSecretIsTheServers(t *testing.T) {
	secret := Secret(edgesv1alpha1.MacOSServerGVR, "MacOSServer", "box", testUID, agentapi.SSHCredentials{Username: "me", Password: "pw"})
	if secret.Labels[identity.OwnerLabel] != identity.Owner || secret.Labels[Label] != "true" {
		t.Fatalf("labels = %v", secret.Labels)
	}
	if owner := metav1.GetControllerOf(secret); owner == nil || owner.Kind != "MacOSServer" || owner.UID != testUID {
		t.Fatalf("owner = %+v", secret.OwnerReferences)
	}
	names := map[string]bool{
		SecretName(edgesv1alpha1.MacOSServerGVR, "box", testUID):            true,
		SecretName(edgesv1alpha1.LinuxServerGVR, "box", testUID):            true,
		SecretName(edgesv1alpha1.LinuxServerGVR, "box-macos", testUID):      true,
		SecretName(edgesv1alpha1.LinuxServerGVR, "box", types.UID("uid-2")): true,
	}
	if len(names) != 4 {
		t.Fatalf("SSH credentials Secret names collide: %v", names)
	}
}

// An agent's report of its host key is recorded once. A later, different
// report is not: it raises a condition naming both fingerprints. The same key
// again keeps the record and clears the condition, and so does an operator
// clearing the record to accept the reported key.
func TestApplyReportedSSHHostKeyIsWriteOnce(t *testing.T) {
	first, second := testHostKey(t), testHostKey(t)
	const changed = edgesv1alpha1.ConnectionConditionSSHHostKeyChanged

	status := &edgesv1alpha1.LinuxServerStatus{}
	applyReportedSSHHostKey(status, first)
	if status.SSHHostKey != first || meta.FindStatusCondition(status.Conditions, changed) != nil {
		t.Fatalf("after the first report: key %q, conditions %v", status.SSHHostKey, status.Conditions)
	}

	applyReportedSSHHostKey(status, second)
	if status.SSHHostKey != first {
		t.Fatalf("the recorded key was replaced by a later report: %q", status.SSHHostKey)
	}
	condition := meta.FindStatusCondition(status.Conditions, changed)
	if condition == nil || condition.Status != metav1.ConditionTrue || condition.Reason != "FingerprintMismatch" {
		t.Fatalf("condition after a mismatch = %+v, want True/FingerprintMismatch", condition)
	}
	for _, fingerprint := range []string{utilssh.HostKeyFingerprint(first), utilssh.HostKeyFingerprint(second)} {
		if !strings.Contains(condition.Message, fingerprint) {
			t.Fatalf("condition message %q lacks fingerprint %s", condition.Message, fingerprint)
		}
	}

	// With a comment appended, as sshd tooling emits.
	applyReportedSSHHostKey(status, first+" host@example")
	if status.SSHHostKey != first {
		t.Fatalf("the recorded key changed on a matching report: %q", status.SSHHostKey)
	}
	if condition = meta.FindStatusCondition(status.Conditions, changed); condition == nil || condition.Status != metav1.ConditionFalse {
		t.Fatalf("condition after a matching report = %+v, want False", condition)
	}

	// The operator accepts a new key by clearing the record.
	applyReportedSSHHostKey(status, second)
	status.SSHHostKey = ""
	applyReportedSSHHostKey(status, second)
	if status.SSHHostKey != second {
		t.Fatalf("the cleared record was not filled: %q", status.SSHHostKey)
	}
	if condition = meta.FindStatusCondition(status.Conditions, changed); condition == nil || condition.Status != metav1.ConditionFalse {
		t.Fatalf("condition after the record was accepted = %+v, want False", condition)
	}
}

// The Secret of the old name, unowned and pointed at by nothing, holds a
// password or a key: it is deleted. One the add-on did not write is not.
func TestReconcileDeletesTheLegacySecret(t *testing.T) {
	ctx := t.Context()
	legacy := func(name string, labels map[string]string) *corev1.Secret {
		return &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Namespace: Namespace, Name: name, Labels: labels},
			Data: map[string][]byte{"password": []byte("pw")}}
	}
	server := &edgesv1alpha1.LinuxServer{ObjectMeta: metav1.ObjectMeta{Name: "box", UID: testUID}}
	mac := &edgesv1alpha1.MacOSServer{ObjectMeta: metav1.ObjectMeta{Name: "mac", UID: testUID}}
	win := &edgesv1alpha1.WindowsServer{ObjectMeta: metav1.ObjectMeta{Name: "win", UID: testUID}}
	workspace := clustertest.New("ws", clustertest.Reviews{}, server, mac, win,
		legacy("box-ssh-credentials", identity.Labels()),
		legacy("mac-macos-ssh-credentials", nil),
		legacy("win-ssh-credentials", identity.Labels()),
	).Client
	macKind, _ := edgesv1alpha1.ConnectableFor(edgesv1alpha1.MacOSServerResource)
	winKind, _ := edgesv1alpha1.ConnectableFor(edgesv1alpha1.WindowsServerResource)
	if _, err := (&Reconciler{kind: winKind}).reconcile(ctx, workspace, "win"); err != nil {
		t.Fatal(err)
	}
	if _, err := (&Reconciler{kind: linuxKind()}).reconcile(ctx, workspace, "box"); err != nil {
		t.Fatal(err)
	}
	if _, err := (&Reconciler{kind: macKind}).reconcile(ctx, workspace, "mac"); err != nil {
		t.Fatal(err)
	}
	for name, wantGone := range map[string]bool{
		"box-ssh-credentials":       true,
		"mac-macos-ssh-credentials": false,
		"win-ssh-credentials":       false,
	} {
		err := workspace.Get(ctx, client.ObjectKey{Namespace: Namespace, Name: name}, &corev1.Secret{})
		if gone := err != nil; gone != wantGone {
			t.Errorf("%s gone = %v, want %v", name, gone, wantGone)
		}
	}
}
