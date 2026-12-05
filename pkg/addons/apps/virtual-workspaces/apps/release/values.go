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

package release

// The production inputs of a promotion: what the caller may set, checked
// against the Template's production schema, and what the platform owns.

import (
	"encoding/json"
	"fmt"
	"math"
	"reflect"
	"regexp"
	"strings"
	"unicode/utf8"

	appsv1alpha1 "github.com/railgrid/railgrid/pkg/addons/apps/apis/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/apps/utils/bindings"
	"github.com/railgrid/railgrid/pkg/addons/apps/utils/templateinfo"
)

const (
	// hostnamePrefixPath is chosen on the first deployment and is the
	// Instance's public identity after: a re-promotion never moves it.
	hostnamePrefixPath = "expose.hostnamePrefix"
	// redeployRevisionField is the platform's input that rolls the workload
	// without recreating the Instance (or its database): a fresh value per
	// promotion.
	redeployRevisionField = "railgridRedeployRevision"
)

// platformOwnedFields are never taken from a caller. access is set by
// publishing alone; a promotion keeps it and a first one starts private.
var platformOwnedFields = map[string]struct{}{
	"name":                  {},
	"railgridMode":          {},
	redeployRevisionField:   {},
	"railgridCluster":       {},
	"credentialsSecretName": {},
	bindings.AccessField:    {},
}

// platformOwnedPaths are nested fields the infrastructure add-on stamps.
var platformOwnedPaths = map[string]struct{}{"expose.fqdn": {}}

// inputValues is values without what the platform owns, the images, and
// fields the schema says the platform computes, at any depth.
func inputValues(info templateinfo.Info, images map[string]string, values map[string]any) map[string]any {
	return filterObject(info.ProductionSchema, images, values, "")
}

func filterObject(schema map[string]any, images map[string]string, values map[string]any, path string) map[string]any {
	if values == nil {
		return map[string]any{}
	}
	properties, _ := schema["properties"].(map[string]any)
	out := make(map[string]any, len(values))
	for name, value := range values {
		fieldPath := name
		if path != "" {
			fieldPath = path + "." + name
		}
		if _, reserved := platformOwnedFields[name]; reserved {
			continue
		}
		if _, reserved := platformOwnedPaths[fieldPath]; reserved {
			continue
		}
		if _, image := images[name]; image {
			continue
		}
		field, _ := properties[name].(map[string]any)
		if description, _ := field["description"].(string); strings.HasPrefix(strings.TrimSpace(description), "Computed by the platform") {
			continue
		}
		out[name] = filterValue(field, images, value, fieldPath)
	}
	return out
}

func filterValue(schema map[string]any, images map[string]string, value any, path string) any {
	switch typed := value.(type) {
	case map[string]any:
		return filterObject(schema, images, typed, path)
	case []any:
		items, _ := schema["items"].(map[string]any)
		out := make([]any, len(typed))
		for i := range typed {
			out[i] = filterValue(items, images, typed[i], path)
		}
		return out
	default:
		return value
	}
}

func nestedValue(values map[string]any, path string) (any, bool) {
	var current any = values
	for _, segment := range strings.Split(path, ".") {
		object, ok := current.(map[string]any)
		if !ok {
			return nil, false
		}
		if current, ok = object[segment]; !ok {
			return nil, false
		}
	}
	return current, true
}

func setNestedValue(values map[string]any, path string, value any) {
	segments := strings.Split(path, ".")
	current := values
	for _, segment := range segments[:len(segments)-1] {
		nested, _ := current[segment].(map[string]any)
		if nested == nil {
			nested = map[string]any{}
			current[segment] = nested
		}
		current = nested
	}
	current[segments[len(segments)-1]] = value
}

func schemaDefault(schema map[string]any, path string) (any, bool) {
	current := schema
	for _, segment := range strings.Split(path, ".") {
		properties, _ := current["properties"].(map[string]any)
		if current, _ = properties[segment].(map[string]any); current == nil {
			return nil, false
		}
	}
	value, ok := current["default"]
	return value, ok
}

