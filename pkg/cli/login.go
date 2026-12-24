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

package cli

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/tls"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"runtime"
	"strings"
	"time"

	"github.com/spf13/cobra"
	"golang.org/x/oauth2"
	"k8s.io/client-go/tools/clientcmd"
	clientcmdapi "k8s.io/client-go/tools/clientcmd/api"

	tenancyv1alpha1 "github.com/railgrid/railgrid/apis/tenancy/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/sdk/statuspage"
)

// The sign-in routes of railgrid's authentication service.
const (
	pathAuthConfig      = "/services/authentication/config"
	pathAuthorize       = "/services/authentication/oidc/authorize"
	pathTokenLogin      = "/services/authentication/token-login"
	pathDeviceStart     = "/services/authentication/device/start"
	pathDevicePoll      = "/services/authentication/device/poll"
	pathDeviceAck       = "/services/authentication/device/ack"
	deviceLoginHPKEInfo = "railgrid-device-login-v1"
)

// serverEnv names the environment variable read when --server is not given.
const serverEnv = "RAILGRID_SERVER"

type loginOptions struct {
	server   string
	token    string
	device   bool
	insecure bool
}

func newLoginCommand(session *Session) *cobra.Command {
	var opts loginOptions
	cmd := &cobra.Command{
		Use:   "login",
		Short: "Sign in to railgrid",
		Long: `Sign in and write the kubeconfig context "railgrid", pointed at your
workspace and made current.

  railgrid login --server https://railgrid.example.com     opens the browser
  railgrid login --server https://railgrid.example.com --device
  railgrid login --server https://railgrid.example.com --token <token>
  railgrid login                                           again, to the same address

Signing in through the browser keeps the session going by itself: kubectl
and railgrid fetch a new token when the old one is about to expire.`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if opts.server == "" {
				opts.server = os.Getenv(serverEnv)
			}
			if opts.server == "" {
				// Signing in again: the address of the session there is.
				if ws, err := session.Workspace(); err == nil {
					opts.server = ws.Server
					opts.insecure = opts.insecure || ws.config.Insecure
				}
			}
			if opts.server == "" {
				return fmt.Errorf("where is railgrid? pass --server https://<address> or set %s", serverEnv)
			}
			server, err := url.Parse(opts.server)
			if err != nil || server.Host == "" || (server.Scheme != "https" && server.Scheme != "http") {
				return fmt.Errorf("--server %q is not an http(s) address", opts.server)
			}
			opts.server = server.Scheme + "://" + server.Host
			return login(cmd.Context(), cmd.OutOrStdout(), session, opts)
		},
	}
	cmd.Flags().StringVar(&opts.server, "server", "", "railgrid's address (or set "+serverEnv+")")
	cmd.Flags().StringVar(&opts.token, "token", "", "sign in with a static token instead of the browser")
	cmd.Flags().BoolVar(&opts.device, "device", false, "sign in using a code in a browser on another device")
	cmd.Flags().BoolVar(&opts.insecure, "insecure-skip-tls-verify", false, "do not verify railgrid's certificate (development only)")
	return cmd
}

