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

package install

import (
	"context"
	"errors"
	"flag"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes/fake"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/clientcmd"
)

func verbs(client *fake.Clientset) []string {
	var out []string
	for _, action := range client.Actions() {
		out = append(out, action.GetVerb())
	}
	return out
}

func TestWriteKubeconfigSecretCreates(t *testing.T) {
	client := fake.NewClientset()
	if err := WriteKubeconfigSecret(context.Background(), client, "railgrid", "edges-kubeconfig", []byte("one")); err != nil {
		t.Fatal(err)
	}
	secret, err := client.CoreV1().Secrets("railgrid").Get(context.Background(), "edges-kubeconfig", metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if got := string(secret.Data[KubeconfigSecretKey]); got != "one" {
		t.Errorf("key %s = %q, want %q", KubeconfigSecretKey, got, "one")
	}
	if secret.Type != corev1.SecretTypeOpaque {
		t.Errorf("type = %q, want Opaque", secret.Type)
	}
}

func TestWriteKubeconfigSecretUpdatesOnlyItsKey(t *testing.T) {
	controller := true
	existing := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Namespace:   "railgrid",
			Name:        "edges-kubeconfig",
			Labels:      map[string]string{"app.kubernetes.io/managed-by": "railgrid-operator"},
			Annotations: map[string]string{"operator.railgrid.ai/hash": "abc"},
			OwnerReferences: []metav1.OwnerReference{{
				APIVersion: "operator.railgrid.ai/v1alpha1", Kind: "PlatformAddon", Name: "edges", UID: "1234", Controller: &controller,
			}},
		},
		Type: corev1.SecretTypeOpaque,
		Data: map[string][]byte{KubeconfigSecretKey: []byte("old"), "other": []byte("kept")},
	}
	client := fake.NewClientset(existing.DeepCopy())
	if err := WriteKubeconfigSecret(context.Background(), client, "railgrid", "edges-kubeconfig", []byte("new")); err != nil {
		t.Fatal(err)
	}
	secret, err := client.CoreV1().Secrets("railgrid").Get(context.Background(), "edges-kubeconfig", metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if got := string(secret.Data[KubeconfigSecretKey]); got != "new" {
		t.Errorf("key %s = %q, want %q", KubeconfigSecretKey, got, "new")
	}
	if got := string(secret.Data["other"]); got != "kept" {
		t.Errorf("key other = %q, want it kept", got)
	}
	if !reflect.DeepEqual(secret.Labels, existing.Labels) {
		t.Errorf("labels = %v, want %v", secret.Labels, existing.Labels)
	}
	if !reflect.DeepEqual(secret.Annotations, existing.Annotations) {
		t.Errorf("annotations = %v, want %v", secret.Annotations, existing.Annotations)
	}
	if !reflect.DeepEqual(secret.OwnerReferences, existing.OwnerReferences) {
		t.Errorf("owner references = %v, want %v", secret.OwnerReferences, existing.OwnerReferences)
	}
}

