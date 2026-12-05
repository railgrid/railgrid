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

package agent

import (
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"

	utilnet "k8s.io/apimachinery/pkg/util/net"
	"k8s.io/apimachinery/pkg/util/proxy"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/clientcmd"
	"k8s.io/client-go/transport"
	"k8s.io/klog/v2"
)

// What the add-on asks an agent through the tunnel. Each request arrives on a
// connection the agent picked up from the add-on, so the only caller there
// can be is the add-on, which has already decided the request may be made.
const (
	// kubernetesRoot is the cluster's API: /k8s/api/v1/pods is /api/v1/pods.
	kubernetesRoot = "/k8s"
	// sshPath turns the connection into a byte stream to the machine's sshd.
	sshPath = "/ssh"
	// sshUpgrade names that stream in the Upgrade header.
	sshUpgrade = "ssh-tunnel"
)

// kubernetesHandler serves a Kubernetes cluster's agent: the API of the
// cluster at kubeconfig, or of the one the agent runs in, as the identity
// that configuration has there.
//
// Everyone who reaches the cluster through the edge acts as that one
// identity: who may use the edge is decided in the workspace, before a
// request gets here.
func kubernetesHandler(kubeconfig string) (http.Handler, error) {
	rules := clientcmd.NewDefaultClientConfigLoadingRules()
	rules.ExplicitPath = kubeconfig
	config, err := clientcmd.NewNonInteractiveDeferredLoadingClientConfig(rules, &clientcmd.ConfigOverrides{}).ClientConfig()
	if err != nil {
		return nil, err
	}
	target, err := url.Parse(config.Host)
	if err != nil || target.Host == "" {
		return nil, fmt.Errorf("the cluster's address %q is not a URL", config.Host)
	}
	requests, err := rest.TransportFor(config)
	if err != nil {
		return nil, err
	}
	// exec, attach and port-forward upgrade the connection, which the
	// ordinary transport cannot carry: they get one that can, with the same
	// credentials.
	transportConfig, err := config.TransportConfig()
	if err != nil {
		return nil, err
	}
	tlsConfig, err := transport.TLSConfigFor(transportConfig)
	if err != nil {
		return nil, err
	}
	credentials, err := transport.HTTPWrappersForConfig(transportConfig, proxy.MirrorRequest)
	if err != nil {
		return nil, err
	}
	upgrades := utilnet.SetOldTransportDefaults(&http.Transport{
		TLSClientConfig: tlsConfig,
		DialContext:     (&net.Dialer{Timeout: 30 * time.Second, KeepAlive: 30 * time.Second}).DialContext,
	})

	// A cluster's address may carry a path of its own (one behind a proxy
	// does). Every request goes below it: the handler is given the whole
	// path and only swaps in the cluster's scheme and host. Its own location
	// needs a path too, or it answers a GET with a redirect to add a slash.
	prefix := strings.TrimRight(target.Path, "/")
	target.Path = prefix + "/"
	api := proxy.NewUpgradeAwareHandler(target, requests, false, false, failed{})
	api.UpgradeTransport = proxy.NewUpgradeRequestRoundTripper(upgrades, credentials)
	api.UseRequestLocation = true
	api.UseLocationHost = true

	mux := http.NewServeMux()
	mux.Handle(kubernetesRoot+"/", http.StripPrefix(kubernetesRoot, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// The cluster is asked as the agent, and as nobody else: whatever a
		// request carries about its caller stays behind.
		for header := range r.Header {
			if header == "Authorization" || strings.HasPrefix(header, "Impersonate-") {
				r.Header.Del(header)
			}
		}
		r.URL.Path, r.URL.RawPath = prefix+r.URL.Path, ""
		api.ServeHTTP(w, r)
	})))
	return mux, nil
}

// failed answers a request the cluster could not be reached for.
type failed struct{}

func (failed) Error(w http.ResponseWriter, _ *http.Request, err error) {
	klog.Background().WithName("agent").Error(err, "Could not reach the cluster's API")
	http.Error(w, "the edge's agent could not reach the cluster's API", http.StatusBadGateway)
}

// serverHandler serves a server's agent: a byte stream to the sshd listening
// on the machine's own port, and the runners of its harnesses (harness.go).
// The add-on speaks SSH through the stream and brings the credentials; the
// agent only carries bytes.
func serverHandler(port int, harnesses runners) http.Handler {
	log := klog.Background().WithName("agent")
	mux := http.NewServeMux()
	if harnesses != nil {
		mux.Handle(harnessPath, harnessHandler(harnesses))
	}
	mux.HandleFunc("GET "+sshPath, func(w http.ResponseWriter, r *http.Request) {
		// sshd first: while the answer is still HTTP it can say what is wrong.
		sshd, err := net.DialTimeout("tcp", net.JoinHostPort("127.0.0.1", fmt.Sprint(port)), 10*time.Second)
		if err != nil {
			log.Error(err, "Could not reach sshd", "port", port)
			http.Error(w, "the edge's agent could not reach sshd", http.StatusBadGateway)
			return
		}
		defer sshd.Close() //nolint:errcheck
		hijacker, ok := w.(http.Hijacker)
		if !ok {
			http.Error(w, "this connection cannot be turned into a stream", http.StatusInternalServerError)
			return
		}

		w.Header().Set("Connection", "Upgrade")
		w.Header().Set("Upgrade", sshUpgrade)
		w.WriteHeader(http.StatusSwitchingProtocols)
		stream, buffered, err := hijacker.Hijack()
		if err != nil {
			log.Error(err, "Could not take over the connection")
			return
		}
		defer stream.Close() //nolint:errcheck
		if err := buffered.Flush(); err != nil {
			return
		}

		done := make(chan struct{}, 2)
		go func() {
			// What the add-on sent ahead of the switch is already buffered.
			_, _ = io.Copy(sshd, buffered)
			done <- struct{}{}
		}()
		go func() {
			_, _ = io.Copy(stream, sshd)
			done <- struct{}{}
		}()
		<-done
	})
	return mux
}
