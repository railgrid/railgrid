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

// Package runs creates Runs: the one way every unattended start becomes
// one, whether a Schedule fired, a Trigger took a delivery, a channel message
// arrived or somebody called the `run` verb. The Run reconciler then starts
// its turn.
//
// A Run's whole input, and what the run verb asked beyond it (a result
// schema, a callback), are kept in the add-on's store under the Run's name
// until the run ends, written before the Run is, so the Run reconciler
// always finds them; the Run carries only a preview. A name derived from what asked (a Schedule's fire
// time, an idempotency key) makes creating it again a no-op.
package runs

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"unicode/utf8"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/validation"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client"

	agentsv1alpha1 "github.com/railgrid/railgrid/pkg/addons/agents/apis/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/agents/store"
)

// maxPreview bounds spec.inputPreview.
const maxPreview = 2048

// ErrAgentMismatch is an idempotency key reused on another agent.
var ErrAgentMismatch = errors.New("a run of that name belongs to another agent")

// Request is one run to create.
type Request struct {
	// Agent is the Agent to run, as read: it owns the Run.
	Agent *agentsv1alpha1.Agent
	// Name is the Run's name; empty derives one from IdempotencyKey, else a
	// random one.
	Name           string
	Trigger        string
	Input          string
	SessionID      string
	Delivery       *agentsv1alpha1.RunDelivery
	IdempotencyKey string
	// HarnessSettings and Repository are a harness run's.
	HarnessSettings *agentsv1alpha1.RunHarnessSettings
	Repository      *agentsv1alpha1.RunRepository
	// Options are what the run verb asked beyond the input: kept with it,
	// until the run ends.
	Options store.RunOptions
	// ParentRunRef is the turn that handed a delegated run over; the Run is
	// labelled with it (ParentLabels).
	ParentRunRef *agentsv1alpha1.RunParentRef
}

// ParentTurnLabel is a turn's id as a label value: a digest, since an id
// need not be one.
func ParentTurnLabel(turnID string) string {
	sum := sha256.Sum256([]byte(turnID))
	return hex.EncodeToString(sum[:])[:32]
}

// ParentLabels are the labels of a Run handed over by parent.
func ParentLabels(parent *agentsv1alpha1.RunParentRef) map[string]string {
	if parent == nil {
		return nil
	}
	labels := map[string]string{agentsv1alpha1.RunParentTurnLabel: ParentTurnLabel(parent.TurnID)}
	if parent.Name != "" {
		labels[agentsv1alpha1.RunParentRunLabel] = Label(parent.Name)
	}
	return labels
}

// Create keeps the input and creates the Run, in the workspace c addresses.
// created is false when a Run of the name was there already, which is then
// returned.
func Create(ctx context.Context, c client.Client, s store.Store, cluster string, req Request) (run *agentsv1alpha1.Run, created bool, err error) {
	name := req.Name
	if name == "" {
		name = Name(req.Agent.Name, req.IdempotencyKey)
	}
	if err := s.PutRunInput(ctx, cluster, name, req.Input); err != nil {
		return nil, false, fmt.Errorf("keeping the run's input: %w", err)
	}
	hasOptions := len(req.Options.ResultSchema) > 0 || req.Options.Callback != nil
	if hasOptions {
		if err := s.PutRunOptions(ctx, cluster, name, req.Options); err != nil {
			return nil, false, fmt.Errorf("keeping the run's options: %w", err)
		}
	}
	run = &agentsv1alpha1.Run{
		ObjectMeta: metav1.ObjectMeta{
			Name:   name,
			Labels: map[string]string{agentsv1alpha1.RunAgentLabel: Label(req.Agent.Name)},
			OwnerReferences: []metav1.OwnerReference{{
				APIVersion: agentsv1alpha1.SchemeGroupVersion.String(), Kind: "Agent",
				Name: req.Agent.Name, UID: req.Agent.UID, BlockOwnerDeletion: ptr.To(false),
			}},
		},
		Spec: agentsv1alpha1.RunSpec{
			AgentRef:        req.Agent.Name,
			Trigger:         req.Trigger,
			SessionID:       req.SessionID,
			Delivery:        req.Delivery,
			IdempotencyKey:  req.IdempotencyKey,
			InputPreview:    Preview(req.Input),
			HarnessSettings: req.HarnessSettings,
			Repository:      req.Repository,
			ParentRunRef:    req.ParentRunRef,
		},
	}
	for k, v := range ParentLabels(req.ParentRunRef) {
		run.Labels[k] = v
	}
	err = c.Create(ctx, run)
	if apierrors.IsAlreadyExists(err) {
		existing := &agentsv1alpha1.Run{}
		if err := c.Get(ctx, types.NamespacedName{Name: name}, existing); err != nil {
			return nil, false, err
		}
		if existing.Spec.AgentRef != req.Agent.Name {
			return nil, false, fmt.Errorf("%w: run %q is agent %q's", ErrAgentMismatch, name, existing.Spec.AgentRef)
		}
		if agentsv1alpha1.RunFinished(existing.Status.Phase) {
			// Asked again after it ended: nothing will take what was kept.
			_ = s.DeleteRunInput(ctx, cluster, name)
			_ = s.DeleteRunOptions(ctx, cluster, name)
		}
		return existing, false, nil
	}
	if err != nil {
		_ = s.DeleteRunInput(ctx, cluster, name)
		if hasOptions {
			_ = s.DeleteRunOptions(ctx, cluster, name)
		}
		return nil, false, err
	}
	return run, true, nil
}

// Name is the name of a run of agent: derived from key when there is one,
// so the same key names the same run, else random.
func Name(agent, key string) string {
	var suffix string
	if key != "" {
		sum := sha256.Sum256([]byte(agent + "\x00" + key))
		suffix = hex.EncodeToString(sum[:])[:12]
	} else {
		suffix = strings.ToLower(rand.Text())[:12]
	}
	return Prefix(agent, len(suffix)) + "-" + suffix
}

// Prefix is name shortened to leave room for a suffix of n characters and a
// dash in a valid object name.
func Prefix(name string, n int) string {
	room := validation.DNS1123SubdomainMaxLength - n - 1
	if len(name) > room {
		name = strings.TrimRight(name[:room], "-.")
	}
	return name
}

// Label is an agent's name as a label value, which is shorter than a name.
func Label(agent string) string {
	if len(agent) > validation.LabelValueMaxLength {
		agent = strings.TrimRight(agent[:validation.LabelValueMaxLength], "-.")
	}
	return agent
}

// Preview is the opening of an input.
func Preview(input string) string {
	input = strings.TrimSpace(input)
	if len(input) <= maxPreview {
		return input
	}
	n := maxPreview
	for n > 0 && !utf8.RuneStart(input[n]) {
		n--
	}
	return input[:n]
}
