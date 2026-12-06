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
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	apimeta "k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"
	"sigs.k8s.io/multicluster-runtime/pkg/multicluster"
	mcreconcile "sigs.k8s.io/multicluster-runtime/pkg/reconcile"

	agentsv1alpha1 "github.com/railgrid/railgrid/pkg/addons/agents/apis/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/agents/channels"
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

	// The first reconcile only adds the finalizer.
	if _, err := r.Reconcile(ctx, req); err != nil {
		t.Fatal(err)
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

// telegram is a fake Bot API: it records each call as "<token> <method>".
type telegram struct {
	mu     sync.Mutex
	calls  []string
	status int
}

func (f *telegram) start(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.ReadAll(r.Body)
		token, method, _ := strings.Cut(strings.TrimPrefix(r.URL.Path, "/bot"), "/")
		f.mu.Lock()
		f.calls = append(f.calls, token+" "+method)
		status := f.status
		f.mu.Unlock()
		if status != 0 {
			w.WriteHeader(status)
			_, _ = w.Write([]byte(`{"ok":false,"description":"nope"}`))
			return
		}
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	t.Cleanup(srv.Close)
	previous := channels.TelegramAPI
	channels.TelegramAPI = srv.URL
	t.Cleanup(func() { channels.TelegramAPI = previous })
}

func (f *telegram) took() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := f.calls
	f.calls = nil
	return out
}

type fakeSessions struct{ purged, marks []string }

func (f *fakeSessions) DeleteChannelSessions(_ context.Context, cluster, channel string) error {
	f.purged = append(f.purged, cluster+"/"+channel)
	return nil
}

func (f *fakeSessions) DeleteCommandMarks(_ context.Context, cluster, uid string) error {
	f.marks = append(f.marks, cluster+"/"+uid)
	return nil
}

func telegramChannel(receive bool) (*agentsv1alpha1.Channel, *corev1.Secret) {
	ch := &agentsv1alpha1.Channel{ObjectMeta: metav1.ObjectMeta{Name: "tg", UID: "ch-uid", Generation: 1},
		Spec: agentsv1alpha1.ChannelSpec{Type: agentsv1alpha1.ChannelTelegram, Target: "42", Receive: receive,
			SecretRef: &agentsv1alpha1.LocalObjectReference{Name: "tg"}}}
	secret := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: "tg", Namespace: agentsv1alpha1.SecretNamespace},
		Data: map[string][]byte{agentsv1alpha1.SecretKeyToken: []byte("bot-1")}}
	return ch, secret
}

func channelRequest(name string) mcreconcile.Request {
	return mcreconcile.Request{ClusterName: multicluster.ClusterName(fakes.Cluster), Request: reconcile.Request{NamespacedName: types.NamespacedName{Name: name}}}
}

func get(t *testing.T, c client.Client, name string) *agentsv1alpha1.Channel {
	t.Helper()
	var ch agentsv1alpha1.Channel
	if err := c.Get(context.Background(), types.NamespacedName{Name: name}, &ch); err != nil {
		t.Fatal(err)
	}
	return &ch
}

// The finalizer is persisted before anything is registered.
func TestFinalizerComesFirst(t *testing.T) {
	api := &telegram{}
	api.start(t)
	ch, secret := telegramChannel(true)
	c := fakes.Client(ch, secret)
	r := &Reconciler{Manager: fakes.Manager{C: c}, PublicURL: "https://agents.example", Key: []byte("k")}
	if _, err := r.Reconcile(context.Background(), channelRequest("tg")); err != nil {
		t.Fatal(err)
	}
	got := get(t, c, "tg")
	if !controllerutil.ContainsFinalizer(got, agentsv1alpha1.ChannelFinalizer) {
		t.Fatalf("finalizers = %v", got.Finalizers)
	}
	if calls := api.took(); len(calls) != 0 || got.Status.InboundRegistered != "" {
		t.Errorf("registered before the finalizer was persisted: %v %q", calls, got.Status.InboundRegistered)
	}
}

