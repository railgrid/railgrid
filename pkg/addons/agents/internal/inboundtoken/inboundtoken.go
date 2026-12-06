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

// Package inboundtoken derives the credentials of the add-on's public
// address: the token in a Webhook's URL, in a Channel's inbound URL, and the
// secret Telegram is told to send back with every update.
//
// A token is an HMAC over what it is for, the workspace and the object's
// name, so it is stable across restarts and replicas, nothing stores it, and
// a Webhook recreated under a name answers the URL already pasted into its
// sender. The reconcilers write the URLs on status; the public listener
// derives the token again to check a request. Both call the same function,
// so they cannot disagree.
package inboundtoken

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"net/url"
	"os"
	"strings"
)

// What a token is for. Each is a separate MAC input, so a webhook's token
// does not open the channel of the same name.
const (
	Webhook        = "webhook"
	Channel        = "channel"
	TelegramSecret = "telegram-secret"
	// RunCancel signs who asked a Run to stop (runs.RequestCancel), with the
	// Run's UID as the cluster and the asker as the name.
	RunCancel = "run-cancel"
)

// kubeconfigSalt separates the key derived from the add-on's kubeconfig from
// any other use of the file's bytes.
const kubeconfigSalt = "railgrid-agents-inbound"

// Key is the signing key: explicit when the operator set one
// (AGENTS_INBOUND_KEY), else derived from the add-on's kubeconfig, which every
// replica has and which only changes when the add-on is installed again. nil
// when neither is there: no URL can be minted then.
func Key(explicit, kubeconfigPath string) []byte {
	if explicit != "" {
		return []byte(explicit)
	}
	if kubeconfigPath == "" {
		return nil
	}
	raw, err := os.ReadFile(kubeconfigPath)
	if err != nil {
		return nil
	}
	sum := sha256.Sum256(append(raw, kubeconfigSalt...))
	return sum[:]
}

// Token is the credential of the object name of kind purpose in the workspace
// cluster. Empty without a key.
func Token(key []byte, purpose, cluster, name string) string {
	if len(key) == 0 {
		return ""
	}
	mac := hmac.New(sha256.New, key)
	mac.Write([]byte(purpose + "/" + cluster + "/" + name))
	return hex.EncodeToString(mac.Sum(nil))[:32]
}

// Valid reports, in constant time, whether token is the credential of the
// object.
func Valid(key []byte, purpose, cluster, name, token string) bool {
	want := Token(key, purpose, cluster, name)
	return want != "" && hmac.Equal([]byte(want), []byte(token))
}

// Paths of the public listener.
const (
	WebhooksPath = "/webhooks/"
	ChannelsPath = "/channels/"
)

// URL is the public URL of the object: base, the path for its purpose, the
// workspace, the name and the token. Empty without a base or a key.
func URL(base string, key []byte, purpose, cluster, name string) string {
	token := Token(key, purpose, cluster, name)
	base = strings.TrimRight(strings.TrimSpace(base), "/")
	if token == "" || base == "" {
		return ""
	}
	prefix := WebhooksPath
	if purpose == Channel {
		prefix = ChannelsPath
	}
	return base + prefix + url.PathEscape(cluster) + "/" + url.PathEscape(name) + "/" + token
}
