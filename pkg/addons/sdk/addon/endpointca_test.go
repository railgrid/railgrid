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

package addon

import (
	"os"
	"path/filepath"
	"testing"

	extensionsv1alpha1 "github.com/railgrid/railgrid/apis/extensions/v1alpha1"
	"github.com/railgrid/railgrid/pkg/util/kubeconfig"
)

func TestEndpointCA(t *testing.T) {
	ca := []byte("-----BEGIN CERTIFICATE-----\nshards\n-----END CERTIFICATE-----\n")
	dir := t.TempDir()
	write := func(name string, o kubeconfig.Options) string {
		data, err := o.Write("addon", "abc123", "token")
		if err != nil {
			t.Fatal(err)
		}
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, data, 0o600); err != nil {
			t.Fatal(err)
		}
		return path
	}

	t.Setenv(EnvKubeconfig, write("with", kubeconfig.Options{
		ExternalURL: "https://api.example.com", ShardsCluster: extensionsv1alpha1.ServerKubeconfigShardsCluster, ShardsCAData: ca,
	}))
	got, err := endpointCA()
	if err != nil || string(got) != string(ca) {
		t.Errorf("endpointCA() = %q, %v; want the shards CA", got, err)
	}
	// The add-on's own config is unchanged by the extra cluster, and carries
	// the SDK's raised per-client rate-limit defaults.
	config, err := loadConfig()
	if err != nil || config.Host != "https://api.example.com/clusters/abc123" || len(config.CAData) != 0 {
		t.Errorf("loadConfig() = %+v, %v", config, err)
	}
	if config.QPS != defaultClientQPS || config.Burst != defaultClientBurst || config.RateLimiter != nil {
		t.Errorf("loadConfig() rate limits = (QPS=%v, Burst=%v, RateLimiter=%v); want (%v, %v, nil)", config.QPS, config.Burst, config.RateLimiter, defaultClientQPS, defaultClientBurst)
	}

	t.Setenv(EnvKubeconfig, write("without", kubeconfig.Options{ExternalURL: "https://api.example.com"}))
	if got, err := endpointCA(); err != nil || got != nil {
		t.Errorf("endpointCA() without the cluster = %q, %v; want nil", got, err)
	}

	t.Setenv(EnvKubeconfig, "")
	t.Setenv("KUBECONFIG", "")
	if got, err := endpointCA(); err != nil || got != nil {
		t.Errorf("endpointCA() without a kubeconfig = %q, %v; want nil", got, err)
	}
}
