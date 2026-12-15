// Copyright 2026 The Railgrid Authors.
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
//     http://www.apache.org/licenses/LICENSE-2.0

// Package secretgen declares the values a Template's Secret wants generated
// and fills them in.
//
// A Template's graph keeps the Secret (kro creates it, owns its static keys
// and removes it with the instance) and names each generated key in an
// annotation:
//
//	metadata:
//	  annotations:
//	    generate.infrastructure.railgrid.ai/password: random:lowernum:24
//	    generate.infrastructure.railgrid.ai/uri: template:postgres://appuser:{{password}}@${schema.spec.name}-db:5432/appdb
//
// The values are:
//
//   - random:<alphabet>:<length>: length characters drawn from lowernum
//     (a-z0-9) or alnum (a-zA-Z0-9);
//   - bytes:<encoding>:<n>: n random bytes, encoded base64 or hex;
//   - template:<text>: text with {{key}} replaced by the generated key of
//     the same Secret. kro has already substituted any ${...} in it.
//
// The kro backend validates the annotations and labels the Secret with
// Label; the generated-secret controller fills every generated key the live
// Secret lacks. A key that has a value is never written again, so nothing
// rotates. A template key is rendered when it is missing or when a key it
// reads was generated in the same pass.
package secretgen

import (
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"io"
	"math/big"
	"regexp"
	"sort"
	"strconv"
	"strings"
)

const (
	// AnnotationPrefix starts the annotation that names one generated key:
	// AnnotationPrefix + "<secret key>".
	AnnotationPrefix = "generate.infrastructure.railgrid.ai/"
	// Label marks a Secret that has generated keys; the controller watches
	// only Secrets carrying it.
	Label = "infrastructure.railgrid.ai/generate-secret"
	// LabelValue is Label's value.
	LabelValue = "true"

	maxLength = 256
)

const (
	alphabetLowerNum = "abcdefghijklmnopqrstuvwxyz0123456789"
	alphabetAlNum    = "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789"
)

var alphabets = map[string]string{"lowernum": alphabetLowerNum, "alnum": alphabetAlNum}

// secretKey is what a Secret's data key may be.
var secretKey = regexp.MustCompile(`^[-._a-zA-Z0-9]+$`)

// templateRef is a {{key}} reference in a template value.
var templateRef = regexp.MustCompile(`\{\{\s*([^{}\s]*)\s*\}\}`)

// Key is one generated key of a Secret.
type Key struct {
	// Name is the Secret data key.
	Name string
	// Exactly one of the generators below is set.
	Random   *Random
	Bytes    *Bytes
	Template *Template
}

// Random is length characters drawn from Alphabet.
type Random struct {
	Alphabet string
	Length   int
}

// Bytes is N random bytes, encoded with Encoding ("base64" or "hex").
type Bytes struct {
	Encoding string
	N        int
}

// Template is Text with {{key}} replaced by the generated keys of Refs.
type Template struct {
	Text string
	Refs []string
}

// Spec is every generated key of one Secret, random keys before templates.
type Spec []Key

// Declares reports whether annotations name any generated key.
func Declares(annotations map[string]string) bool {
	for k := range annotations {
		if strings.HasPrefix(k, AnnotationPrefix) {
			return true
		}
	}
	return false
}

// Parse reads the generated keys out of a Secret's annotations. A template
// may only read random or bytes keys of the same Secret.
func Parse(annotations map[string]string) (Spec, error) {
	var spec Spec
	random := map[string]bool{}
	for annotation, value := range annotations {
		name, ok := strings.CutPrefix(annotation, AnnotationPrefix)
		if !ok {
			continue
		}
		if !secretKey.MatchString(name) {
			return nil, fmt.Errorf("annotation %s: %q is not a valid Secret key", annotation, name)
		}
		key, err := parseValue(name, value)
		if err != nil {
			return nil, fmt.Errorf("annotation %s: %w", annotation, err)
		}
		if key.Template == nil {
			random[name] = true
		}
		spec = append(spec, key)
	}
	for _, key := range spec {
		if key.Template == nil {
			continue
		}
		for _, ref := range key.Template.Refs {
			if !random[ref] {
				return nil, fmt.Errorf("annotation %s%s: {{%s}} names no random or bytes key of this Secret", AnnotationPrefix, key.Name, ref)
			}
		}
	}
	// Random keys first so templates render from this pass's values; by name
	// within each group so the order is stable.
	sort.Slice(spec, func(i, j int) bool {
		if (spec[i].Template == nil) != (spec[j].Template == nil) {
			return spec[i].Template == nil
		}
		return spec[i].Name < spec[j].Name
	})
	return spec, nil
}

