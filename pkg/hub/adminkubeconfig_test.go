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

package hub

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes/fake"
	"k8s.io/client-go/tools/clientcmd"
	clientcmdapi "k8s.io/client-go/tools/clientcmd/api"
)

// kcpAdminKubeconfig is embedded kcp's admin.kubeconfig as kcp writes it: its
// own address, its serving certificate as the CA, and more users and contexts
// than the one that is published.
func kcpAdminKubeconfig() *clientcmdapi.Config {
	config := clientcmdapi.NewConfig()
	for name, path := range map[string]string{"root": "/clusters/root", "base": "", "system:admin": "/clusters/system:admin"} {
		config.Clusters[name] = &clientcmdapi.Cluster{Server: "https://10.1.2.3:6443" + path, CertificateAuthorityData: []byte("serving-cert")}
	}
	config.AuthInfos["kcp-admin"] = &clientcmdapi.AuthInfo{Token: "admin-token"}
	config.AuthInfos["shard-admin"] = &clientcmdapi.AuthInfo{Token: "shard-token"}
	config.AuthInfos["user"] = &clientcmdapi.AuthInfo{Token: "user-token"}
	config.Contexts["root"] = &clientcmdapi.Context{Cluster: "root", AuthInfo: "kcp-admin"}
	config.Contexts["base"] = &clientcmdapi.Context{Cluster: "base", AuthInfo: "kcp-admin"}
	config.Contexts["system:admin"] = &clientcmdapi.Context{Cluster: "system:admin", AuthInfo: "shard-admin"}
	config.Contexts["user"] = &clientcmdapi.Context{Cluster: "root", AuthInfo: "user"}
	config.CurrentContext = "root"
	return config
}

func TestPublishedAdminKubeconfig(t *testing.T) {
	const server = "https://railgrid-hub.railgrid-system.svc:6443"
	data, err := publishedAdminKubeconfig(kcpAdminKubeconfig(), server+"/", []byte("internal-ca"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(data), "shard-token") || strings.Contains(string(data), "user-token") {
		t.Errorf("the published kubeconfig carries a token other than the admin's:\n%s", data)
	}

	config, err := clientcmd.Load(data)
	if err != nil {
		t.Fatal(err)
	}
	if len(config.Clusters) != 1 || len(config.AuthInfos) != 1 || len(config.Contexts) != 1 {
		t.Fatalf("want one cluster, user and context, got %d, %d and %d", len(config.Clusters), len(config.AuthInfos), len(config.Contexts))
	}
	rest, err := clientcmd.RESTConfigFromKubeConfig(data)
	if err != nil {
		t.Fatal(err)
	}
	if rest.Host != server {
		t.Errorf("server = %q, want %q", rest.Host, server)
	}
	if string(rest.CAData) != "internal-ca" {
		t.Errorf("CA = %q, want the one given", rest.CAData)
	}
	if rest.BearerToken != "admin-token" {
		t.Errorf("token = %q, want kcp-admin's", rest.BearerToken)
	}

	again, err := publishedAdminKubeconfig(kcpAdminKubeconfig(), server+"/", []byte("internal-ca"))
	if err != nil {
		t.Fatal(err)
	}
	if string(again) != string(data) {
		t.Error("the same input gave two different kubeconfigs: the Secret would be rewritten on every start")
	}
}

func TestPublishedAdminKubeconfigKeepsKCPsCAWithoutOne(t *testing.T) {
	data, err := publishedAdminKubeconfig(kcpAdminKubeconfig(), "https://hub:6443", nil)
	if err != nil {
		t.Fatal(err)
	}
	rest, err := clientcmd.RESTConfigFromKubeConfig(data)
	if err != nil {
		t.Fatal(err)
	}
	if string(rest.CAData) != "serving-cert" {
		t.Errorf("CA = %q, want what kcp wrote", rest.CAData)
	}
}

func TestPublishedAdminKubeconfigRejectsWhatItCannotPublish(t *testing.T) {
	for name, mutate := range map[string]func(*clientcmdapi.Config){
		"no current context": func(c *clientcmdapi.Config) { c.CurrentContext = "gone" },
		"no user":            func(c *clientcmdapi.Config) { delete(c.AuthInfos, "kcp-admin") },
		"no token":           func(c *clientcmdapi.Config) { c.AuthInfos["kcp-admin"].Token = "" },
		"no CA":              func(c *clientcmdapi.Config) { c.Clusters["root"].CertificateAuthorityData = nil },
	} {
		t.Run(name, func(t *testing.T) {
			source := kcpAdminKubeconfig()
			mutate(source)
			if _, err := publishedAdminKubeconfig(source, "https://hub:6443", nil); err == nil {
				t.Error("want an error")
			}
		})
	}
}

func verbs(client *fake.Clientset) []string {
	var out []string
	for _, action := range client.Actions() {
		out = append(out, action.GetVerb())
	}
	return out
}

func TestWriteAdminKubeconfigSecretWritesOnlyItsKey(t *testing.T) {
	controller := true
	existing := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Namespace: "railgrid-system",
			Name:      "railgrid-kcp-admin-kubeconfig",
			Labels:    map[string]string{"app.kubernetes.io/managed-by": "railgrid-operator"},
			OwnerReferences: []metav1.OwnerReference{{
				APIVersion: "operator.railgrid.ai/v1alpha1", Kind: "Platform", Name: "railgrid", UID: "1234", Controller: &controller,
			}},
		},
		Type: corev1.SecretTypeOpaque,
		Data: map[string][]byte{"other": []byte("kept")},
	}
	client := fake.NewClientset(existing.DeepCopy())
	ctx := context.Background()

	if err := writeAdminKubeconfigSecret(ctx, client, existing.Namespace, existing.Name, []byte("first start")); err != nil {
		t.Fatal(err)
	}
	// The next start has a new token.
	if err := writeAdminKubeconfigSecret(ctx, client, existing.Namespace, existing.Name, []byte("second start")); err != nil {
		t.Fatal(err)
	}
	secret, err := client.CoreV1().Secrets(existing.Namespace).Get(ctx, existing.Name, metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if got := string(secret.Data[AdminKubeconfigSecretKey]); got != "second start" {
		t.Errorf("key %s = %q, want the last kubeconfig written", AdminKubeconfigSecretKey, got)
	}
	if got := string(secret.Data["other"]); got != "kept" {
		t.Errorf("another key was changed to %q", got)
	}
	if !reflect.DeepEqual(secret.Labels, existing.Labels) || !reflect.DeepEqual(secret.OwnerReferences, existing.OwnerReferences) {
		t.Errorf("the Secret's metadata was changed: %+v", secret.ObjectMeta)
	}
}

