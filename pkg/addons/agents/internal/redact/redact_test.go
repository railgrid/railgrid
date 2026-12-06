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

package redact

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"testing"
)

func TestTransportDropsThePathAndQuery(t *testing.T) {
	err := fmt.Errorf("sending: %w", &url.Error{Op: "Post", URL: "https://api.telegram.org/bot123:SECRET/sendMessage?x=QSECRET", Err: context.DeadlineExceeded})
	got := Transport(err)
	if strings.Contains(got.Error(), "SECRET") || !strings.Contains(got.Error(), "https://api.telegram.org") {
		t.Errorf("redacted = %q", got)
	}
	if !errors.Is(got, context.DeadlineExceeded) {
		t.Error("the cause is lost")
	}
	if plain := errors.New("HTTP 401"); Transport(plain) != plain || Transport(nil) != nil {
		t.Error("an error without a URL was changed")
	}
}
