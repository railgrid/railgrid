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

package kcp

import (
	"context"
	"time"
)

const (
	// InviteKeySecret is the Secret in HubSystemNamespace of
	// root:railgrid:system:controllers holding the HMAC key that signs
	// stateless /join/<token> invitation links.
	InviteKeySecret = "railgrid-invite-key"
	inviteKeyField  = "key"
	inviteKeyTTL    = time.Minute
)

// EnsureInviteKey creates the invite token signing key if it does not exist.
// Every replica calls it at startup; the first create wins.
func (b *Bootstrapper) EnsureInviteKey(ctx context.Context) error {
	return b.ensureKeySecret(ctx, InviteKeySecret, inviteKeyField, "invite signing key")
}

// InviteKey returns the cached HMAC key used to sign and verify /join/<token> links.
// The cache mutex is never held across kcp RPCs, concurrent misses coalesce
// through singleflight, and a canceled caller cannot poison waiters.
func (b *Bootstrapper) InviteKey(ctx context.Context) ([]byte, error) {
	return b.cachedKeySecret(ctx, &b.inviteKey, inviteKeyTTL, InviteKeySecret, inviteKeyField, "invite signing key")
}
