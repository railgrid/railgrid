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

package runtimecluster

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"k8s.io/apimachinery/pkg/runtime"
	utilruntime "k8s.io/apimachinery/pkg/util/runtime"
	"k8s.io/apimachinery/pkg/version"
	"k8s.io/client-go/kubernetes"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/clientcmd"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

// requestTimeout bounds every request to a runtime cluster, the first one
// included: a cluster that does not answer costs a pass this long, not a
// worker.
const requestTimeout = 15 * time.Second

// Cluster is a runtime cluster as one pass of the controller reaches it.
type Cluster interface {
	// Version asks the cluster's API server for its version. It is the
	// check that the cluster answers with the credentials given.
	Version(ctx context.Context) (string, error)

	// Client reads and writes the cluster's objects. Kinds outside the
	// core, apps and rbac groups are unstructured.
	Client() client.Client
}

// Connector makes the Cluster a kubeconfig's REST config points at. It does
// not have to reach the cluster: Version is what tells whether it answers.
type Connector func(config *rest.Config) (Cluster, error)

// remoteScheme holds the kinds the controller reads from a runtime cluster
// with a typed client.
var remoteScheme = func() *runtime.Scheme {
	scheme := runtime.NewScheme()
	utilruntime.Must(clientgoscheme.AddToScheme(scheme))
	return scheme
}()

// restCluster is a Cluster over a REST config.
type restCluster struct {
	client    client.Client
	discovery rest.Interface
}

// Connect is the Connector the controller runs with. The client it returns
// discovers the cluster's APIs when it is first used, so nothing here waits
// for the cluster.
func Connect(config *rest.Config) (Cluster, error) {
	c, err := client.New(config, client.Options{Scheme: remoteScheme})
	if err != nil {
		return nil, err
	}
	clientset, err := kubernetes.NewForConfig(config)
	if err != nil {
		return nil, err
	}
	return &restCluster{client: c, discovery: clientset.Discovery().RESTClient()}, nil
}

func (c *restCluster) Client() client.Client { return c.client }

func (c *restCluster) Version(ctx context.Context) (string, error) {
	body, err := c.discovery.Get().AbsPath("/version").Do(ctx).Raw()
	if err != nil {
		return "", err
	}
	var info version.Info
	if err := json.Unmarshal(body, &info); err != nil {
		return "", fmt.Errorf("reading the cluster's version: %w", err)
	}
	return info.GitVersion, nil
}

// restConfigFromKubeconfig is the REST config of a kubeconfig's current
// context, with every request bounded by requestTimeout.
//
// The kubeconfig comes from a Secret and is used inside the operator's pod,
// so it has to carry its credentials itself. One that names a command to run
// for them, or a file to read, is refused: the command would run with the
// operator's privileges, and a file such as the operator's own service
// account token would be sent to whatever server the kubeconfig names.
func restConfigFromKubeconfig(kubeconfig []byte) (*rest.Config, error) {
	raw, err := clientcmd.Load(kubeconfig)
	if err != nil {
		return nil, fmt.Errorf("it is not a kubeconfig: %w", err)
	}
	kubeContext, ok := raw.Contexts[raw.CurrentContext]
	if !ok || kubeContext == nil {
		return nil, errors.New("it has no current context")
	}
	cluster := raw.Clusters[kubeContext.Cluster]
	if cluster == nil {
		return nil, fmt.Errorf("its current context names a cluster %q it does not have", kubeContext.Cluster)
	}
	if cluster.CertificateAuthority != "" {
		return nil, errors.New("its cluster names a certificate authority file: inline it as certificate-authority-data")
	}
	if user := raw.AuthInfos[kubeContext.AuthInfo]; user != nil {
		switch {
		case user.Exec != nil:
			return nil, errors.New("its user runs a command for credentials (exec), which the operator does not do: use a token or a client certificate")
		case user.AuthProvider != nil:
			return nil, errors.New("its user names an auth provider, which the operator does not run: use a token or a client certificate")
		case user.TokenFile != "":
			return nil, errors.New("its user names a token file: inline the token")
		case user.ClientCertificate != "" || user.ClientKey != "":
			return nil, errors.New("its user names client certificate files: inline them as client-certificate-data and client-key-data")
		}
	}
	config, err := clientcmd.NewNonInteractiveClientConfig(*raw, raw.CurrentContext, &clientcmd.ConfigOverrides{}, nil).ClientConfig()
	if err != nil {
		return nil, err
	}
	config.Timeout = requestTimeout
	config.UserAgent = fieldOwner
	return config, nil
}
