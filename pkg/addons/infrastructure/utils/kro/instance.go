// Copyright 2026 The Railgrid Authors.
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
//     http://www.apache.org/licenses/LICENSE-2.0

package kro

import "errors"

// ErrInstanceNotFound is returned when no instance with that name exists
// for the tenant, OR when the instance exists but belongs to a different
// tenant (we collapse the two to avoid leaking instance existence across
// tenants).
var ErrInstanceNotFound = errors.New("instance not found")

func credentialsSecretName(instanceName string) string {
	return "cloud-credentials-" + instanceName
}

// CredentialsSecretName is the public form: the per-instance Secret on the
// runtime cluster that carries bridged credentials (cloud creds and/or the
// OIDC client secret under key oidc_client_secret). The Application
// controller creates it and stamps spec.credentialsSecretName with this
// value so the RGD references the same name.
func CredentialsSecretName(instanceName string) string { return credentialsSecretName(instanceName) }

// ActionsCredentialSuffix ends the name of an instance's actions-credential
// Secret on the runtime cluster: the instance's name, then this. The
// development overlay mounts "${schema.metadata.name}" + this suffix, so the
// verb that writes it and the RGD that mounts it agree on one string.
const ActionsCredentialSuffix = "-actions-credential"

// ActionsCredentialKey is the one key of that Secret, and the name of the
// file its volume shows: the token.
const ActionsCredentialKey = "token"

// ActionsCredentialSecretName is the runtime Secret that holds the token an
// instance's application calls its actions with (the actions-credential
// verb).
func ActionsCredentialSecretName(instanceName string) string {
	return instanceName + ActionsCredentialSuffix
}

// SecretFileInfix joins an instance's name and a secret-file slot in the name
// of the runtime Secret that carries the slot's files: the template mounts
// "${schema.metadata.name}-file-<slot>", the bridge writes the same name.
const SecretFileInfix = "-file-"

// SecretFileSecretName is the runtime Secret that holds the files of one
// secret-file slot of an instance (spec.values.secretFiles.<slot>).
func SecretFileSecretName(instanceName, slot string) string {
	return instanceName + SecretFileInfix + slot
}

// AddonServingSuffix ends the name of the runtime Secret that holds the
// serving certificate of an instance that serves an add-on to kcp.
const AddonServingSuffix = "-addon-serving"

// AddonServingSecretName is that Secret: the instance's name, then
// AddonServingSuffix. The instance controller stamps it into
// spec.values.railgridAddonServingSecret, which the template mounts.
func AddonServingSecretName(instanceName string) string {
	return instanceName + AddonServingSuffix
}

// The keys of the serving Secret, and the names of the files its volume
// shows: the certificate and key the add-on serves with, and the CA of the
// client certificate kcp presents when it forwards a request.
const (
	AddonServingCertKey     = "tls.crt"
	AddonServingKeyKey      = "tls.key"
	AddonServingKCPClientCA = "kcp-client-ca.crt"
)
