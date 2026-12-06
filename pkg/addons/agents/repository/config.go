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

package repository

import (
	"net/url"
	"strings"

	"k8s.io/client-go/rest"
)

// WorkspaceConfigs addresses a workspace of the kcp kcp names as whoever a
// bearer is: kcp's address and how to trust it, and none of kcp's
// credential.
func WorkspaceConfigs(kcp *rest.Config) (func(cluster, bearer string) *rest.Config, error) {
	anonymous := rest.AnonymousClientConfig(kcp)
	base, err := url.Parse(anonymous.Host)
	if err != nil {
		return nil, err
	}
	// The add-on's kubeconfig addresses its own workspace.
	if i := strings.Index(base.Path, "/clusters/"); i >= 0 {
		base.Path = base.Path[:i]
	}
	base.Path = strings.TrimSuffix(base.Path, "/")
	return func(cluster, bearer string) *rest.Config {
		cfg := rest.CopyConfig(anonymous)
		u := *base
		u.Path = base.Path + "/clusters/" + cluster
		cfg.Host, cfg.APIPath, cfg.BearerToken = u.String(), "", bearer
		return cfg
	}, nil
}