func login(ctx context.Context, out io.Writer, session *Session, opts loginOptions) error {
	if opts.device && opts.token != "" {
		return errors.New("--device and --token cannot be used together")
	}

	transport := &http.Transport{
		Proxy:           http.ProxyFromEnvironment,
		TLSClientConfig: &tls.Config{InsecureSkipVerify: opts.insecure}, //nolint:gosec // a development flag, off by default
	}
	defer transport.CloseIdleConnections()
	client := &http.Client{Timeout: 30 * time.Second, Transport: transport}

	var response tenancyv1alpha1.LoginResponse
	var ack func()
	var err error
	switch {
	case opts.token != "":
		response, err = tokenLogin(ctx, client, opts)
	case opts.device:
		response, ack, err = deviceLogin(ctx, out, client, opts)
	default:
		response, err = browserLogin(ctx, out, client, opts)
	}
	if err != nil {
		return err
	}

	// The hub answers a sign-in with a kubeconfig for the account's
	// workspace. Its cluster is taken as it is; how to sign in is this
	// command's own.
	answered, err := clientcmd.Load(response.Kubeconfig)
	if err != nil || len(answered.Clusters) == 0 {
		return fmt.Errorf("railgrid answered the sign-in without a usable kubeconfig: %v", err)
	}
	var cluster *clientcmdapi.Cluster
	for _, cluster = range answered.Clusters {
		break
	}
	cluster.InsecureSkipTLSVerify = cluster.InsecureSkipTLSVerify || opts.insecure

	user := &clientcmdapi.AuthInfo{Token: opts.token}
	var (
		prevTokens []byte
		hadTokens  bool
	)
	if opts.token == "" {
		if response.IDToken == "" || response.IssuerURL == "" {
			return errors.New("railgrid answered the sign-in without a token")
		}
		prevTokens, hadTokens, err = snapshotTokens(opts.server)
		if err != nil {
			return fmt.Errorf("reading the existing session: %w", err)
		}
		if err := saveTokens(opts.server, &tokens{
			IDToken: response.IDToken, RefreshToken: response.RefreshToken, ExpiresAt: response.ExpiresAt,
			IssuerURL: response.IssuerURL, ClientID: response.ClientID, InsecureSkipTLSVerify: opts.insecure,
		}); err != nil {
			return fmt.Errorf("saving the session: %w", err)
		}
		if user, err = execUser(opts.server); err != nil {
			_ = restoreTokens(opts.server, prevTokens, hadTokens)
			return err
		}
	}
	if err := session.signIn(cluster, user); err != nil {
		if opts.token == "" {
			_ = restoreTokens(opts.server, prevTokens, hadTokens)
		}
		return err
	}
	if ack != nil {
		ack()
	}

	who := response.Email
	if who == "" {
		who = response.UserID
	}
	_, _ = fmt.Fprintf(out, "Signed in as %s.\n", who)
	if _, workspace := splitServer(cluster.Server); workspace == "" {
		_, _ = fmt.Fprintf(out, "Your first workspace is still being made. Run 'railgrid use' in a moment to pick it.\n")
		return nil
	}
	_, _ = fmt.Fprintf(out, "kubectl now talks to your workspace (context %q in %s).\n", WorkspaceContext, session.kubeconfigFile())
	if opts.token == "" && response.RefreshToken == "" {
		_, _ = fmt.Fprintln(out, "The identity provider issued no refresh token: you will have to sign in again when this one expires.")
	}
	_, _ = fmt.Fprintf(out, "\nNext:\n  railgrid use       your workspaces, and what is in this one\n")
	return nil
}

// execUser is the kubeconfig user of a browser sign-in: kubectl asks this
// same binary for the token, which refreshes it when it has to.
func execUser(server string) (*clientcmdapi.AuthInfo, error) {
	self, err := os.Executable()
	if err != nil {
		return nil, fmt.Errorf("finding the railgrid binary: %w", err)
	}
	return &clientcmdapi.AuthInfo{Exec: &clientcmdapi.ExecConfig{
		APIVersion:      "client.authentication.k8s.io/v1",
		Command:         self,
		Args:            []string{"get-token", "--server=" + server},
		InteractiveMode: clientcmdapi.NeverExecInteractiveMode,
		InstallHint:     "This kubeconfig signs in with the railgrid command line, which is no longer at the path above. Install it and run 'railgrid login' again.",
	}}, nil
}

// tokenLogin signs in with a static token: the hub checks it and makes sure
// the account behind it has a workspace.
func tokenLogin(ctx context.Context, client *http.Client, opts loginOptions) (tenancyv1alpha1.LoginResponse, error) {
	var none tenancyv1alpha1.LoginResponse
	body, _ := json.Marshal(map[string]string{"token": opts.token})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, opts.server+pathTokenLogin, bytes.NewReader(body))
	if err != nil {
		return none, err
	}
	req.Header.Set("Content-Type", "application/json")
	// The first sign-in of a token waits for its workspace.
	slow := *client
	slow.Timeout = 3 * time.Minute
	resp, err := slow.Do(req)
	if err != nil {
		return none, fmt.Errorf("reaching railgrid at %s: %w", opts.server, err)
	}
	defer resp.Body.Close() //nolint:errcheck
	switch resp.StatusCode {
	case http.StatusOK:
	case http.StatusUnauthorized:
		return none, errors.New("railgrid does not know that token")
	case http.StatusNotFound:
		return none, fmt.Errorf("%s does not take token sign-ins (is it railgrid's address?)", opts.server)
	default:
		detail, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return none, fmt.Errorf("signing in: HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(detail)))
	}
	var response tenancyv1alpha1.LoginResponse
	if err := json.NewDecoder(resp.Body).Decode(&response); err != nil {
		return none, fmt.Errorf("reading railgrid's answer: %w", err)
	}
	return response, nil
}

