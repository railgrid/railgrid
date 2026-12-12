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

// Package cli is the railgrid command line: signing in, and choosing what
// kubectl and the other commands talk to.
//
// Everything it knows about a session is in the user's kubeconfig, in
// entries it owns:
//
//	context "railgrid"        the workspace: <server>/clusters/<cluster>
//	context "railgrid-edge"   something inside that workspace kubectl can be
//	                          pointed into (a Kubernetes edge's cluster)
//	user    "railgrid"        how both sign in
//
// The commands themselves always use the workspace context, whatever
// kubectl's current context is. So pointing kubectl into an edge never costs
// access to the workspace: "railgrid edges" and "kubectl --context railgrid"
// still reach it, and "railgrid use --workspace" points kubectl back.
package cli

import (
	"errors"
	"fmt"
	"os"
	"strings"

	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/clientcmd"
	clientcmdapi "k8s.io/client-go/tools/clientcmd/api"
)

const (
	// WorkspaceContext names the kubeconfig cluster, user and context of the
	// signed-in workspace.
	WorkspaceContext = "railgrid"
	// TargetContext names the kubeconfig cluster and context of what kubectl
	// was pointed into inside that workspace. There is one: pointing kubectl
	// somewhere else replaces it.
	TargetContext = "railgrid-edge"

	clustersSegment = "/clusters/"
)

// ErrNotLoggedIn is returned when the kubeconfig has no railgrid session.
var ErrNotLoggedIn = errors.New("not logged in: run 'railgrid login --server https://<your railgrid address>'")

// Session is the railgrid entries of one kubeconfig.
type Session struct {
	// Kubeconfig is the --kubeconfig flag: the file to use instead of
	// $KUBECONFIG or ~/.kube/config.
	Kubeconfig string
}

func (s *Session) rules() *clientcmd.ClientConfigLoadingRules {
	rules := clientcmd.NewDefaultClientConfigLoadingRules()
	rules.ExplicitPath = s.Kubeconfig
	return rules
}

// load reads the kubeconfig. A missing file is an empty one.
func (s *Session) load() (*clientcmdapi.Config, error) {
	config, err := s.rules().GetStartingConfig()
	if err != nil {
		return nil, fmt.Errorf("reading the kubeconfig: %w", err)
	}
	return config, nil
}

// save writes the kubeconfig back where it was read from.
func (s *Session) save(config *clientcmdapi.Config) error {
	rules := s.rules()
	if rules.ExplicitPath == "" && len(rules.Precedence) > 0 {
		// Several files can make up a kubeconfig; changes go to the first.
		rules.ExplicitPath = rules.Precedence[0]
		if file := rules.GetDefaultFilename(); file != "" {
			rules.ExplicitPath = file
		}
	}
	if err := clientcmd.ModifyConfig(rules, *config, true); err != nil {
		return fmt.Errorf("writing the kubeconfig: %w", err)
	}
	return nil
}

// Workspace is the workspace a session is in.
type Workspace struct {
	// Server is kcp's address, without a cluster: what the kubeconfig
	// points at.
	Server string
	// Hub is the address the session was signed in at, the console's, where
	// the sign-in lives; "" for a token sign-in, which keeps none.
	Hub string
	// Cluster is the workspace's kcp logical cluster. Empty when the session
	// has no workspace yet (an account whose first workspace is still being
	// made).
	Cluster string
	// Target is the name of what kubectl is pointed into inside the
	// workspace, "" when kubectl points at the workspace itself or at
	// something that is not railgrid's.
	Target string

	config *rest.Config
}

// Workspace returns the workspace the session is in.
func (s *Session) Workspace() (*Workspace, error) {
	raw, err := s.load()
	if err != nil {
		return nil, err
	}
	cluster := raw.Clusters[WorkspaceContext]
	if raw.Contexts[WorkspaceContext] == nil || cluster == nil {
		return nil, ErrNotLoggedIn
	}
	config, err := clientcmd.NewNonInteractiveClientConfig(*raw, WorkspaceContext, &clientcmd.ConfigOverrides{}, s.rules()).ClientConfig()
	if err != nil {
		return nil, fmt.Errorf("the railgrid entries of the kubeconfig are unusable (%w); run 'railgrid login' again", err)
	}
	ws := &Workspace{config: config}
	ws.Server, ws.Cluster = splitServer(cluster.Server)
	if user := raw.AuthInfos[WorkspaceContext]; user != nil && user.Exec != nil {
		for _, arg := range user.Exec.Args {
			if hub, found := strings.CutPrefix(arg, "--server="); found {
				ws.Hub = hub
			}
		}
	}
	if raw.CurrentContext == TargetContext {
		if target := raw.Clusters[TargetContext]; target != nil {
			ws.Target = targetName(target.Server)
		}
	}
	return ws, nil
}

