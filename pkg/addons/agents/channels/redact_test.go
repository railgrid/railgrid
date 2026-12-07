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
	"net/http"
	"strings"
	"testing"
)

// A transport error spells the request's URL, and Telegram's carries the
// bot token in its path: what the calls answer names the host only, so a
// condition or a log line built from it reveals no token. Slack's
// incoming-webhook URL is its secret, in the path, too.
func TestATransportErrorDoesNotSpellTheToken(t *testing.T) {
	const token = "123456:SECRET-BOT-TOKEN"
	old, oldClient := TelegramAPI, httpClient
	t.Cleanup(func() { TelegramAPI, httpClient = old, oldClient })
	TelegramAPI = "http://127.0.0.1:1" // nothing listens: a dial error
	httpClient = &http.Client{}
	ctx := context.Background()
	for name, err := range map[string]error{
		"setWebhook":    SetTelegramWebhook(ctx, token, "https://x/hook", "s"),
		"deleteWebhook": DeleteTelegramWebhook(ctx, token),
		"sendMessage":   sendTelegram(ctx, Message{Type: "telegram", Token: token, Target: "42", Text: "hi"}),
		"slack webhook": sendSlack(ctx, Message{Type: "slack", Target: "https://hooks.slack.com.invalid/services/T/B/SECRET-BOT-TOKEN", Text: "hi"}),
	} {
		if err == nil {
			t.Errorf("%s: no error", name)
			continue
		}
		if strings.Contains(err.Error(), "SECRET-BOT-TOKEN") {
			t.Errorf("%s: the error spells the token: %v", name, err)
		}
	}
}
