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

package oauth

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"

	agentsv1alpha1 "github.com/railgrid/railgrid/pkg/addons/agents/apis/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/agents/internal/fakes"
)

func TestSignIn(t *testing.T) {
	var form url.Values
	tokens := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		form = r.PostForm
		_, _ = w.Write([]byte(`{"ok":true,"access_token":"xoxb-new"}`))
	}))
	defer tokens.Close()

	ch := &agentsv1alpha1.Channel{ObjectMeta: metav1.ObjectMeta{Name: "team"},
		Spec: agentsv1alpha1.ChannelSpec{Type: agentsv1alpha1.ChannelSlack, Target: "C1",
			SecretRef: &agentsv1alpha1.LocalObjectReference{Name: "team-slack"},
			Config:    map[string]string{ConfigTokenURL: tokens.URL}}}
	secret := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: "team-slack", Namespace: agentsv1alpha1.SecretNamespace},
		Data: map[string][]byte{agentsv1alpha1.SecretKeySigningSecret: []byte("sign")}}
	c := fakes.Client(ch, secret)
	now := time.Unix(1000, 0)
	f := &Flow{PublicURL: "https://agents.example", Key: []byte("k"), Apps: map[string]App{agentsv1alpha1.ChannelSlack: {ClientID: "id", ClientSecret: "shh"}},
		Now: func() time.Time { return now }}
	ctx := context.Background()

	raw, err := f.Authorize(ctx, c, fakes.Cluster, ch)
	if err != nil {
		t.Fatal(err)
	}
	authorize, _ := url.Parse(raw)
	q := authorize.Query()
	if authorize.Host != "slack.com" || q.Get("client_id") != "id" || q.Get("redirect_uri") != "https://agents.example/oauth/callback" || q.Get("scope") != DefaultSlackScopes {
		t.Fatalf("authorize URL = %s", raw)
	}
	workspace := func(context.Context, string) (client.Client, error) { return c, nil }

	if _, err := f.Callback(ctx, workspace, q.Get("state")+"x", "code"); err == nil {
		t.Errorf("a tampered state was taken")
	}
	name, err := f.Callback(ctx, workspace, q.Get("state"), "the-code")
	if err != nil || name != "team" {
		t.Fatalf("callback: %q %v", name, err)
	}
	if form.Get("code") != "the-code" || form.Get("client_secret") != "shh" {
		t.Errorf("exchange form = %v", form)
	}
	var got corev1.Secret
	_ = c.Get(ctx, types.NamespacedName{Namespace: agentsv1alpha1.SecretNamespace, Name: "team-slack"}, &got)
	if string(got.Data[agentsv1alpha1.SecretKeyToken]) != "xoxb-new" || string(got.Data[agentsv1alpha1.SecretKeySigningSecret]) != "sign" {
		t.Errorf("secret = %v", got.Data)
	}

	now = now.Add(time.Hour)
	if _, err := f.Callback(ctx, workspace, q.Get("state"), "the-code"); err == nil || !strings.Contains(err.Error(), "too long") {
		t.Errorf("an expired state: %v", err)
	}
}

func TestAuthorizeRefuses(t *testing.T) {
	f := &Flow{PublicURL: "https://agents.example", Key: []byte("k")}
	c := fakes.Client()
	tg := &agentsv1alpha1.Channel{ObjectMeta: metav1.ObjectMeta{Name: "tg"}, Spec: agentsv1alpha1.ChannelSpec{Type: agentsv1alpha1.ChannelTelegram}}
	if _, err := f.Authorize(context.Background(), c, fakes.Cluster, tg); !errors.Is(err, ErrUnsupported) {
		t.Errorf("telegram: %v", err)
	}
	slack := &agentsv1alpha1.Channel{ObjectMeta: metav1.ObjectMeta{Name: "s"}, Spec: agentsv1alpha1.ChannelSpec{Type: agentsv1alpha1.ChannelSlack,
		SecretRef: &agentsv1alpha1.LocalObjectReference{Name: "s"}}}
	if _, err := f.Authorize(context.Background(), c, fakes.Cluster, slack); !errors.Is(err, ErrUnsupported) || !strings.Contains(err.Error(), "no OAuth app") {
		t.Errorf("no app: %v", err)
	}
}
