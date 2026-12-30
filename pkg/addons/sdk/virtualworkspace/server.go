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

package virtualworkspace

import (
	"context"
	"crypto/x509"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	frameworkoptions "github.com/kcp-dev/virtual-workspace-framework/pkg/options"
	"github.com/kcp-dev/virtual-workspace-framework/pkg/rootapiserver"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/runtime/serializer"
	"k8s.io/apiserver/pkg/authentication/authenticator"
	"k8s.io/apiserver/pkg/authentication/request/headerrequest"
	"k8s.io/apiserver/pkg/authentication/user"
	genericapirequest "k8s.io/apiserver/pkg/endpoints/request"
	genericapiserver "k8s.io/apiserver/pkg/server"
	"k8s.io/apiserver/pkg/server/dynamiccertificates"
	"k8s.io/apiserver/pkg/server/healthz"
	genericoptions "k8s.io/apiserver/pkg/server/options"
	"k8s.io/klog/v2"
)

// Options configures an add-on's server.
type Options struct {
	// Name is the add-on's, for logs and the server's identity.
	Name string
	// VirtualWorkspaces are what the server serves, tried in order.
	VirtualWorkspaces []rootapiserver.NamedVirtualWorkspace
	// ReadyChecks are added to /readyz, next to each virtual workspace's own.
	ReadyChecks []healthz.HealthChecker
	// Addr is the address the server listens on, host:port.
	Addr string
	// CertFile and KeyFile, when both are set, make the server serve TLS
	// with them. Unset, it serves plain HTTP, for an installation where the
	// address is reached only by kcp and the add-on's own clients over a
	// trusted network.
	CertFile, KeyFile string
	// ClientCAFile is the CA bundle of the client certificate kcp presents
	// when it forwards a request (kcp's
	// --virtual-resource-endpoint-client-cert-file). It is how the server
	// tells kcp from anyone else that reaches its address, and so whether to
	// believe who the request says it is from. It takes TLS: a certificate
	// is presented on no other connection. Unset, nobody is believed, and
	// nothing kcp forwards is served.
	ClientCAFile string
	// ClientNames are the common names kcp's certificate may carry. Unset,
	// KCPClientName.
	ClientNames []string
}

// KCPClientName is the common name of the client certificate kcp presents to
// an add-on, unless Options.ClientNames says otherwise.
const KCPClientName = "kcp-virtual-resources"

// Server is an add-on's server.
type Server struct {
	name     string
	addr     string
	tls      bool
	knowsKCP bool
	server   *rootapiserver.Server
	prepare  sync.Once
	runnable preparedServer
}

// preparedServer is what PrepareRun returns.
type preparedServer interface {
	RunWithContext(ctx context.Context) error
}

// prepared installs the health endpoints, once.
func (s *Server) prepared() preparedServer {
	s.prepare.Do(func() { s.runnable = s.server.GenericAPIServer.PrepareRun() })
	return s.runnable
}

// New builds an add-on's server out of its virtual workspaces.
func New(opts Options) (*Server, error) {
	scheme := runtime.NewScheme()
	metav1.AddToGroupVersion(scheme, schema.GroupVersion{Group: "", Version: "v1"})
	recommended := genericapiserver.NewRecommendedConfig(serializer.NewCodecFactory(scheme))
	// Every request an add-on serves bounds itself: a verb's own limits, a
	// tunnel or a stream for as long as it is open. The chain's timeout and
	// in-flight limit apply to none of them.
	recommended.LongRunningFunc = func(*http.Request, *genericapirequest.RequestInfo) bool { return true }
	recommended.ReadyzChecks = append(recommended.ReadyzChecks, opts.ReadyChecks...)
	kcp, err := newVoucher(opts.ClientCAFile, opts.ClientNames)
	if err != nil {
		return nil, err
	}
	recommended.Authentication.Authenticator = requestAuthenticator(kcp)

	useTLS := opts.CertFile != "" && opts.KeyFile != ""
	// The API server derives its external address from its secure port;
	// without one it has to be told. Only discovery documents carry it.
	recommended.ExternalAddress = "localhost:0"
	if host, port, err := net.SplitHostPort(opts.Addr); err == nil {
		if host == "" {
			host = "localhost"
		}
		recommended.ExternalAddress = net.JoinHostPort(host, port)
	}
	if useTLS {
		serving, err := secureServing(opts.Addr, opts.CertFile, opts.KeyFile)
		if err != nil {
			return nil, err
		}
		if err := serving.ApplyTo(&recommended.SecureServing, &recommended.LoopbackClientConfig); err != nil {
			return nil, fmt.Errorf("configuring serving: %w", err)
		}
		if opts.ClientCAFile != "" {
			// Asked for, not required: the health endpoints are served to
			// anyone, and the authenticator decides what a certificate is
			// worth.
			clientCA, err := dynamiccertificates.NewDynamicCAContentFromFile("kcp-client", opts.ClientCAFile)
			if err != nil {
				return nil, fmt.Errorf("the CA of kcp's client certificate: %w", err)
			}
			recommended.SecureServing.ClientCA = clientCA
		}
	}

	config, err := rootapiserver.NewConfig(recommended)
	if err != nil {
		return nil, err
	}
	registered := func() []rootapiserver.NamedVirtualWorkspace { return config.Extra.VirtualWorkspaces }
	// Every decision is kcp's, asked in the workspace. The framework's default
	// lets system:masters through without asking; here that group arrives in
	// the X-Remote-Group kcp stamps for a caller, so it is asked about like
	// any other.
	authorization := frameworkoptions.NewAuthorization()
	authorization.AlwaysAllowGroups = nil
	if err := authorization.ApplyTo(&recommended.Config, registered); err != nil {
		return nil, err
	}
	recommended.Authorization.Authorizer = RefuseImpersonation(recommended.Authorization.Authorizer)
	if err := frameworkoptions.NewAdmission().ApplyTo(&recommended.Config, registered); err != nil {
		return nil, err
	}
	config.Extra.VirtualWorkspaces = opts.VirtualWorkspaces

	server, err := rootapiserver.NewServer(config.Complete(), genericapiserver.NewEmptyDelegate())
	if err != nil {
		return nil, fmt.Errorf("creating the %s server: %w", opts.Name, err)
	}
	// The chain's authentication filter removes the Authorization header once
	// it has decided who the caller is. A handler that hands the bearer on, or
	// authenticates its callers itself, reads it from the context instead.
	server.GenericAPIServer.Handler.FullHandlerChain = withBearer(server.GenericAPIServer.Handler.FullHandlerChain)
	return &Server{name: opts.Name, addr: opts.Addr, tls: useTLS, knowsKCP: useTLS && kcp != nil, server: server}, nil
}

