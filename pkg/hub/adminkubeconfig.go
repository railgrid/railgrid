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
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/url"
	"os"
	"strings"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/validation"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/clientcmd"
	clientcmdapi "k8s.io/client-go/tools/clientcmd/api"
	"k8s.io/client-go/util/retry"
)

// AdminKubeconfigSecretKey is the key of the Secret embedded kcp's admin
// kubeconfig is published under.
const AdminKubeconfigSecretKey = "kubeconfig"

// adminKubeconfigName names the one cluster, user and context of the
// published kubeconfig.
const adminKubeconfigName = "kcp"

// podNamespaceFile is where a pod finds the namespace it runs in.
const podNamespaceFile = "/var/run/secrets/kubernetes.io/serviceaccount/namespace"

// validateAdminKubeconfigOptions checks the --kcp-admin-kubeconfig-* flags
// before kcp is started, so that a mistake in them does not show only after
// kcp has taken its minute to come up.
func (o *Options) validateAdminKubeconfigOptions() error {
	if o.KCPAdminKubeconfigSecret == "" {
		if o.KCPAdminKubeconfigServer != "" || o.KCPAdminKubeconfigCAFile != "" {
			return errors.New("--kcp-admin-kubeconfig-server and --kcp-admin-kubeconfig-ca-file say how the kubeconfig in --kcp-admin-kubeconfig-secret is written; set that too")
		}
		return nil
	}
	if !o.EmbeddedKCP {
		return errors.New("--kcp-admin-kubeconfig-secret publishes the admin kubeconfig of embedded kcp: it needs --embedded-kcp")
	}
	if _, _, err := parseAdminKubeconfigSecret(o.KCPAdminKubeconfigSecret, func() (string, error) { return "default", nil }); err != nil {
		return err
	}
	server, err := url.Parse(o.KCPAdminKubeconfigServer)
	if err != nil || server.Scheme != "https" || server.Host == "" {
		return fmt.Errorf("--kcp-admin-kubeconfig-server %q: want the https URL other pods reach kcp at; kcp's own admin kubeconfig names an address of this pod only", o.KCPAdminKubeconfigServer)
	}
	return nil
}

// publishAdminKubeconfig copies embedded kcp's admin kubeconfig, which kcp
// keeps in its root directory at adminKubeconfigPath, into the Secret
// --kcp-admin-kubeconfig-secret names, for whatever installs add-ons from
// another pod. It does nothing when the flag is unset.
//
// kcp gives its admin a new token every time it starts, so this runs on every
// start and what an earlier start published stops working with that start.
// The Secret is written with the pod's own service account, to the cluster
// the pod runs in.
func (s *Server) publishAdminKubeconfig(ctx context.Context, adminKubeconfigPath string) error {
	if s.opts.KCPAdminKubeconfigSecret == "" {
		return nil
	}
	namespace, name, err := parseAdminKubeconfigSecret(s.opts.KCPAdminKubeconfigSecret, podNamespace)
	if err != nil {
		return err
	}
	source, err := clientcmd.LoadFromFile(adminKubeconfigPath)
	if err != nil {
		return fmt.Errorf("loading embedded kcp's admin kubeconfig: %w", err)
	}
	var ca []byte
	if s.opts.KCPAdminKubeconfigCAFile != "" {
		if ca, err = os.ReadFile(s.opts.KCPAdminKubeconfigCAFile); err != nil {
			return fmt.Errorf("--kcp-admin-kubeconfig-ca-file: %w", err)
		}
	}
	kubeconfig, err := publishedAdminKubeconfig(source, s.opts.KCPAdminKubeconfigServer, ca)
	if err != nil {
		return err
	}
	hosting, err := rest.InClusterConfig()
	if err != nil {
		return fmt.Errorf("--kcp-admin-kubeconfig-secret writes to the cluster the hub runs in as a pod: %w", err)
	}
	client, err := kubernetes.NewForConfig(hosting)
	if err != nil {
		return err
	}
	return writeAdminKubeconfigSecret(ctx, client, namespace, name, kubeconfig)
}

