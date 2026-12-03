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

package kcp

import "testing"

func TestClusterURL(t *testing.T) {
	tests := []struct {
		name    string
		base    string
		cluster string
		want    string
	}{
		{
			name:    "plain base",
			base:    "https://kcp:6443",
			cluster: "abc123",
			want:    "https://kcp:6443/clusters/abc123",
		},
		{
			name:    "base with trailing slash",
			base:    "https://kcp:6443/",
			cluster: "abc123",
			want:    "https://kcp:6443/clusters/abc123",
		},
		{
			name:    "base already has /clusters/ — replaced",
			base:    "https://kcp:6443/clusters/old",
			cluster: "new",
			want:    "https://kcp:6443/clusters/new",
		},
		{
			name:    "kcp colon-path cluster",
			base:    "https://kcp:6443",
			cluster: "root:railgrid:user-default",
			want:    "https://kcp:6443/clusters/root:railgrid:user-default",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := clusterURL(tt.base, tt.cluster)
			if got != tt.want {
				t.Errorf("clusterURL(%q, %q) = %q, want %q", tt.base, tt.cluster, got, tt.want)
			}
		})
	}
}
