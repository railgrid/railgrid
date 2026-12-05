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

package channel

import (
	"context"
	"errors"
	"testing"

	corev1 "k8s.io/api/core/v1"
	apimeta "k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"
	"sigs.k8s.io/multicluster-runtime/pkg/multicluster"
	mcreconcile "sigs.k8s.io/multicluster-runtime/pkg/reconcile"

	agentsv1alpha1 "github.com/railgrid/railgrid/pkg/addons/agents/apis/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/agents/internal/fakes"
)

type fakeGateway struct {
	open map[string]string
	err  error
}

func (f *fakeGateway) Ensure(_ context.Context, _ client.Client, cluster, name, token string) error {
	if f.err != nil {
		return f.err
	}
	f.open[cluster+"/"+name] = token
	return nil
}

func (f *fakeGateway) Remove(cluster, name string) { delete(f.open, cluster+"/"+name) }

func TestDiscordGateway(t *testing.T) {
	ch := &agentsv1alpha1.Channel{ObjectMeta: metav1.ObjectMeta{Name: "dc", Generation: 1},
		Spec: agentsv1alpha1.ChannelSpec{Type: agentsv1alpha1.ChannelDiscord, Target: "general", SecretRef: &agentsv1alpha1.LocalObjectReference{Name: "dc"}}}
	secret := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: "dc", Namespace: agentsv1alpha1.SecretNamespace},
		Data: map[string][]byte{agentsv1alpha1.SecretKeyToken: []byte("bot-token")}}
	c := fakes.Client(ch, secret)
	gw := &fakeGateway{open: map[string]string{}}
	r := &Reconciler{Manager: fakes.Manager{C: c}, Gateway: gw}
	ctx := context.Background()
	req := mcreconcile.Request{ClusterName: multicluster.ClusterName(fakes.Cluster), Request: reconcile.Request{NamespacedName: types.NamespacedName{Name: "dc"}}}
	condition := func() *metav1.Condition {
		var got agentsv1alpha1.Channel
		_ = c.Get(ctx, types.NamespacedName{Name: "dc"}, &got)
		return apimeta.FindStatusCondition(got.Status.Conditions, agentsv1alpha1.ConditionGatewayConnected)
	}

	// Nobody talks on it: no connection.
	if _, err := r.Reconcile(ctx, req); err != nil {
		t.Fatal(err)
	}
	if len(gw.open) != 0 || condition() != nil {
		t.Fatalf("a channel no agent talks on is connected: %v %v", gw.open, condition())
	}

	agent := &agentsv1alpha1.Agent{ObjectMeta: metav1.ObjectMeta{Name: "helper"},
		Spec: agentsv1alpha1.AgentSpec{Channels: []agentsv1alpha1.AgentChannel{{Name: "primary", ChannelRef: agentsv1alpha1.LocalObjectReference{Name: "dc"}}}}}
	if err := c.Create(ctx, agent); err != nil {
		t.Fatal(err)
	}
	if _, err := r.Reconcile(ctx, req); err != nil {
		t.Fatal(err)
	}
	if gw.open[fakes.Cluster+"/dc"] != "bot-token" {
		t.Fatalf("open = %v", gw.open)
	}
	if cond := condition(); cond == nil || cond.Status != metav1.ConditionTrue {
		t.Errorf("GatewayConnected = %+v", cond)
	}

	gw.err = errors.New("4014: disallowed intents")
	if _, err := r.Reconcile(ctx, req); err == nil {
		t.Errorf("a refused connection is not retried")
	}
	if cond := condition(); cond == nil || cond.Status != metav1.ConditionFalse || cond.Reason != agentsv1alpha1.ReasonGatewayFailed {
		t.Errorf("GatewayConnected = %+v", cond)
	}
	if len(gw.open) != 0 {
		t.Errorf("a refused connection stays open")
	}

	gw.err = nil
	_, _ = r.Reconcile(ctx, req)
	if err := c.Delete(ctx, ch); err != nil {
		t.Fatal(err)
	}
	if _, err := r.Reconcile(ctx, req); err != nil {
		t.Fatal(err)
	}
	if len(gw.open) != 0 {
		t.Errorf("a deleted channel stays connected")
	}
}