// browserLogin signs in through the identity provider. The hub runs the
// exchange; this command opens the browser at it and waits, on a local port,
// for the browser to come back with the answer.
func browserLogin(ctx context.Context, out io.Writer, client *http.Client, opts loginOptions) (tenancyv1alpha1.LoginResponse, error) {
	var none tenancyv1alpha1.LoginResponse
	var config struct {
		OIDC bool `json:"oidc"`
	}
	resp, err := client.Get(opts.server + pathAuthConfig)
	if err != nil {
		return none, fmt.Errorf("reaching railgrid at %s: %w", opts.server, err)
	}
	err = json.NewDecoder(resp.Body).Decode(&config)
	_ = resp.Body.Close()
	if err != nil || resp.StatusCode != http.StatusOK {
		return none, fmt.Errorf("%s did not answer as railgrid does (HTTP %d)", opts.server, resp.StatusCode)
	}
	if !config.OIDC {
		return none, fmt.Errorf("%s has no identity provider to sign in through: use --token", opts.server)
	}

	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return none, fmt.Errorf("listening for the browser to come back: %w", err)
	}
	answer := make(chan string, 1)
	server := &http.Server{ReadHeaderTimeout: 10 * time.Second, Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/callback" || r.URL.Query().Get("response") == "" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Content-Security-Policy", "default-src 'none'; style-src 'unsafe-inline'; frame-ancestors 'none'")
		_ = statuspage.Render(w, statuspage.Page{
			Title:   "Railgrid — Signed in",
			Heading: "Signed in",
			Message: "You can close this tab and go back to the terminal.",
			State:   statuspage.Success,
		})
		select {
		case answer <- r.URL.Query().Get("response"):
		default:
		}
	})}
	go func() { _ = server.Serve(listener) }()
	defer server.Close() //nolint:errcheck

	state := make([]byte, 8)
	if _, err := rand.Read(state); err != nil {
		return none, err
	}
	authorize := fmt.Sprintf("%s%s?p=%d&s=%s&v=%s", opts.server, pathAuthorize,
		listener.Addr().(*net.TCPAddr).Port, hex.EncodeToString(state), oauth2.GenerateVerifier())
	if err := openBrowser(authorize); err != nil {
		_, _ = fmt.Fprintf(out, "Open this address in a browser to sign in:\n\n  %s\n\n", authorize)
	} else {
		_, _ = fmt.Fprintf(out, "Your browser is open to sign in. If it is not, open:\n\n  %s\n\n", authorize)
	}

	waiting, cancel := context.WithTimeout(ctx, 10*time.Minute)
	defer cancel()
	select {
	case <-waiting.Done():
		return none, errors.New("gave up waiting for the sign-in in the browser")
	case encoded := <-answer:
		raw, err := base64.URLEncoding.DecodeString(encoded)
		if err != nil {
			return none, fmt.Errorf("reading railgrid's answer: %w", err)
		}
		var response tenancyv1alpha1.LoginResponse
		if err := json.Unmarshal(raw, &response); err != nil {
			return none, fmt.Errorf("reading railgrid's answer: %w", err)
		}
		return response, nil
	}
}

// openBrowser opens an address in the user's browser. RAILGRID_NO_BROWSER
// turns it off, for a machine with none.
func openBrowser(address string) error {
	if os.Getenv("RAILGRID_NO_BROWSER") != "" {
		return errors.New("no browser")
	}
	switch runtime.GOOS {
	case "darwin":
		return exec.Command("open", address).Start()
	case "windows":
		return exec.Command("rundll32", "url.dll,FileProtocolHandler", address).Start()
	default:
		return exec.Command("xdg-open", address).Start()
	}
}