func parseValue(name, value string) (Key, error) {
	kind, rest, _ := strings.Cut(value, ":")
	key := Key{Name: name}
	switch kind {
	case "random":
		alphabet, length, err := pair(rest)
		if err != nil {
			return key, err
		}
		if _, ok := alphabets[alphabet]; !ok {
			return key, fmt.Errorf("random alphabet %q is not lowernum or alnum", alphabet)
		}
		key.Random = &Random{Alphabet: alphabet, Length: length}
	case "bytes":
		encoding, n, err := pair(rest)
		if err != nil {
			return key, err
		}
		if encoding != "base64" && encoding != "hex" {
			return key, fmt.Errorf("bytes encoding %q is not base64 or hex", encoding)
		}
		key.Bytes = &Bytes{Encoding: encoding, N: n}
	case "template":
		if rest == "" {
			return key, fmt.Errorf("template is empty")
		}
		t := &Template{Text: rest}
		for _, m := range templateRef.FindAllStringSubmatch(rest, -1) {
			t.Refs = append(t.Refs, m[1])
		}
		if len(t.Refs) == 0 {
			return key, fmt.Errorf("template reads no generated key; write a static value as stringData instead")
		}
		key.Template = t
	default:
		return key, fmt.Errorf("%q is not random:<alphabet>:<length>, bytes:<encoding>:<n> or template:<text>", value)
	}
	return key, nil
}

func pair(rest string) (string, int, error) {
	word, num, ok := strings.Cut(rest, ":")
	if !ok {
		return "", 0, fmt.Errorf("%q is not <kind>:<n>", rest)
	}
	n, err := strconv.Atoi(num)
	if err != nil || n < 1 || n > maxLength {
		return "", 0, fmt.Errorf("%q is not a number between 1 and %d", num, maxLength)
	}
	return word, n, nil
}

// Fill returns the keys of spec that data lacks, generated from rand, plus
// every template key that reads one of them. data is the Secret's decoded
// data and is not modified. An empty result means the Secret is complete.
func Fill(spec Spec, data map[string][]byte, rand io.Reader) (map[string][]byte, error) {
	out := map[string][]byte{}
	value := func(name string) []byte {
		if v, ok := out[name]; ok {
			return v
		}
		return data[name]
	}
	for _, key := range spec {
		switch {
		case key.Template != nil:
			stale := len(data[key.Name]) == 0
			for _, ref := range key.Template.Refs {
				if _, generated := out[ref]; generated {
					stale = true
				}
			}
			if !stale {
				continue
			}
			out[key.Name] = []byte(templateRef.ReplaceAllStringFunc(key.Template.Text, func(m string) string {
				return string(value(templateRef.FindStringSubmatch(m)[1]))
			}))
		case len(data[key.Name]) != 0:
			continue
		case key.Random != nil:
			v, err := randomString(rand, alphabets[key.Random.Alphabet], key.Random.Length)
			if err != nil {
				return nil, fmt.Errorf("generate %s: %w", key.Name, err)
			}
			out[key.Name] = []byte(v)
		case key.Bytes != nil:
			b := make([]byte, key.Bytes.N)
			if _, err := io.ReadFull(rand, b); err != nil {
				return nil, fmt.Errorf("generate %s: %w", key.Name, err)
			}
			if key.Bytes.Encoding == "hex" {
				out[key.Name] = []byte(hex.EncodeToString(b))
			} else {
				out[key.Name] = []byte(base64.StdEncoding.EncodeToString(b))
			}
		}
	}
	return out, nil
}

func randomString(r io.Reader, alphabet string, length int) (string, error) {
	max := big.NewInt(int64(len(alphabet)))
	var b strings.Builder
	for range length {
		n, err := rand.Int(r, max)
		if err != nil {
			return "", err
		}
		b.WriteByte(alphabet[n.Int64()])
	}
	return b.String(), nil
}
