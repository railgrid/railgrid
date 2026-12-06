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
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	agentsv1alpha1 "github.com/railgrid/railgrid/pkg/addons/agents/apis/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/agents/channels"
	"github.com/railgrid/railgrid/pkg/addons/agents/internal/fakes"
	"github.com/railgrid/railgrid/pkg/addons/agents/internal/inboundtoken"
	"github.com/railgrid/railgrid/pkg/addons/agents/runs"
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
	h, c, s := listener(wh, trig, agent)

	if w := post(h, inboundtoken.WebhooksPath+fakes.Cluster+"/github/wrong", nil, "{}"); w.Code != http.StatusForbidden {
		t.Errorf("a wrong token: %d", w.Code)
	}
	channelToken := inboundtoken.Token(key, inboundtoken.Channel, fakes.Cluster, "github")
	if w := post(h, inboundtoken.WebhooksPath+fakes.Cluster+"/github/"+channelToken, nil, "{}"); w.Code != http.StatusForbidden {
		t.Errorf("a channel's token on a webhook: %d", w.Code)
	}
	w := post(h, pathOf(inboundtoken.Webhook, "github"), map[string]string{"X-GitHub-Event": "push", "X-GitHub-Delivery": "d1"}, `{"ref":"main"}`)
	if w.Code != http.StatusAccepted || !strings.Contains(w.Body.String(), `"status":"pending"`) {
		t.Fatalf("a delivery: %d %s", w.Code, w.Body)
	}
	// The one write is the pending record; the Webhook reconciler fans it out.
	pending, _ := s.PendingWebhookDeliveries(context.Background(), fakes.Cluster, "wh-uid", 0)
	if len(pending) != 1 || pending[0].DeliveryID != "d1" || pending[0].Body != `{"ref":"main"}` || pending[0].EventType != "push" {
		t.Errorf("pending = %+v", pending)
	}
	var runs agentsv1alpha1.RunList
	_ = c.List(context.Background(), &runs)
	if len(runs.Items) != 0 {
		t.Errorf("the listener created %d runs; the fan-out is the reconciler's", len(runs.Items))
	}
}

func TestADeletingWebhookTakesNothing(t *testing.T) {
	now := metav1.Now()
	wh := &agentsv1alpha1.Webhook{ObjectMeta: metav1.ObjectMeta{Name: "github", UID: "wh-uid", DeletionTimestamp: &now,
		Finalizers: []string{agentsv1alpha1.WebhookDeliveriesFinalizer}}}
	h, _, s := listener(wh)
	if w := post(h, pathOf(inboundtoken.Webhook, "github"), map[string]string{"X-GitHub-Event": "push"}, `{}`); w.Code != http.StatusGone {
		t.Errorf("a delivery to a webhook being deleted: %d %s", w.Code, w.Body)
	}
	if pending, _ := s.PendingWebhookDeliveries(context.Background(), fakes.Cluster, "wh-uid", 0); len(pending) != 0 {
		t.Errorf("recorded %d deliveries for a webhook being deleted", len(pending))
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

// A message whose Run could not be created is answered 503 and, sent again,
// becomes its Run: nothing marks it seen before the Run exists.
func TestATelegramMessageWhoseRunFailedIsTakenOnRedelivery(t *testing.T) {
	ch := &agentsv1alpha1.Channel{ObjectMeta: metav1.ObjectMeta{Name: "tg", UID: "ch-uid"},
		Spec: agentsv1alpha1.ChannelSpec{Type: agentsv1alpha1.ChannelTelegram, Target: "42"}}
	agent := &agentsv1alpha1.Agent{ObjectMeta: metav1.ObjectMeta{Name: "helper", UID: "a-uid"},
		Spec: agentsv1alpha1.AgentSpec{Channels: []agentsv1alpha1.AgentChannel{{Name: "primary", ChannelRef: agentsv1alpha1.LocalObjectReference{Name: "tg"}}}}}
	failing := true
	c := interceptor.NewClient(fakes.Client(ch, agent), interceptor.Funcs{
		Create: func(ctx context.Context, cl client.WithWatch, obj client.Object, opts ...client.CreateOption) error {
			if _, ok := obj.(*agentsv1alpha1.Run); ok && failing {
				return errors.New("kcp is away")
			}
			return cl.Create(ctx, obj, opts...)
		},
	})
	h := Handler(Options{Clusters: fakes.Manager{C: c}, Store: memory.New(), Key: key})
	secret := map[string]string{"X-Telegram-Bot-Api-Secret-Token": inboundtoken.Token(key, inboundtoken.TelegramSecret, fakes.Cluster, "tg")}
	update := `{"update_id":7,"message":{"text":"hello","chat":{"id":42},"from":{"is_bot":false}}}`

	if w := post(h, pathOf(inboundtoken.Channel, "tg"), secret, update); w.Code != http.StatusServiceUnavailable {
		t.Fatalf("a message with no Run: %d, want 503 so Telegram sends it again", w.Code)
	}
	failing = false
	for range 2 {
		if w := post(h, pathOf(inboundtoken.Channel, "tg"), secret, update); w.Code != http.StatusOK {
			t.Fatalf("the redelivery: %d %s", w.Code, w.Body)
		}
	}
	var runs agentsv1alpha1.RunList
	_ = c.List(context.Background(), &runs)
	if len(runs.Items) != 1 {
		t.Fatalf("%d runs, want the one the redelivery made", len(runs.Items))
	}
}

// A message whose Run of the name is being deleted made no Run: it answers
// 503 so the chat service sends it again, not 200 that drops it.
func TestAMessageWhoseRunIsTerminatingIsRedelivered(t *testing.T) {
	ch := &agentsv1alpha1.Channel{ObjectMeta: metav1.ObjectMeta{Name: "tg", UID: "ch-uid"},
		Spec: agentsv1alpha1.ChannelSpec{Type: agentsv1alpha1.ChannelTelegram, Target: "42"}}
	agent := &agentsv1alpha1.Agent{ObjectMeta: metav1.ObjectMeta{Name: "helper", UID: "a-uid"},
		Spec: agentsv1alpha1.AgentSpec{Channels: []agentsv1alpha1.AgentChannel{{Name: "primary", ChannelRef: agentsv1alpha1.LocalObjectReference{Name: "tg"}}}}}
	c := fakes.Client(ch, agent)
	ctx := context.Background()
	dying := &agentsv1alpha1.Run{ObjectMeta: metav1.ObjectMeta{Name: runs.Name("helper", "channel/ch-uid/7"), Finalizers: []string{agentsv1alpha1.RunFinalizer}},
		Spec: agentsv1alpha1.RunSpec{AgentRef: "helper"}}
	if err := c.Create(ctx, dying); err != nil {
		t.Fatal(err)
	}
	if err := c.Delete(ctx, dying); err != nil {
		t.Fatal(err)
	}
	h := Handler(Options{Clusters: fakes.Manager{C: c}, Store: memory.New(), Key: key})
	secret := map[string]string{"X-Telegram-Bot-Api-Secret-Token": inboundtoken.Token(key, inboundtoken.TelegramSecret, fakes.Cluster, "tg")}
	update := `{"update_id":7,"message":{"message_id":7,"text":"hello","chat":{"id":42},"from":{"is_bot":false}}}`
	if w := post(h, pathOf(inboundtoken.Channel, "tg"), secret, update); w.Code != http.StatusServiceUnavailable {
		t.Errorf("a message whose Run is terminating: %d, want 503", w.Code)
	}
}