func TestWriteAdminKubeconfigSecretLeavesAnUnchangedSecretAlone(t *testing.T) {
	client := fake.NewClientset(&corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Namespace: "railgrid-system", Name: "admin"},
		Data:       map[string][]byte{AdminKubeconfigSecretKey: []byte("same")},
	})
	if err := writeAdminKubeconfigSecret(context.Background(), client, "railgrid-system", "admin", []byte("same")); err != nil {
		t.Fatal(err)
	}
	if got := verbs(client); !reflect.DeepEqual(got, []string{"get"}) {
		t.Errorf("verbs = %v, want only a get", got)
	}
}

// The pod may get and update the one Secret and nothing else, so a Secret
// that is not there is an error and never a create.
func TestWriteAdminKubeconfigSecretDoesNotCreate(t *testing.T) {
	client := fake.NewClientset()
	err := writeAdminKubeconfigSecret(context.Background(), client, "railgrid-system", "admin", []byte("kubeconfig"))
	if err == nil || !strings.Contains(err.Error(), "does not exist") {
		t.Fatalf("err = %v, want one saying the Secret does not exist", err)
	}
	if got := verbs(client); !reflect.DeepEqual(got, []string{"get"}) {
		t.Errorf("verbs = %v, want only a get", got)
	}
}

func TestParseAdminKubeconfigSecret(t *testing.T) {
	podNamespace := func() (string, error) { return "pod-namespace", nil }
	unknown := func() (string, error) { return "", errors.New("not in a pod") }

	for _, tc := range []struct {
		ref             string
		defaultNS       func() (string, error)
		namespace, name string
		wantErr         bool
	}{
		{ref: "admin", defaultNS: podNamespace, namespace: "pod-namespace", name: "admin"},
		{ref: "railgrid-system/admin", defaultNS: unknown, namespace: "railgrid-system", name: "admin"},
		{ref: "admin", defaultNS: unknown, wantErr: true},
		{ref: "", defaultNS: podNamespace, wantErr: true},
		{ref: "a/b/c", defaultNS: podNamespace, wantErr: true},
		{ref: "Not_A_Namespace/admin", defaultNS: podNamespace, wantErr: true},
	} {
		namespace, name, err := parseAdminKubeconfigSecret(tc.ref, tc.defaultNS)
		if (err != nil) != tc.wantErr {
			t.Errorf("%q: err = %v, wantErr %v", tc.ref, err, tc.wantErr)
			continue
		}
		if namespace != tc.namespace || name != tc.name {
			t.Errorf("%q = %s/%s, want %s/%s", tc.ref, namespace, name, tc.namespace, tc.name)
		}
	}
}

func TestValidateAdminKubeconfigOptions(t *testing.T) {
	valid := func() *Options {
		return &Options{
			EmbeddedKCP:              true,
			KCPAdminKubeconfigSecret: "railgrid-system/admin",
			KCPAdminKubeconfigServer: "https://railgrid-hub.railgrid-system.svc:6443",
		}
	}
	if err := valid().validateAdminKubeconfigOptions(); err != nil {
		t.Errorf("valid options: %v", err)
	}
	if err := (&Options{}).validateAdminKubeconfigOptions(); err != nil {
		t.Errorf("no flag set: %v", err)
	}
	for name, mutate := range map[string]func(*Options){
		"external kcp":            func(o *Options) { o.EmbeddedKCP = false },
		"no server":               func(o *Options) { o.KCPAdminKubeconfigServer = "" },
		"server is not https":     func(o *Options) { o.KCPAdminKubeconfigServer = "http://hub:6443" },
		"bad Secret name":         func(o *Options) { o.KCPAdminKubeconfigSecret = "ns/Not_A_Name" },
		"server without a Secret": func(o *Options) { o.KCPAdminKubeconfigSecret = "" },
	} {
		t.Run(name, func(t *testing.T) {
			opts := valid()
			mutate(opts)
			if err := opts.validateAdminKubeconfigOptions(); err == nil {
				t.Error("want an error")
			}
		})
	}
}
