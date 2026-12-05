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

package inbound

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	agentsv1alpha1 "github.com/railgrid/railgrid/pkg/addons/agents/apis/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/agents/channels"
	"github.com/railgrid/railgrid/pkg/addons/agents/internal/fakes"
	"github.com/railgrid/railgrid/pkg/addons/agents/internal/inboundtoken"
	"github.com/railgrid/railgrid/pkg/addons/agents/store/memory"
)

var key = []byte("test-key")

func listener(objects ...client.Object) (http.Handler, client.Client, *memory.Store) {
	c := fakes.Client(objects...)
	s := memory.New()
	return Handler(Options{Clusters: fakes.Manager{C: c}, Store: s, Key: key}), c, s
}

func post(h http.Handler, path string, headers map[string]string, body string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
	for k, v := range headers {
		r.Header.Set(k, v)
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w
}

func pathOf(purpose, name string) string {
	url := inboundtoken.URL("https://x", key, purpose, fakes.Cluster, name)
	return strings.TrimPrefix(url, "https://x")
}

func TestWebhookDeliveryNeedsItsToken(t *testing.T) {
	wh := &agentsv1alpha1.Webhook{ObjectMeta: metav1.ObjectMeta{Name: "github", UID: "wh-uid"}, Spec: agentsv1alpha1.WebhookSpec{Source: "github"},
		Status: agentsv1alpha1.WebhookStatus{Routes: []agentsv1alpha1.WebhookRoute{{Name: "reviews"}}}}
	trig := &agentsv1alpha1.Trigger{ObjectMeta: metav1.ObjectMeta{Name: "reviews", UID: "t-uid"},
		Spec: agentsv1alpha1.TriggerSpec{AgentRef: "helper", WebhookRef: "github", Task: "review"}}
	agent := &agentsv1alpha1.Agent{ObjectMeta: metav1.ObjectMeta{Name: "helper", UID: "a-uid"}}
	h, c, _ := listener(wh, trig, agent)

	if w := post(h, inboundtoken.WebhooksPath+fakes.Cluster+"/github/wrong", nil, "{}"); w.Code != http.StatusForbidden {
		t.Errorf("a wrong token: %d", w.Code)
	}
	channelToken := inboundtoken.Token(key, inboundtoken.Channel, fakes.Cluster, "github")
	if w := post(h, inboundtoken.WebhooksPath+fakes.Cluster+"/github/"+channelToken, nil, "{}"); w.Code != http.StatusForbidden {
		t.Errorf("a channel's token on a webhook: %d", w.Code)
	}
	w := post(h, pathOf(inboundtoken.Webhook, "github"), map[string]string{"X-GitHub-Event": "push", "X-GitHub-Delivery": "d1"}, `{"ref":"main"}`)
	if w.Code != http.StatusAccepted || !strings.Contains(w.Body.String(), `"status":"fired"`) {
		t.Fatalf("a delivery: %d %s", w.Code, w.Body)
	}
	var runs agentsv1alpha1.RunList
	_ = c.List(context.Background(), &runs)
	if len(runs.Items) != 1 || runs.Items[0].Spec.Trigger != agentsv1alpha1.RunTriggerEvent {
		t.Errorf("runs = %+v", runs.Items)
	}
}

func TestATelegramMessageBecomesARunOnce(t *testing.T) {
	ch := &agentsv1alpha1.Channel{ObjectMeta: metav1.ObjectMeta{Name: "tg", UID: "ch-uid"},
		Spec: agentsv1alpha1.ChannelSpec{Type: agentsv1alpha1.ChannelTelegram, Target: "42"}}
	agent := &agentsv1alpha1.Agent{ObjectMeta: metav1.ObjectMeta{Name: "helper", UID: "a-uid"},
		Spec: agentsv1alpha1.AgentSpec{Channels: []agentsv1alpha1.AgentChannel{{Name: "primary", ChannelRef: agentsv1alpha1.LocalObjectReference{Name: "tg"}}}}}
	h, c, s := listener(ch, agent)
	secret := map[string]string{"X-Telegram-Bot-Api-Secret-Token": inboundtoken.Token(key, inboundtoken.TelegramSecret, fakes.Cluster, "tg")}
	update := `{"update_id":7,"message":{"text":"hello","chat":{"id":42},"from":{"is_bot":false}}}`

	if w := post(h, pathOf(inboundtoken.Channel, "tg"), map[string]string{"X-Telegram-Bot-Api-Secret-Token": "nope"}, update); w.Code != http.StatusUnauthorized {
		t.Errorf("a wrong secret token: %d", w.Code)
	}
	for range 2 { // Telegram redelivers
		if w := post(h, pathOf(inboundtoken.Channel, "tg"), secret, update); w.Code != http.StatusOK {
			t.Fatalf("an update: %d %s", w.Code, w.Body)
		}
	}
	other := `{"update_id":8,"message":{"text":"hi","chat":{"id":99},"from":{"is_bot":false}}}`
	post(h, pathOf(inboundtoken.Channel, "tg"), secret, other)

	var runs agentsv1alpha1.RunList
	_ = c.List(context.Background(), &runs)
	if len(runs.Items) != 1 {
		t.Fatalf("%d runs, want one for the one message from the channel's chat", len(runs.Items))
	}
	run := runs.Items[0]
	if d := run.Spec.Delivery; run.Spec.Trigger != agentsv1alpha1.RunTriggerChannel || d == nil || d.Kind != agentsv1alpha1.DeliveryChannel || d.ReplyTarget != "42" || d.SourceName != "tg" {
		t.Errorf("run spec = %+v", run.Spec)
	}
	if input, _, _ := s.GetRunInput(context.Background(), fakes.Cluster, run.Name); input != "hello" {
		t.Errorf("input = %q", input)
	}
}

func TestATelegramCommandIsAnsweredInTheChat(t *testing.T) {
	var sent []string
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		sent = append(sent, r.URL.Path+" "+string(body))
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	defer api.Close()
	defer func(old string) { channels.TelegramAPI = old }(channels.TelegramAPI)
	channels.TelegramAPI = api.URL

	ch := &agentsv1alpha1.Channel{ObjectMeta: metav1.ObjectMeta{Name: "tg", UID: "ch-uid"},
		Spec: agentsv1alpha1.ChannelSpec{Type: agentsv1alpha1.ChannelTelegram, Target: "42", SecretRef: &agentsv1alpha1.LocalObjectReference{Name: "tg"}}}
	secret := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: "tg", Namespace: agentsv1alpha1.SecretNamespace},
		Data: map[string][]byte{agentsv1alpha1.SecretKeyToken: []byte("bot")}}
	agent := &agentsv1alpha1.Agent{ObjectMeta: metav1.ObjectMeta{Name: "helper", UID: "a-uid"},
		Spec: agentsv1alpha1.AgentSpec{Channels: []agentsv1alpha1.AgentChannel{{Name: "primary", ChannelRef: agentsv1alpha1.LocalObjectReference{Name: "tg"}}}}}
	h, c, _ := listener(ch, secret, agent)
	headers := map[string]string{"X-Telegram-Bot-Api-Secret-Token": inboundtoken.Token(key, inboundtoken.TelegramSecret, fakes.Cluster, "tg")}
	if w := post(h, pathOf(inboundtoken.Channel, "tg"), headers, `{"update_id":9,"message":{"text":"/help","chat":{"id":42},"from":{"is_bot":false}}}`); w.Code != http.StatusOK {
		t.Fatalf("a command: %d %s", w.Code, w.Body)
	}
	if len(sent) != 1 || !strings.HasPrefix(sent[0], "/botbot/sendMessage") || !strings.Contains(sent[0], "Commands:") {
		t.Errorf("sent %q", sent)
	}
	var runs agentsv1alpha1.RunList
	_ = c.List(context.Background(), &runs)
	if len(runs.Items) != 0 {
		t.Errorf("a command made %d runs", len(runs.Items))
	}
}
