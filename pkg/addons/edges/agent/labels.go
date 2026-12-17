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
	"flag"
	"fmt"
	"sort"
	"strings"

	"k8s.io/apimachinery/pkg/util/validation"
)

// ParseLabels reads key=value pairs, each of --label or one comma-separated
// RAILGRID_AGENT_LABELS. A key given twice keeps its last value.
func ParseLabels(values []string) (map[string]string, error) {
	labels := map[string]string{}
	for _, value := range values {
		for _, pair := range strings.Split(value, ",") {
			pair = strings.TrimSpace(pair)
			if pair == "" {
				continue
			}
			key, val, ok := strings.Cut(pair, "=")
			if !ok {
				return nil, fmt.Errorf("label %q is not key=value", pair)
			}
			labels[strings.TrimSpace(key)] = strings.TrimSpace(val)
		}
	}
	if len(labels) == 0 {
		return nil, nil
	}
	return labels, ValidateLabels(labels)
}

// ValidateLabels refuses what Kubernetes refuses as a label, and the
// kubernetes.io/ keys the agent reports about the machine itself.
func ValidateLabels(labels map[string]string) error {
	keys := make([]string, 0, len(labels))
	for k := range labels {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		if errs := validation.IsQualifiedName(k); len(errs) > 0 {
			return fmt.Errorf("label key %q: %s", k, strings.Join(errs, "; "))
		}
		if errs := validation.IsValidLabelValue(labels[k]); len(errs) > 0 {
			return fmt.Errorf("label %q value %q: %s", k, labels[k], strings.Join(errs, "; "))
		}
		if prefix, _, ok := strings.Cut(k, "/"); ok && (prefix == "kubernetes.io" || strings.HasSuffix(prefix, ".kubernetes.io")) {
			return fmt.Errorf("label key %q: kubernetes.io/ keys are the agent's own", k)
		}
	}
	return nil
}

// labelFlag is --label: repeatable, each key=value or a comma-separated list.
type labelFlag struct{ values *[]string }

func (f labelFlag) String() string {
	if f.values == nil {
		return ""
	}
	return strings.Join(*f.values, ",")
}

func (f labelFlag) Set(value string) error {
	*f.values = append(*f.values, value)
	return nil
}

// LabelFlag returns the flag.Value of --label, appending to values.
func LabelFlag(values *[]string) flag.Value {
	return labelFlag{values: values}
}