func schemaDeclares(schema map[string]any, path string) bool {
	current := schema
	for _, segment := range strings.Split(path, ".") {
		properties, _ := current["properties"].(map[string]any)
		next, ok := properties[segment].(map[string]any)
		if !ok {
			return false
		}
		current = next
	}
	return true
}

// immutableInputPaths is the Template's locked inputs, and the hostname
// prefix whenever the Template has one.
func immutableInputPaths(info templateinfo.Info) []string {
	paths := append([]string(nil), info.ImmutableProductionInputs...)
	if !schemaDeclares(info.ProductionSchema, hostnamePrefixPath) {
		return paths
	}
	for _, path := range paths {
		if path == hostnamePrefixPath {
			return paths
		}
	}
	return append(paths, hostnamePrefixPath)
}

// hostnamePrefixDefault is the prefix a first deployment that named none got:
// the schema's default, else the Instance's name, which infrastructure uses.
func hostnamePrefixDefault(p *appsv1alpha1.Project, info templateinfo.Info) (any, bool) {
	if value, ok := schemaDefault(info.ProductionSchema, hostnamePrefixPath); ok {
		return value, true
	}
	if !schemaDeclares(info.ProductionSchema, hostnamePrefixPath) {
		return nil, false
	}
	if instance := productionInstanceName(p); instance != "" {
		return instance, true
	}
	return nil, false
}

// keepImmutableInputs carries every locked input of the deployed production
// binding into values, and refuses a change to one.
func keepImmutableInputs(p *appsv1alpha1.Project, info templateinfo.Info, values map[string]any) error {
	existing := productionBinding(p)
	if existing == nil {
		return nil
	}
	previous := bindingValues(existing)
	for _, path := range immutableInputPaths(info) {
		oldValue, oldFound := nestedValue(previous, path)
		if !oldFound {
			oldValue, oldFound = schemaDefault(info.ProductionSchema, path)
		}
		if !oldFound && path == hostnamePrefixPath {
			oldValue, oldFound = hostnamePrefixDefault(p, info)
		}
		newValue, newFound := nestedValue(values, path)
		if !newFound {
			if oldFound {
				setNestedValue(values, path, oldValue)
			}
			continue
		}
		if oldFound && !reflect.DeepEqual(oldValue, newValue) {
			return &validationError{fmt.Sprintf("production setting %q is locked after the first deployment", path)}
		}
	}
	return nil
}

func schemaNumber(value any) (float64, bool) {
	switch number := value.(type) {
	case float64:
		return number, true
	case float32:
		return float64(number), true
	case int:
		return float64(number), true
	case int64:
		return float64(number), true
	}
	return 0, false
}

func schemaStrings(value any) []string {
	switch list := value.(type) {
	case []string:
		return list
	case []any:
		out := make([]string, 0, len(list))
		for _, item := range list {
			if text, ok := item.(string); ok {
				out = append(out, text)
			}
		}
		return out
	}
	return nil
}

