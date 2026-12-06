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
	"errors"
	"fmt"
	"net/url"
	"strings"

	"k8s.io/apiserver/pkg/authentication/user"
	"k8s.io/client-go/rest"
)

// CallerConfig is a client configuration for the workspace cluster in which
// every request is made as caller: the add-on asks kcp, as itself, to be
// taken for them. Nothing of the caller's is held to do it with; kcp names
// who a forwarded request is from and hands on no token.
//
// base is the add-on's own configuration, the one its kubeconfig gives. The
// hub lets a bound add-on's server impersonate in the workspace that bound
// it and nowhere else, and kcp keeps what is done there inside that
// workspace: the result is the caller's reach in it, never more.
//
// The caller's extra attributes are not passed on. kcp scopes an impersonated
// identity to the workspace by itself, and lets nobody assert the rest.
func CallerConfig(base *rest.Config, cluster string, caller user.Info) (*rest.Config, error) {
	if !IsClusterID(cluster) {
		return nil, fmt.Errorf("%q is not a kcp logical-cluster ID", cluster)
	}
	if caller == nil || caller.GetName() == "" || caller.GetName() == user.Anonymous {
		return nil, errors.New("no caller to act on behalf of")
	}
	u, err := url.Parse(base.Host)
	if err != nil {
		return nil, fmt.Errorf("the add-on's kcp address %q: %w", base.Host, err)
	}
	// The add-on's kubeconfig addresses its own workspace; this one
	// addresses the caller's.
	if i := strings.Index(u.Path, "/clusters/"); i >= 0 {
		u.Path = u.Path[:i]
	}
	cfg := rest.CopyConfig(base)
	cfg.Host = strings.TrimRight(u.String(), "/") + "/clusters/" + cluster
	cfg.Impersonate = rest.ImpersonationConfig{UserName: caller.GetName(), Groups: caller.GetGroups()}
	return cfg, nil
}