// A telegram channel that receives is registered once, again when its bot
// token changes, unregistered when it stops receiving, and on delete; its
// chats are forgotten with it.
func TestTelegramRegistration(t *testing.T) {
	api := &telegram{}
	api.start(t)
	ch, secret := telegramChannel(true)
	ch.Finalizers = []string{agentsv1alpha1.ChannelFinalizer}
	c := fakes.Client(ch, secret)
	sessions := &fakeSessions{}
	r := &Reconciler{Manager: fakes.Manager{C: c}, PublicURL: "https://agents.example", Key: []byte("k"), Sessions: sessions}
	ctx := context.Background()
	reconcileOK := func() {
		t.Helper()
		if _, err := r.Reconcile(ctx, channelRequest("tg")); err != nil {
			t.Fatal(err)
		}
	}

	reconcileOK()
	reconcileOK()
	if calls := api.took(); len(calls) != 1 || calls[0] != "bot-1 setWebhook" {
		t.Fatalf("calls = %v, want one registration", calls)
	}
	got := get(t, c, "tg")
	first := got.Status.InboundRegistered
	if cond := apimeta.FindStatusCondition(got.Status.Conditions, agentsv1alpha1.ConditionInboundRegistered); first == "" || cond == nil || cond.Status != metav1.ConditionTrue {
		t.Fatalf("status = %q %+v", first, cond)
	}

	secret.Data[agentsv1alpha1.SecretKeyToken] = []byte("bot-2")
	if err := c.Update(ctx, secret); err != nil {
		t.Fatal(err)
	}
	reconcileOK()
	if calls := api.took(); len(calls) != 1 || calls[0] != "bot-2 setWebhook" {
		t.Fatalf("calls = %v, want the new token registered", calls)
	}
	if again := get(t, c, "tg").Status.InboundRegistered; again == first || again == "" {
		t.Errorf("fingerprint %q did not move from %q", again, first)
	}

	got = get(t, c, "tg")
	got.Spec.Receive = false
	if err := c.Update(ctx, got); err != nil {
		t.Fatal(err)
	}
	reconcileOK()
	if calls := api.took(); len(calls) != 1 || calls[0] != "bot-2 deleteWebhook" {
		t.Fatalf("calls = %v, want the webhook deleted", calls)
	}
	got = get(t, c, "tg")
	if got.Status.InboundRegistered != "" || apimeta.FindStatusCondition(got.Status.Conditions, agentsv1alpha1.ConditionInboundRegistered) != nil {
		t.Errorf("status after unregistering = %+v", got.Status)
	}

	got.Spec.Receive = true
	if err := c.Update(ctx, got); err != nil {
		t.Fatal(err)
	}
	reconcileOK()
	api.took()
	if err := c.Delete(ctx, get(t, c, "tg")); err != nil {
		t.Fatal(err)
	}
	reconcileOK()
	if calls := api.took(); len(calls) != 1 || calls[0] != "bot-2 deleteWebhook" {
		t.Errorf("calls on delete = %v", calls)
	}
	if len(sessions.purged) != 1 || sessions.purged[0] != fakes.Cluster+"/tg" || len(sessions.marks) != 1 || sessions.marks[0] != fakes.Cluster+"/ch-uid" {
		t.Errorf("purged = %v, marks %v", sessions.purged, sessions.marks)
	}
	if err := c.Get(ctx, types.NamespacedName{Name: "tg"}, &agentsv1alpha1.Channel{}); err == nil {
		t.Error("the channel outlived its finalizer")
	}
}

// A refused registration says so and is retried; a deleted channel whose
// Secret is gone has nothing it could unregister, and is let go.
func TestRegistrationFailureAndAGoneSecret(t *testing.T) {
	api := &telegram{status: http.StatusBadRequest}
	api.start(t)
	ch, secret := telegramChannel(true)
	ch.Finalizers = []string{agentsv1alpha1.ChannelFinalizer}
	c := fakes.Client(ch, secret)
	r := &Reconciler{Manager: fakes.Manager{C: c}, PublicURL: "https://agents.example", Key: []byte("k"), Sessions: &fakeSessions{}}
	ctx := context.Background()
	if _, err := r.Reconcile(ctx, channelRequest("tg")); err == nil {
		t.Error("a refused registration is not retried")
	}
	got := get(t, c, "tg")
	if cond := apimeta.FindStatusCondition(got.Status.Conditions, agentsv1alpha1.ConditionInboundRegistered); got.Status.InboundRegistered != "" || cond == nil || cond.Reason != agentsv1alpha1.ReasonRegistrationFailed {
		t.Fatalf("status = %+v", got.Status)
	}

	got.Status.InboundRegistered = "registered-earlier"
	if err := c.Status().Update(ctx, got); err != nil {
		t.Fatal(err)
	}
	if err := c.Delete(ctx, secret); err != nil {
		t.Fatal(err)
	}
	if err := c.Delete(ctx, get(t, c, "tg")); err != nil {
		t.Fatal(err)
	}
	api.took()
	if _, err := r.Reconcile(ctx, channelRequest("tg")); err != nil {
		t.Fatal(err)
	}
	if calls := api.took(); len(calls) != 0 {
		t.Errorf("calls = %v with no token to make them with", calls)
	}
	if err := c.Get(ctx, types.NamespacedName{Name: "tg"}, &agentsv1alpha1.Channel{}); err == nil {
		t.Error("a channel whose secret is gone is held")
	}
}