// splitServer splits a kubeconfig server into railgrid's address and the
// cluster below it.
func splitServer(server string) (base, cluster string) {
	base, rest, found := strings.Cut(strings.TrimRight(server, "/"), clustersSegment)
	if !found {
		return base, ""
	}
	cluster, _, _ = strings.Cut(rest, "/")
	return base, cluster
}

// targetName is the name of what a target's server points into. A target is
// a verb on a named object, .../<resource>/<name>/<verb>, so it is the
// segment before the last.
func targetName(server string) string {
	segments := strings.Split(strings.TrimRight(server, "/"), "/")
	if len(segments) < 2 {
		return ""
	}
	return segments[len(segments)-2]
}

// At returns a client configuration for a path on railgrid's address, as the
// signed-in user: "/services/tenancy" for the tenancy service, and so on.
func (w *Workspace) At(path string) *rest.Config {
	config := rest.CopyConfig(w.config)
	config.Host = w.Server + path
	return config
}

// Config returns a client configuration for the workspace itself.
func (w *Workspace) Config() (*rest.Config, error) {
	if w.Cluster == "" {
		return nil, errors.New("no workspace is selected: run 'railgrid use' to see yours and pick one")
	}
	return w.At(clustersSegment + w.Cluster), nil
}

// signIn writes the session's entries: the workspace context, made current,
// with how to sign in. What kubectl was pointed into before is forgotten: it
// belonged to the session this one replaces.
func (s *Session) signIn(cluster *clientcmdapi.Cluster, user *clientcmdapi.AuthInfo) error {
	raw, err := s.load()
	if err != nil {
		return err
	}
	raw.Clusters[WorkspaceContext] = cluster
	raw.AuthInfos[WorkspaceContext] = user
	raw.Contexts[WorkspaceContext] = &clientcmdapi.Context{Cluster: WorkspaceContext, AuthInfo: WorkspaceContext}
	delete(raw.Clusters, TargetContext)
	delete(raw.Contexts, TargetContext)
	raw.CurrentContext = WorkspaceContext
	return s.save(raw)
}

// UseWorkspace moves the session to another workspace and points kubectl at
// it.
func (s *Session) UseWorkspace(cluster string) error {
	raw, err := s.load()
	if err != nil {
		return err
	}
	entry := raw.Clusters[WorkspaceContext]
	if entry == nil {
		return ErrNotLoggedIn
	}
	base, _ := splitServer(entry.Server)
	entry.Server = base + clustersSegment + cluster
	// What kubectl was pointed into was inside the workspace being left.
	delete(raw.Clusters, TargetContext)
	delete(raw.Contexts, TargetContext)
	raw.CurrentContext = WorkspaceContext
	return s.save(raw)
}

// UseTarget points kubectl into something inside the session's workspace: a
// Kubernetes API served at subPath below the workspace's cluster. The
// workspace context stays as it is.
func (s *Session) UseTarget(subPath string) error {
	raw, err := s.load()
	if err != nil {
		return err
	}
	workspace := raw.Clusters[WorkspaceContext]
	if workspace == nil {
		return ErrNotLoggedIn
	}
	if _, cluster := splitServer(workspace.Server); cluster == "" {
		return errors.New("no workspace is selected: run 'railgrid use' to see yours and pick one")
	}
	target := workspace.DeepCopy()
	target.Server = strings.TrimRight(workspace.Server, "/") + "/" + strings.Trim(subPath, "/")
	raw.Clusters[TargetContext] = target
	raw.Contexts[TargetContext] = &clientcmdapi.Context{Cluster: TargetContext, AuthInfo: WorkspaceContext}
	raw.CurrentContext = TargetContext
	return s.save(raw)
}

// UseWorkspaceContext points kubectl back at the session's workspace.
func (s *Session) UseWorkspaceContext() error {
	raw, err := s.load()
	if err != nil {
		return err
	}
	if raw.Contexts[WorkspaceContext] == nil {
		return ErrNotLoggedIn
	}
	raw.CurrentContext = WorkspaceContext
	return s.save(raw)
}

// kubeconfigFile names the file changes are written to, for messages.
func (s *Session) kubeconfigFile() string {
	if s.Kubeconfig != "" {
		return s.Kubeconfig
	}
	if file := s.rules().GetDefaultFilename(); file != "" {
		return file
	}
	return os.Getenv("KUBECONFIG")
}