// validateValue checks value against the part of a JSON schema the Template
// catalog uses.
func validateValue(schema map[string]any, value any, path string) error {
	if len(schema) == 0 {
		return nil
	}
	if enum, ok := schema["enum"].([]any); ok {
		matched := false
		for _, candidate := range enum {
			matched = matched || reflect.DeepEqual(candidate, value)
		}
		if !matched {
			return fmt.Errorf("%s must be one of the allowed values", path)
		}
	}
	typeName, _ := schema["type"].(string)
	switch typeName {
	case "object":
		object, ok := value.(map[string]any)
		if !ok {
			return fmt.Errorf("%s must be an object", path)
		}
		properties, _ := schema["properties"].(map[string]any)
		for _, name := range schemaStrings(schema["required"]) {
			if _, found := object[name]; name != "" && !found {
				return fmt.Errorf("%s.%s is required", path, name)
			}
		}
		for name, nested := range object {
			field, found := properties[name].(map[string]any)
			if !found {
				if allowed, ok := schema["additionalProperties"].(bool); ok && !allowed {
					return fmt.Errorf("%s.%s is not supported", path, name)
				}
				field, _ = schema["additionalProperties"].(map[string]any)
			}
			if err := validateValue(field, nested, path+"."+name); err != nil {
				return err
			}
		}
	case "array":
		items, ok := value.([]any)
		if !ok {
			return fmt.Errorf("%s must be a list", path)
		}
		itemSchema, _ := schema["items"].(map[string]any)
		for i := range items {
			if err := validateValue(itemSchema, items[i], fmt.Sprintf("%s[%d]", path, i)); err != nil {
				return err
			}
		}
	case "string":
		text, ok := value.(string)
		if !ok {
			return fmt.Errorf("%s must be text", path)
		}
		length := float64(utf8.RuneCountInString(text))
		if minimum, ok := schemaNumber(schema["minLength"]); ok && length < minimum {
			return fmt.Errorf("%s is too short", path)
		}
		if maximum, ok := schemaNumber(schema["maxLength"]); ok && length > maximum {
			return fmt.Errorf("%s is too long", path)
		}
		if pattern, _ := schema["pattern"].(string); pattern != "" {
			expression, err := regexp.Compile(pattern)
			if err != nil {
				return fmt.Errorf("template schema pattern for %s is invalid: %w", path, err)
			}
			if !expression.MatchString(text) {
				return fmt.Errorf("%s has an invalid format", path)
			}
		}
	case "number", "integer":
		number, ok := schemaNumber(value)
		if !ok || (typeName == "integer" && math.Trunc(number) != number) {
			return fmt.Errorf("%s must be a %s", path, typeName)
		}
		if minimum, ok := schemaNumber(schema["minimum"]); ok && number < minimum {
			return fmt.Errorf("%s must be at least %v", path, minimum)
		}
		if maximum, ok := schemaNumber(schema["maximum"]); ok && number > maximum {
			return fmt.Errorf("%s must be no more than %v", path, maximum)
		}
	case "boolean":
		if _, ok := value.(bool); !ok {
			return fmt.Errorf("%s must be true or false", path)
		}
	}
	return nil
}

func bindingValues(binding *appsv1alpha1.ProjectProviderBindingSpec) map[string]any {
	if binding == nil || len(binding.Values.Raw) == 0 {
		return nil
	}
	var values map[string]any
	if err := json.Unmarshal(binding.Values.Raw, &values); err != nil {
		return nil
	}
	return values
}

// promotionValues is the deployed production values with the caller's over
// them, so a re-promotion that changes only the release resets nothing.
func promotionValues(p *appsv1alpha1.Project, values map[string]any) map[string]any {
	base := map[string]any{}
	if existing := bindingValues(productionBinding(p)); existing != nil {
		base = cloneObject(existing)
	}
	return mergeObject(base, values)
}

func cloneObject(value map[string]any) map[string]any {
	cloned := make(map[string]any, len(value))
	for key, item := range value {
		switch typed := item.(type) {
		case map[string]any:
			cloned[key] = cloneObject(typed)
		case []any:
			list := make([]any, len(typed))
			for i, listItem := range typed {
				if object, ok := listItem.(map[string]any); ok {
					list[i] = cloneObject(object)
				} else {
					list[i] = listItem
				}
			}
			cloned[key] = list
		default:
			cloned[key] = item
		}
	}
	return cloned
}

func mergeObject(base, overlay map[string]any) map[string]any {
	for key, value := range overlay {
		if object, ok := value.(map[string]any); ok {
			prior, _ := base[key].(map[string]any)
			base[key] = mergeObject(cloneObject(prior), object)
			continue
		}
		base[key] = value
	}
	return base
}
