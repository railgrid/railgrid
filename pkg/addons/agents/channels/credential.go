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

package channels

import (
	"context"
	"errors"
	"fmt"
	"strings"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"

	agentsv1alpha1 "github.com/railgrid/railgrid/pkg/addons/agents/apis/v1alpha1"
)

// ErrNoCredential is a Channel whose Secret is not there, or not visible to
// the add-on: it reads only Secrets labelled railgrid.ai/owner: ai.
var ErrNoCredential = errors.New("the channel's secret is not there")

// ErrCredentialRead marks an unexpected error reading a Channel's Secret so
// callers can avoid exposing raw Secret API errors.
var ErrCredentialRead = errors.New("reading the channel's secret failed")

// Credential is what a Channel's Secret holds.
type Credential struct {
	// Token is the bot token or SMTP password.
	Token string
	// SigningSecret is Slack's signing secret.
	SigningSecret string
}

// ReadCredential reads the Channel's Secret through c. A Channel that names
// none has an empty credential (an incoming-webhook target needs none).
func ReadCredential(ctx context.Context, c client.Reader, ch *agentsv1alpha1.Channel) (Credential, error) {
	if ch.Spec.SecretRef == nil || strings.TrimSpace(ch.Spec.SecretRef.Name) == "" {
		return Credential{}, nil
	}
	var secret corev1.Secret
	err := c.Get(ctx, types.NamespacedName{Namespace: agentsv1alpha1.SecretNamespace, Name: ch.Spec.SecretRef.Name}, &secret)
	if apierrors.IsNotFound(err) || apierrors.IsForbidden(err) {
		return Credential{}, fmt.Errorf("%w: secret %q (it needs the label %s=%s)", ErrNoCredential, ch.Spec.SecretRef.Name, agentsv1alpha1.OwnerLabel, agentsv1alpha1.SecretOwner)
	}
	if err != nil {
		return Credential{}, fmt.Errorf("%w: %w", ErrCredentialRead, err)
	}
	return Credential{
		Token:         strings.TrimSpace(string(secret.Data[agentsv1alpha1.SecretKeyToken])),
		SigningSecret: strings.TrimSpace(string(secret.Data[agentsv1alpha1.SecretKeySigningSecret])),
	}, nil
}

// SendOption customizes an outbound message sent by SendTo without mutating
// the Channel spec.
type SendOption func(*Message)

// WithSubject overrides the SMTP Subject header for this message without
// mutating ch.Spec.Config.
func WithSubject(subject string) SendOption {
	return func(m *Message) {
		m.Subject = strings.TrimSpace(subject)
	}
}

// SendTo posts text on the Channel, to target when given (the chat a message
// came from), else to its spec.target. Optional SendOptions customize the
// outbound message (such as WithSubject for SMTP) without mutating ch.
func SendTo(ctx context.Context, c client.Reader, ch *agentsv1alpha1.Channel, target, text string, opts ...SendOption) error {
	cred, err := ReadCredential(ctx, c, ch)
	if err != nil {
		return err
	}
	target = strings.TrimSpace(target)
	if target == "" {
		target = strings.TrimSpace(ch.Spec.Target)
	}
	msg := Message{
		Type:   ch.Spec.Type,
		Token:  cred.Token,
		Target: target,
		Config: ch.Spec.Config,
		Text:   text,
	}
	for _, opt := range opts {
		if opt != nil {
			opt(&msg)
		}
	}
	return Send(ctx, msg)
}
