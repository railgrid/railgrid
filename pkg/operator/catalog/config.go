// Copyright 2026 The Railgrid Authors.
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
//     http://www.apache.org/licenses/LICENSE-2.0

package catalog

import (
	"bytes"
	"encoding/json"
	"fmt"
	"slices"
	"sort"
	"strconv"
	"strings"

	corev1 "k8s.io/api/core/v1"
)

// ConfigType is the JSON type a config key takes.
type ConfigType string

const (
	String ConfigType = "a string"
	Bool   ConfigType = "a boolean"
	// StringList is a JSON array of strings, joined with commas for the
	// variable.
	StringList ConfigType = "an array of strings"
)

// ConfigKey maps one key of PlatformAddon.spec.config to a variable. The
// keys are the settings that differ from one installation to the next and
// are not secrets; everything else an add-on reads is set by the operator or
// passed by the user in spec.env.
type ConfigKey struct {
	// Key is the key in spec.config.
	Key string
	// Env is the variable it sets.
	Env  string
	Type ConfigType
	// Negate, on a Bool, sets the variable to the opposite: the key says
	// what to do and the variable what to skip.
	Negate bool
	// Enum, on a String, is every value it may have.
	Enum []string
}

// ConfigKeys are the keys the add-on accepts in spec.config, sorted.
func (e Entry) ConfigKeys() []string {
	keys := make([]string, 0, len(e.Config))
	for _, k := range e.Config {
		keys = append(keys, k.Key)
	}
	sort.Strings(keys)
	return keys
}

// ConfigEnv maps raw, the JSON object of PlatformAddon.spec.config, to the
// variables it sets, in the entry's order. Empty or null raw is no config. A
// key the add-on does not have, a value of the wrong type and a value outside
// a key's enum are errors: a typo must not install an add-on with a default
// nobody asked for.
func (e Entry) ConfigEnv(raw []byte) ([]corev1.EnvVar, error) {
	values, err := e.parseConfig(raw)
	if err != nil {
		return nil, err
	}
	var env []corev1.EnvVar
	for _, key := range e.Config {
		value, set := values[key.Key]
		if !set {
			continue
		}
		env = append(env, corev1.EnvVar{Name: key.Env, Value: value})
	}
	return env, nil
}

// parseConfig is raw's keys, each as the value of its variable.
func (e Entry) parseConfig(raw []byte) (map[string]string, error) {
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 || bytes.Equal(raw, []byte("null")) {
		return nil, nil
	}
	var object map[string]json.RawMessage
	if err := json.Unmarshal(raw, &object); err != nil {
		return nil, fmt.Errorf("config of the %s add-on is not a JSON object: %w", e.Name, err)
	}
	var unknown []string
	for key := range object {
		if !slices.ContainsFunc(e.Config, func(k ConfigKey) bool { return k.Key == key }) {
			unknown = append(unknown, key)
		}
	}
	if len(unknown) > 0 {
		sort.Strings(unknown)
		known := "it takes no config"
		if keys := e.ConfigKeys(); len(keys) > 0 {
			known = "it takes " + strings.Join(keys, ", ")
		}
		return nil, fmt.Errorf("config of the %s add-on has unknown key(s) %s: %s", e.Name, strings.Join(unknown, ", "), known)
	}
	values := map[string]string{}
	for _, key := range e.Config {
		value, set := object[key.Key]
		if !set {
			continue
		}
		rendered, err := key.render(value)
		if err != nil {
			return nil, fmt.Errorf("config of the %s add-on: %s: %w", e.Name, key.Key, err)
		}
		values[key.Key] = rendered
	}
	return values, nil
}

// render is value as the key's variable takes it.
func (k ConfigKey) render(value json.RawMessage) (string, error) {
	mismatch := fmt.Errorf("want %s, got %s", k.Type, value)
	switch k.Type {
	case Bool:
		var v *bool
		if err := json.Unmarshal(value, &v); err != nil || v == nil {
			return "", mismatch
		}
		return strconv.FormatBool(*v != k.Negate), nil
	case String:
		var v *string
		if err := json.Unmarshal(value, &v); err != nil || v == nil {
			return "", mismatch
		}
		if len(k.Enum) > 0 && !slices.Contains(k.Enum, *v) {
			return "", fmt.Errorf("want one of %s, got %q", strings.Join(k.Enum, ", "), *v)
		}
		return *v, nil
	case StringList:
		var v []*string
		if err := json.Unmarshal(value, &v); err != nil || v == nil {
			return "", mismatch
		}
		items := make([]string, 0, len(v))
		for _, item := range v {
			if item == nil {
				return "", mismatch
			}
			if strings.Contains(*item, ",") {
				return "", fmt.Errorf("%q contains a comma, which separates the items", *item)
			}
			items = append(items, *item)
		}
		return strings.Join(items, ","), nil
	default:
		return "", fmt.Errorf("the catalog gives it the unknown type %q", k.Type)
	}
}