// publishedAdminKubeconfig is the kubeconfig that is published: the user of
// source's current context, kcp's admin, at server and trusting ca. It has
// one cluster, one user and one context and names no file, so it works
// wherever it is mounted.
//
// kcp writes source with the address it detects for itself, a loopback or the
// pod's own, and with its serving certificate in place of a CA. Neither holds
// for another pod, or past the pod's next restart, which is why both are
// replaced. An empty ca keeps what source trusts.
func publishedAdminKubeconfig(source *clientcmdapi.Config, server string, ca []byte) ([]byte, error) {
	current := source.Contexts[source.CurrentContext]
	if current == nil {
		return nil, fmt.Errorf("embedded kcp's admin kubeconfig has no current context %q", source.CurrentContext)
	}
	cluster, user := source.Clusters[current.Cluster], source.AuthInfos[current.AuthInfo]
	if cluster == nil || user == nil {
		return nil, fmt.Errorf("embedded kcp's admin kubeconfig: context %q names a cluster or a user it does not have", source.CurrentContext)
	}
	if user.Token == "" {
		return nil, fmt.Errorf("embedded kcp's admin kubeconfig: user %q has no token", current.AuthInfo)
	}
	if len(ca) == 0 {
		ca = cluster.CertificateAuthorityData
	}
	if len(ca) == 0 {
		return nil, errors.New("embedded kcp's admin kubeconfig carries no CA; give --kcp-admin-kubeconfig-ca-file")
	}

	out := clientcmdapi.NewConfig()
	out.Clusters[adminKubeconfigName] = &clientcmdapi.Cluster{Server: strings.TrimRight(server, "/"), CertificateAuthorityData: ca}
	out.AuthInfos[adminKubeconfigName] = &clientcmdapi.AuthInfo{Token: user.Token}
	out.Contexts[adminKubeconfigName] = &clientcmdapi.Context{Cluster: adminKubeconfigName, AuthInfo: adminKubeconfigName}
	out.CurrentContext = adminKubeconfigName
	data, err := clientcmd.Write(*out)
	if err != nil {
		return nil, fmt.Errorf("serializing the admin kubeconfig: %w", err)
	}
	return data, nil
}

// writeAdminKubeconfigSecret brings the kubeconfig key of Secret
// namespace/name to kubeconfig. It writes that one key: the Secret's labels,
// annotations, owner references and other keys belong to whoever created it.
//
// The Secret has to exist. Creating it would take a permission on every
// Secret of the namespace, where get and update can be granted on this one
// by name.
func writeAdminKubeconfigSecret(ctx context.Context, client kubernetes.Interface, namespace, name string, kubeconfig []byte) error {
	secrets := client.CoreV1().Secrets(namespace)
	err := retry.RetryOnConflict(retry.DefaultRetry, func() error {
		current, err := secrets.Get(ctx, name, metav1.GetOptions{})
		if err != nil {
			return err
		}
		if bytes.Equal(current.Data[AdminKubeconfigSecretKey], kubeconfig) {
			return nil
		}
		if current.Data == nil {
			current.Data = map[string][]byte{}
		}
		current.Data[AdminKubeconfigSecretKey] = kubeconfig
		_, err = secrets.Update(ctx, current, metav1.UpdateOptions{})
		return err
	})
	if apierrors.IsNotFound(err) {
		return fmt.Errorf("--kcp-admin-kubeconfig-secret: Secret %s/%s does not exist; the hub fills it in and does not create it", namespace, name)
	}
	if err != nil {
		return fmt.Errorf("writing embedded kcp's admin kubeconfig to Secret %s/%s: %w", namespace, name, err)
	}
	return nil
}

// parseAdminKubeconfigSecret splits "<namespace>/<name>" or "<name>". A
// reference without a namespace takes the one defaultNamespace returns, which
// is only asked then.
func parseAdminKubeconfigSecret(ref string, defaultNamespace func() (string, error)) (namespace, name string, err error) {
	namespace, name, qualified := strings.Cut(ref, "/")
	if !qualified {
		namespace, name = "", ref
	}
	if problems := validation.IsDNS1123Subdomain(name); len(problems) > 0 {
		return "", "", fmt.Errorf("--kcp-admin-kubeconfig-secret %q: want [<namespace>/]<name>; the name %q is not a Secret name: %s", ref, name, strings.Join(problems, "; "))
	}
	if !qualified {
		if namespace, err = defaultNamespace(); err != nil {
			return "", "", fmt.Errorf("--kcp-admin-kubeconfig-secret %q names no namespace and the pod's own is unknown (give <namespace>/<name>): %w", ref, err)
		}
	}
	if problems := validation.IsDNS1123Label(namespace); len(problems) > 0 {
		return "", "", fmt.Errorf("--kcp-admin-kubeconfig-secret %q: want [<namespace>/]<name>; %q is not a namespace: %s", ref, namespace, strings.Join(problems, "; "))
	}
	return namespace, name, nil
}

// podNamespace is the namespace of the pod this process runs in, from its
// service account.
func podNamespace() (string, error) {
	data, err := os.ReadFile(podNamespaceFile)
	if err != nil {
		return "", err
	}
	namespace := strings.TrimSpace(string(data))
	if namespace == "" {
		return "", fmt.Errorf("%s is empty", podNamespaceFile)
	}
	return namespace, nil
}