// Handler is the server's whole HTTP surface, health endpoints included, for
// tests.
func (s *Server) Handler() http.Handler {
	s.prepared()
	return s.server.GenericAPIServer.Handler
}

// Run serves until ctx ends.
func (s *Server) Run(ctx context.Context) error {
	prepared := s.prepared()
	if !s.knowsKCP {
		klog.Background().WithName(s.name).Info("kcp cannot be told from anyone else here, so nothing it forwards will be served: " +
			"serve TLS and name the CA of kcp's client certificate")
	}
	if s.tls {
		klog.Background().WithName(s.name).Info("listening", "addr", s.addr, "tls", true)
		return prepared.RunWithContext(ctx)
	}
	// The API server listens only when it serves TLS. Without, it runs for
	// its lifecycle (health, post-start hooks, graceful shutdown) and its
	// handler is served on a plain listener.
	srv := &http.Server{Addr: s.addr, Handler: s.server.GenericAPIServer.Handler, ReadHeaderTimeout: 10 * time.Second}
	failed := make(chan error, 2)
	go func() {
		if err := prepared.RunWithContext(ctx); err != nil {
			failed <- err
		}
	}()
	go func() {
		klog.Background().WithName(s.name).Info("listening", "addr", s.addr, "tls", false)
		if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			failed <- err
		}
	}()
	select {
	case err := <-failed:
		return err
	case <-ctx.Done():
	}
	shutdown, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	return srv.Shutdown(shutdown)
}

func secureServing(addr, certFile, keyFile string) (*genericoptions.SecureServingOptionsWithLoopback, error) {
	host, portText, err := net.SplitHostPort(addr)
	if err != nil {
		return nil, fmt.Errorf("address %q: %w", addr, err)
	}
	port, err := strconv.Atoi(portText)
	if err != nil {
		return nil, fmt.Errorf("address %q: %w", addr, err)
	}
	serving := genericoptions.NewSecureServingOptions().WithLoopback()
	serving.BindPort = port
	if host != "" {
		if serving.BindAddress = net.ParseIP(host); serving.BindAddress == nil {
			return nil, fmt.Errorf("address %q: host must be an IP address", addr)
		}
	}
	serving.ServerCert.CertKey.CertFile = certFile
	serving.ServerCert.CertKey.KeyFile = keyFile
	return serving, nil
}

// voucher is who may say who a request is from: kcp, known by the client
// certificate it presents. kcp sends an add-on no credential of its own and
// none of the caller's, so a certificate is all there is to know it by.
type voucher struct {
	roots *x509.CertPool
	names []string
}

func newVoucher(caFile string, names []string) (*voucher, error) {
	if caFile == "" {
		return nil, nil
	}
	pem, err := os.ReadFile(caFile)
	if err != nil {
		return nil, fmt.Errorf("the CA of kcp's client certificate: %w", err)
	}
	roots := x509.NewCertPool()
	if !roots.AppendCertsFromPEM(pem) {
		return nil, fmt.Errorf("the CA of kcp's client certificate: %s holds no certificate", caFile)
	}
	if len(names) == 0 {
		names = []string{KCPClientName}
	}
	return &voucher{roots: roots, names: names}, nil
}