type fakeGrants struct {
	next    time.Time
	err     error
	revoked int
}

func (f *fakeGrants) Refresh(context.Context, client.Client, *agentsv1alpha1.Channel) (time.Time, error) {
	return f.next, f.err
}

func (f *fakeGrants) Revoke(context.Context, client.Reader, *agentsv1alpha1.Channel) error {
	f.revoked++
	return nil
}

// An OAuth grant is refreshed on its own clock, a failed refresh says so on
// CredentialResolved, and the grant is revoked on delete.
func TestOAuthGrant(t *testing.T) {
	ch := &agentsv1alpha1.Channel{ObjectMeta: metav1.ObjectMeta{Name: "team", Generation: 1, Finalizers: []string{agentsv1alpha1.ChannelFinalizer}},
		Spec: agentsv1alpha1.ChannelSpec{Type: agentsv1alpha1.ChannelSlack, Target: "C1", SecretRef: &agentsv1alpha1.LocalObjectReference{Name: "team"}}}
	secret := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: "team", Namespace: agentsv1alpha1.SecretNamespace},
		Data: map[string][]byte{agentsv1alpha1.SecretKeyToken: []byte("xoxb")}}
	c := fakes.Client(ch, secret)
	now := time.Unix(1000, 0)
	grants := &fakeGrants{next: now.Add(time.Hour)}
	r := &Reconciler{Manager: fakes.Manager{C: c}, Grants: grants, Now: func() time.Time { return now }}
	ctx := context.Background()
	res, err := r.Reconcile(ctx, channelRequest("team"))
	if err != nil || res.RequeueAfter != time.Hour {
		t.Fatalf("reconcile = %+v %v, want a requeue when the token is due", res, err)
	}
	grants.err = errors.New("invalid_grant")
	if _, err := r.Reconcile(ctx, channelRequest("team")); err == nil {
		t.Error("a failed refresh is not retried")
	}
	cond := apimeta.FindStatusCondition(get(t, c, "team").Status.Conditions, agentsv1alpha1.ConditionCredentialResolved)
	if cond == nil || cond.Reason != agentsv1alpha1.ReasonTokenRefreshFailed {
		t.Errorf("CredentialResolved = %+v", cond)
	}
	if err := c.Delete(ctx, get(t, c, "team")); err != nil {
		t.Fatal(err)
	}
	if _, err := r.Reconcile(ctx, channelRequest("team")); err != nil {
		t.Fatal(err)
	}
	if grants.revoked != 1 {
		t.Errorf("revoked %d times", grants.revoked)
	}
}

// A registration status never recorded (a crash between setWebhook and the
// status write) is still undone on delete; a Telegram that cannot be
// reached holds the deletion only until the give-up, which is said before
// the channel goes.
func TestDeleteUnregistersWithoutStatusAndGivesUp(t *testing.T) {
	api := &telegram{}
	api.start(t)
	ch, secret := telegramChannel(true)
	ch.Finalizers = []string{agentsv1alpha1.ChannelFinalizer}
	c := fakes.Client(ch, secret)
	clock := time.Now()
	r := &Reconciler{Manager: fakes.Manager{C: c}, Sessions: &fakeSessions{}, Now: func() time.Time { return clock }}
	ctx := context.Background()
	if err := c.Delete(ctx, get(t, c, "tg")); err != nil {
		t.Fatal(err)
	}
	api.mu.Lock()
	api.status = http.StatusBadGateway
	api.mu.Unlock()
	if _, err := r.Reconcile(ctx, channelRequest("tg")); err == nil {
		t.Fatal("an unreachable Telegram let the channel go at once")
	}
	if calls := api.took(); len(calls) != 1 || calls[0] != "bot-1 deleteWebhook" {
		t.Fatalf("calls = %v, want deleteWebhook though status recorded none", calls)
	}
	clock = clock.Add(time.Hour)
	if _, err := r.Reconcile(ctx, channelRequest("tg")); err != nil {
		t.Fatalf("past the give-up: %v", err)
	}
	if err := c.Get(ctx, types.NamespacedName{Name: "tg"}, &agentsv1alpha1.Channel{}); err == nil {
		t.Error("the channel is held past the give-up")
	}
}
