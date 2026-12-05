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

import (
	"net/http"
	"testing"

	"k8s.io/apimachinery/pkg/util/sets"
	apirequest "k8s.io/apiserver/pkg/endpoints/request"
	genericapiserver "k8s.io/apiserver/pkg/server"
	genericfilters "k8s.io/apiserver/pkg/server/filters"
	"k8s.io/kubernetes/pkg/controlplane/apiserver/miniaggregator"

	"github.com/kcp-dev/kcp/pkg/server"
)

// An add-on's verb is long-running on both of kcp's handler chains: the
// front door's, and the virtual workspace's an add-on calls another
// add-on's verb through. The latter cut a sandbox command at a minute.
func TestExemptForwardedVerbs(t *testing.T) {
	stock := genericfilters.BasicLongRunningRequestCheck(sets.NewString("watch"), sets.NewString())
	c := &server.Config{
		MiniAggregator:  &miniaggregator.MiniAggregatorConfig{GenericConfig: genericapiserver.Config{LongRunningFunc: stock}},
		OptionalVirtual: &server.VirtualConfig{Generic: &genericapiserver.RecommendedConfig{Config: genericapiserver.Config{LongRunningFunc: stock}}},
	}
	exemptForwardedVerbs(c)

	exec := &apirequest.RequestInfo{IsResourceRequest: true, Verb: "create", APIGroup: "infrastructure.railgrid.ai",
		APIVersion: "v1alpha1", Resource: "instances", Name: "shop-dev", Subresource: "exec"}
	get := &apirequest.RequestInfo{IsResourceRequest: true, Verb: "get", APIGroup: "infrastructure.railgrid.ai",
		APIVersion: "v1alpha1", Resource: "instances", Name: "shop-dev"}
	watch := &apirequest.RequestInfo{IsResourceRequest: true, Verb: "watch", Resource: "configmaps"}
	r, _ := http.NewRequest(http.MethodPost, "https://kcp.example/", nil)
	for name, check := range map[string]apirequest.LongRunningRequestCheck{
		"front door":        c.MiniAggregator.GenericConfig.LongRunningFunc,
		"virtual workspace": c.OptionalVirtual.Generic.LongRunningFunc,
	} {
		if !check(r, exec) {
			t.Errorf("%s: an add-on's verb has kcp's deadline", name)
		}
		if check(r, get) {
			t.Errorf("%s: a plain get lost kcp's deadline", name)
		}
		if !check(r, watch) {
			t.Errorf("%s: a watch is no longer long-running", name)
		}
	}

	// A config without a virtual-workspace server is left as it is.
	exemptForwardedVerbs(&server.Config{MiniAggregator: &miniaggregator.MiniAggregatorConfig{}})
	exemptForwardedVerbs(nil)
}