// vouches reports whether the request came over a connection kcp
// authenticated on: a client certificate the CA signed, for client use, in
// one of the names.
func (v *voucher) vouches(r *http.Request) bool {
	if v == nil || r.TLS == nil || len(r.TLS.PeerCertificates) == 0 {
		return false
	}
	leaf := r.TLS.PeerCertificates[0]
	intermediates := x509.NewCertPool()
	for _, cert := range r.TLS.PeerCertificates[1:] {
		intermediates.AddCert(cert)
	}
	if _, err := leaf.Verify(x509.VerifyOptions{
		Roots:         v.roots,
		Intermediates: intermediates,
		KeyUsages:     []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth},
	}); err != nil {
		return false
	}
	return slices.Contains(v.names, leaf.Subject.CommonName)
}

// The headers kcp names the caller in, at their default names.
var (
	userHeaders  = []string{"X-Remote-User"}
	uidHeaders   = []string{"X-Remote-Uid"}
	groupHeaders = []string{"X-Remote-Group"}
	extraHeaders = []string{"X-Remote-Extra-"}
)

var anonymous = &authenticator.Response{User: &user.DefaultInfo{Name: user.Anonymous, Groups: []string{user.AllUnauthenticated}}}

// requestAuthenticator decides who a request is from. A request for
// Workspaces is authenticated in its workspace (see the package doc); any
// other is anonymous to the chain, and its handler decides about it. The
// X-Remote-* headers are taken off every request, believed or not.
func requestAuthenticator(kcp *voucher) authenticator.Request {
	return authenticator.RequestFunc(func(r *http.Request) (*authenticator.Response, bool, error) {
		claimed, _ := claimedCaller(r)
		reviewer, ok := r.Context().Value(reviewerKey{}).(*Reviewer)
		if !ok {
			return anonymous, true, nil
		}
		if _, ok := discoveryVersion(r.Context()); ok {
			// Of no workspace, so there is none to authenticate anyone in.
			return anonymous, true, nil
		}
		cluster := genericapirequest.ClusterFrom(r.Context())
		if cluster == nil {
			return nil, false, nil
		}
		if kcp.vouches(r) {
			if claimed == nil {
				return nil, false, fmt.Errorf("kcp forwarded a request without naming its caller")
			}
			return &authenticator.Response{User: claimed}, true, nil
		}
		// Not kcp: whoever it is speaks for themselves only, with a bearer
		// of their own.
		token := bearerToken(r)
		if token == "" {
			return nil, false, nil
		}
		presenter, err := reviewer.Authenticate(r.Context(), cluster.Name.String(), token)
		if errors.Is(err, ErrNoCaller) {
			return nil, false, nil
		}
		if err != nil {
			return nil, false, err
		}
		return &authenticator.Response{User: presenter}, true, nil
	})
}

// clearRemoteAuthHeaders strips every X-Remote-* caller identity header from h
// regardless of whether X-Remote-User was present, so untrusted callers cannot
// smuggle X-Remote-Extra-*, X-Remote-Group, or X-Remote-Uid headers downstream.
func clearRemoteAuthHeaders(h http.Header) {
	headerrequest.ClearAuthenticationHeaders(
		h,
		headerrequest.StaticStringSlice(userHeaders),
		headerrequest.StaticStringSlice(uidHeaders),
		headerrequest.StaticStringSlice(groupHeaders),
		headerrequest.StaticStringSlice(extraHeaders),
	)
}

// claimedCaller is who the X-Remote-* headers name, or nil. It takes all
// X-Remote-* headers off the request unconditionally, even when X-Remote-User
// is absent.
func claimedCaller(r *http.Request) (user.Info, error) {
	defer clearRemoteAuthHeaders(r.Header)
	authn, err := headerrequest.New(userHeaders, uidHeaders, groupHeaders, extraHeaders)
	if err != nil {
		return nil, err
	}
	response, ok, err := authn.AuthenticateRequest(r)
	if err != nil || !ok || response.User.GetName() == "" {
		return nil, ErrNoCaller
	}
	return response.User, nil
}

// bearerKey holds the bearer withBearer kept.
type bearerKey struct{}

// withBearer keeps the request's bearer in its context. It goes outside the
// chain, whose authentication filter removes the Authorization header.
func withBearer(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if token := bearerToken(r); token != "" {
			r = r.WithContext(context.WithValue(r.Context(), bearerKey{}, token))
		}
		next.ServeHTTP(w, r)
	})
}

// BearerFrom is the bearer the request came with, or "".
func BearerFrom(ctx context.Context) string {
	token, _ := ctx.Value(bearerKey{}).(string)
	return token
}

// bearerToken is the request's bearer, or "".
func bearerToken(r *http.Request) string {
	scheme, token, found := strings.Cut(r.Header.Get("Authorization"), " ")
	if !found || !strings.EqualFold(scheme, "Bearer") {
		return ""
	}
	return strings.TrimSpace(token)
}
