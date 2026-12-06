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

package agent

import (
	"context"
	"fmt"
	"strings"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	apimeta "k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"

	agentsv1alpha1 "github.com/railgrid/railgrid/pkg/addons/agents/apis/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/agents/controllers/shared"
)

// setDelegatesResolved says on status whether every delegate the Agent
// names is there and Ready; an Agent that names none has no such condition.
func setDelegatesResolved(ctx context.Context, c client.Reader, agent *agentsv1alpha1.Agent, status *agentsv1alpha1.AgentStatus) error {
	names := agent.Spec.DelegateNames()
	if len(names) == 0 {
		apimeta.RemoveStatusCondition(&status.Conditions, agentsv1alpha1.ConditionDelegatesResolved)
		return nil
	}
	v, err := resolveDelegates(ctx, c, agent.Name, names)
	if err != nil {
		return err
	}
	shared.SetCondition(&status.Conditions, agent.Generation, agentsv1alpha1.ConditionDelegatesResolved, agentsv1alpha1.ReasonValid, v.Reason, v.Message)
	return nil
}

// resolveDelegates is the first delegate that cannot take a task: itself,
// one that is not there, or one that is not Ready.
func resolveDelegates(ctx context.Context, c client.Reader, self string, names []string) (shared.Verdict, error) {
	var missing, unready []string
	for _, name := range names {
		if name == self {
			return shared.Fail(agentsv1alpha1.ReasonSelfDelegate, "the agent names itself as a delegate; a turn cannot hand a task to the agent it is"), nil
		}
		var delegate agentsv1alpha1.Agent
		err := c.Get(ctx, types.NamespacedName{Name: name}, &delegate)
		switch {
		case apierrors.IsNotFound(err):
			missing = append(missing, name)
			continue
		case err != nil:
			return shared.Verdict{}, err
		}
		ready := apimeta.FindStatusCondition(delegate.Status.Conditions, agentsv1alpha1.ConditionReady)
		if ready == nil || ready.Status != metav1.ConditionTrue {
			unready = append(unready, name)
		}
	}
	switch {
	case len(missing) > 0:
		return shared.Fail(agentsv1alpha1.ReasonNotFound, fmt.Sprintf("delegate %s is not there", quoteList(missing))), nil
	case len(unready) > 0:
		return shared.Fail(agentsv1alpha1.ReasonDelegateNotReady, fmt.Sprintf("delegate %s is not Ready: a task handed to it would wait or fail", quoteList(unready))), nil
	}
	return shared.OK(fmt.Sprintf("every delegate is Ready: %s", strings.Join(names, ", "))), nil
}

func quoteList(names []string) string {
	quoted := make([]string, len(names))
	for i, n := range names {
		quoted[i] = fmt.Sprintf("%q", n)
	}
	return strings.Join(quoted, ", ")
}
