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

package agents

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	agentsv1alpha1 "github.com/railgrid/railgrid/pkg/addons/agents/apis/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/agents/channels"
)

// enable-inbound persists the intent (spec.receive) and calls nobody: the
// Channel reconciler registers the webhook.
func TestEnableInboundOnlyAsks(t *testing.T) {
	called := 0
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		called++
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	defer api.Close()
	previous := channels.TelegramAPI
	channels.TelegramAPI = api.URL
	defer func() { channels.TelegramAPI = previous }()

	ch := &agentsv1alpha1.Channel{ObjectMeta: metav1.ObjectMeta{Name: "tg"},
		Spec: agentsv1alpha1.ChannelSpec{Type: agentsv1alpha1.ChannelTelegram, Target: "42", SecretRef: &agentsv1alpha1.LocalObjectReference{Name: "tg"}}}
	secret := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: "tg", Namespace: agentsv1alpha1.SecretNamespace},
		Data: map[string][]byte{agentsv1alpha1.SecretKeyToken: []byte("bot")}}
	f := newFixture(ch, secret)
	f.server.opts.PublicURL, f.server.opts.Key = "https://agents.example", []byte("k")
	w := f.call(t, http.MethodPost, "channels", "tg", "enable-inbound", "", `{}`)
	var out enableInboundResponse
	_ = json.Unmarshal(w.Body.Bytes(), &out)
	if w.Code != http.StatusOK || out.WebhookURL == "" || out.Registered || out.Note == "" {
		t.Fatalf("enable-inbound: %d %s", w.Code, w.Body)
	}
	var got agentsv1alpha1.Channel
	_ = f.client.Get(context.Background(), client.ObjectKey{Name: "tg"}, &got)
	if !got.Spec.Receive || got.Status.InboundRegistered != "" {
		t.Errorf("channel = %+v / %+v; want spec.receive and nothing registered", got.Spec, got.Status)
	}
	if called != 0 {
		t.Errorf("the verb called Telegram %d times", called)
	}
}