// A Secret the operator created empty, to be filled by init, has no data.
func TestWriteKubeconfigSecretFillsEmptySecret(t *testing.T) {
	client := fake.NewClientset(&corev1.Secret{ObjectMeta: metav1.ObjectMeta{Namespace: "railgrid", Name: "edges-kubeconfig"}})
	if err := WriteKubeconfigSecret(context.Background(), client, "railgrid", "edges-kubeconfig", []byte("one")); err != nil {
		t.Fatal(err)
	}
	secret, err := client.CoreV1().Secrets("railgrid").Get(context.Background(), "edges-kubeconfig", metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if got := string(secret.Data[KubeconfigSecretKey]); got != "one" {
		t.Errorf("key %s = %q, want %q", KubeconfigSecretKey, got, "one")
	}
}

// init runs on every upgrade: a kubeconfig that did not change is not written.
func TestWriteKubeconfigSecretIsIdempotent(t *testing.T) {
	client := fake.NewClientset()
	for range 2 {
		if err := WriteKubeconfigSecret(context.Background(), client, "railgrid", "edges-kubeconfig", []byte("one")); err != nil {
			t.Fatal(err)
		}
	}
	if got, want := verbs(client), []string{"get", "create", "get"}; !reflect.DeepEqual(got, want) {
		t.Errorf("requests = %v, want %v", got, want)
	}
}

func TestParseSecretRef(t *testing.T) {
	inPod := func() (string, error) { return "pod-namespace", nil }
	outside := func() (string, error) { return "", os.ErrNotExist }
	unasked := func() (string, error) {
		t.Error("the pod's namespace was asked for a reference that names one")
		return "", nil
	}

	for _, test := range []struct {
		name             string
		ref              string
		defaultNamespace func() (string, error)
		namespace        string
		secret           string
		wantErr          string
	}{
		{name: "qualified", ref: "railgrid/edges-kubeconfig", defaultNamespace: unasked, namespace: "railgrid", secret: "edges-kubeconfig"},
		{name: "pod namespace", ref: "edges-kubeconfig", defaultNamespace: inPod, namespace: "pod-namespace", secret: "edges-kubeconfig"},
		{name: "no namespace outside a cluster", ref: "edges-kubeconfig", defaultNamespace: outside, wantErr: "names no namespace"},
		{name: "empty namespace", ref: "/edges-kubeconfig", defaultNamespace: unasked, wantErr: "is not a namespace"},
		{name: "empty name", ref: "railgrid/", defaultNamespace: unasked, wantErr: "is not a Secret name"},
		{name: "too many parts", ref: "a/b/c", defaultNamespace: unasked, wantErr: "is not a Secret name"},
		{name: "bad name", ref: "railgrid/Edges_Kubeconfig", defaultNamespace: unasked, wantErr: "is not a Secret name"},
		{name: "bad namespace", ref: "Rail.Grid/edges-kubeconfig", defaultNamespace: unasked, wantErr: "is not a namespace"},
	} {
		t.Run(test.name, func(t *testing.T) {
			namespace, secret, err := ParseSecretRef(test.ref, test.defaultNamespace)
			if test.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), test.wantErr) {
					t.Fatalf("error = %v, want one containing %q", err, test.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if namespace != test.namespace || secret != test.secret {
				t.Errorf("got %s/%s, want %s/%s", namespace, secret, test.namespace, test.secret)
			}
		})
	}

	_, _, err := ParseSecretRef("edges-kubeconfig", outside)
	if !errors.Is(err, os.ErrNotExist) {
		t.Errorf("error = %v, want it to wrap the reason the namespace is unknown", err)
	}
}

func TestKubeconfigTargetsFlags(t *testing.T) {
	var targets KubeconfigTargets
	fs := flag.NewFlagSet("init", flag.ContinueOnError)
	targets.AddFlags(fs)
	if err := fs.Parse([]string{"--write-kubeconfig", "a.kubeconfig", "--write-kubeconfig-secret", "railgrid/edges-kubeconfig"}); err != nil {
		t.Fatal(err)
	}
	if targets.File != "a.kubeconfig" || targets.Secret != "railgrid/edges-kubeconfig" {
		t.Errorf("targets = %+v", targets)
	}
	if !targets.Requested() {
		t.Error("Requested() = false with both targets set")
	}
	if err := targets.Validate(); err != nil {
		t.Errorf("Validate() = %v", err)
	}
	if (KubeconfigTargets{}).Requested() {
		t.Error("Requested() = true with no target set")
	}
	if err := (KubeconfigTargets{Secret: "a/b/c"}).Validate(); err == nil {
		t.Error("Validate() accepted a/b/c")
	}
}

func TestServiceAccountKubeconfig(t *testing.T) {
	dir := t.TempDir()
	caFile := filepath.Join(dir, "ca.crt")
	if err := os.WriteFile(caFile, []byte("PEM"), 0o600); err != nil {
		t.Fatal(err)
	}
	config := &rest.Config{
		Host:            "https://kcp.example:6443/clusters/root:railgrid:system:addons:edges",
		BearerToken:     "admin",
		TLSClientConfig: rest.TLSClientConfig{CAFile: caFile},
	}
	kubeconfig, err := ServiceAccountKubeconfig(config, "edges", []byte("sa-token"))
	if err != nil {
		t.Fatal(err)
	}
	if config.CAData != nil {
		t.Error("the caller's config was changed")
	}

	// Written to a file and read back, it is the server's identity at the
	// address init was given, and nothing of the admin's.
	path := filepath.Join(dir, "edges.kubeconfig")
	if err := (KubeconfigTargets{File: path}).Write(context.Background(), kubeconfig); err != nil {
		t.Fatal(err)
	}
	loaded, err := clientcmd.BuildConfigFromFlags("", path)
	if err != nil {
		t.Fatal(err)
	}
	if loaded.Host != config.Host {
		t.Errorf("server = %q, want %q", loaded.Host, config.Host)
	}
	if loaded.BearerToken != "sa-token" {
		t.Errorf("token = %q, want the service account's", loaded.BearerToken)
	}
	if string(loaded.CAData) != "PEM" {
		t.Errorf("CA = %q, want the admin kubeconfig's, inlined", loaded.CAData)
	}
}
