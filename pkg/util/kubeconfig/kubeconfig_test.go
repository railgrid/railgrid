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

package kubeconfig

import (
	"strings"
	"testing"

	"k8s.io/client-go/tools/clientcmd"
)

func TestWriteToken(t *testing.T) {
	data, err := Options{ExternalURL: "https://kcp.example.com/"}.Write("team", "abc123", "s3cret")
	if err != nil {
		t.Fatal(err)
	}
	config, err := clientcmd.Load(data)
	if err != nil {
		t.Fatal(err)
	}
	if config.CurrentContext != "team" || config.Contexts["team"].Cluster != "team" || config.Contexts["team"].AuthInfo != "team" {
		t.Errorf("context: %+v", config.Contexts["team"])
	}
	if got := config.Clusters["team"]; got.Server != "https://kcp.example.com/clusters/abc123" || got.InsecureSkipTLSVerify {
		t.Errorf("cluster: %+v", got)
	}
	if got := config.AuthInfos["team"]; got.Token != "s3cret" || got.Exec != nil {
		t.Errorf("user: %+v", got)
	}
}

func TestWriteOIDC(t *testing.T) {
	data, err := Options{
		ExternalURL:   "https://kcp.example.com",
		DevMode:       true,
		OIDCIssuerURL: "https://idp.example.com",
		OIDCClientID:  "railgrid",
		OIDCScopes:    []string{"openid", "email", "offline_access"},
	}.Write("team", "", "ignored")
	if err != nil {
		t.Fatal(err)
	}
	config, err := clientcmd.Load(data)
	if err != nil {
		t.Fatal(err)
	}
	if got := config.Clusters["team"]; got.Server != "https://kcp.example.com" || !got.InsecureSkipTLSVerify {
		t.Errorf("cluster: %+v", got)
	}
	user := config.AuthInfos["team"]
	if user.Token != "" || user.Exec == nil {
		t.Fatalf("user: %+v", user)
	}
	want := "oidc-login get-token --oidc-issuer-url=https://idp.example.com --oidc-client-id=railgrid --oidc-extra-scope=email --oidc-extra-scope=offline_access --insecure-skip-tls-verify"
	if got := strings.Join(user.Exec.Args, " "); user.Exec.Command != "kubectl" || user.Exec.APIVersion != "client.authentication.k8s.io/v1beta1" || got != want {
		t.Errorf("exec: %s %s", user.Exec.Command, got)
	}
}
