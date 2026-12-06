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
	"bytes"
	"context"
	"flag"
	"fmt"
	"os"
	"strings"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/validation"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/clientcmd"
	clientcmdapi "k8s.io/client-go/tools/clientcmd/api"
	"k8s.io/client-go/util/retry"
)

// KubeconfigSecretKey is the key of the Secret the server's kubeconfig is
// written under.
const KubeconfigSecretKey = "kubeconfig"

// podNamespaceFile is where a pod finds the namespace it runs in.
const podNamespaceFile = "/var/run/secrets/kubernetes.io/serviceaccount/namespace"

// KubeconfigTargets is where init leaves the kubeconfig the server runs with.
// Either, both or neither may be set.
//
// The two are for two ways of running an add-on. A file suits a machine where
// init and serve share a disk. Run as a Job, init's files die with its pod, so
// there it writes a Secret of the cluster the Job runs in, which the server's
// Deployment mounts.
type KubeconfigTargets struct {
	// File is a path on local disk.
	File string
	// Secret names a Secret of the cluster init runs in as a pod, as
	// "<namespace>/<name>" or "<name>" for the pod's own namespace.
	Secret string
}

// AddFlags registers --write-kubeconfig and --write-kubeconfig-secret.
func (t *KubeconfigTargets) AddFlags(fs *flag.FlagSet) {
	fs.StringVar(&t.File, "write-kubeconfig", t.File,
		"create the server's identity in the add-on workspace and write its kubeconfig to this file")
	fs.StringVar(&t.Secret, "write-kubeconfig-secret", t.Secret,
		"create the server's identity in the add-on workspace and write its kubeconfig to this Secret, [<namespace>/]<name>, key "+KubeconfigSecretKey+
			", of the cluster init runs in as a pod (the namespace defaults to the pod's own)")
}

// Requested reports whether the server's identity is wanted at all.
func (t KubeconfigTargets) Requested() bool {
	return t.File != "" || t.Secret != ""
}

// Validate checks what can be checked before anything is installed: that the
// Secret is well named and that its namespace is known.
func (t KubeconfigTargets) Validate() error {
	if t.Secret == "" {
		return nil
	}
	_, _, err := ParseSecretRef(t.Secret, podNamespace)
	return err
}

// Write leaves kubeconfig at every target that is set. The Secret is written
// with the pod's own service account, to the cluster the pod runs in: a
// different cluster and a different credential from the kubeconfig init
// installs the add-on with.
func (t KubeconfigTargets) Write(ctx context.Context, kubeconfig *clientcmdapi.Config) error {
	if !t.Requested() {
		return nil
	}
	data, err := clientcmd.Write(*kubeconfig)
	if err != nil {
		return fmt.Errorf("serializing the kubeconfig: %w", err)
	}
	if t.File != "" {
		if err := clientcmd.WriteToFile(*kubeconfig, t.File); err != nil {
			return fmt.Errorf("writing %s: %w", t.File, err)
		}
	}
	if t.Secret != "" {
		namespace, name, err := ParseSecretRef(t.Secret, podNamespace)
		if err != nil {
			return err
		}
		hosting, err := rest.InClusterConfig()
		if err != nil {
			return fmt.Errorf("--write-kubeconfig-secret writes to the cluster init runs in as a pod: %w", err)
		}
		client, err := kubernetes.NewForConfig(hosting)
		if err != nil {
			return err
		}
		if err := WriteKubeconfigSecret(ctx, client, namespace, name, data); err != nil {
			return err
		}
	}
	return nil
}

// ParseSecretRef splits "<namespace>/<name>" or "<name>". A reference without a
// namespace takes the one defaultNamespace returns, which is only asked then.
func ParseSecretRef(ref string, defaultNamespace func() (string, error)) (namespace, name string, err error) {
	namespace, name, qualified := strings.Cut(ref, "/")
	if !qualified {
		namespace, name = "", ref
	}
	if problems := validation.IsDNS1123Subdomain(name); len(problems) > 0 {
		return "", "", fmt.Errorf("--write-kubeconfig-secret %q: want [<namespace>/]<name>; the name %q is not a Secret name: %s", ref, name, strings.Join(problems, "; "))
	}
	if !qualified {
		if namespace, err = defaultNamespace(); err != nil {
			return "", "", fmt.Errorf("--write-kubeconfig-secret %q names no namespace and the pod's own is unknown (give <namespace>/<name>): %w", ref, err)
		}
	}
	if problems := validation.IsDNS1123Label(namespace); len(problems) > 0 {
		return "", "", fmt.Errorf("--write-kubeconfig-secret %q: want [<namespace>/]<name>; %q is not a namespace: %s", ref, namespace, strings.Join(problems, "; "))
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

// WriteKubeconfigSecret brings the kubeconfig key of Secret namespace/name to
// kubeconfig, creating the Secret when there is none. Of a Secret that exists
// it writes that one key: its labels, annotations, owner references and other
// keys belong to whoever created it. client is for the cluster the Secret
// lives in, and needs get, create and update on Secrets there.
func WriteKubeconfigSecret(ctx context.Context, client kubernetes.Interface, namespace, name string, kubeconfig []byte) error {
	secrets := client.CoreV1().Secrets(namespace)
	err := retry.OnError(retry.DefaultRetry, func(err error) bool {
		// Lost a race with another writer: read again.
		return apierrors.IsConflict(err) || apierrors.IsAlreadyExists(err)
	}, func() error {
		current, err := secrets.Get(ctx, name, metav1.GetOptions{})
		if apierrors.IsNotFound(err) {
			_, err = secrets.Create(ctx, &corev1.Secret{
				ObjectMeta: metav1.ObjectMeta{Namespace: namespace, Name: name},
				Type:       corev1.SecretTypeOpaque,
				Data:       map[string][]byte{KubeconfigSecretKey: kubeconfig},
			}, metav1.CreateOptions{})
			return err
		}
		if err != nil {
			return err
		}
		if bytes.Equal(current.Data[KubeconfigSecretKey], kubeconfig) {
			return nil
		}
		if current.Data == nil {
			current.Data = map[string][]byte{}
		}
		current.Data[KubeconfigSecretKey] = kubeconfig
		_, err = secrets.Update(ctx, current, metav1.UpdateOptions{})
		return err
	})
	if err != nil {
		return fmt.Errorf("writing Secret %s/%s: %w", namespace, name, err)
	}
	return nil
}

// ServiceAccountKubeconfig is a kubeconfig that reaches what config reaches,
// at the same address and trusting the same CA, as the holder of token. Its
// one cluster, user and context are called name.
func ServiceAccountKubeconfig(config *rest.Config, name string, token []byte) (*clientcmdapi.Config, error) {
	// A copy, so that the caller's config keeps naming its CA file.
	config = rest.CopyConfig(config)
	if err := rest.LoadTLSFiles(config); err != nil {
		return nil, err
	}
	kubeconfig := clientcmdapi.NewConfig()
	kubeconfig.Clusters[name] = &clientcmdapi.Cluster{
		Server:                   config.Host,
		CertificateAuthorityData: config.CAData,
		InsecureSkipTLSVerify:    config.Insecure,
	}
	kubeconfig.AuthInfos[name] = &clientcmdapi.AuthInfo{Token: string(token)}
	kubeconfig.Contexts[name] = &clientcmdapi.Context{Cluster: name, AuthInfo: name}
	kubeconfig.CurrentContext = name
	return kubeconfig, nil
}
