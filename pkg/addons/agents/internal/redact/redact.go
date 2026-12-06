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

// Package redact keeps credentials out of the errors the add-on copies into
// status, events and logs. A chat service or callback URL may carry one in
// its path (Telegram's /bot<token>/, a Slack incoming-webhook URL) or its
// query, and Go's HTTP client spells the whole URL in every transport error
// (*url.Error). Every outbound call wraps its transport error with
// Transport at the source, so nothing downstream can leak it.
package redact

import (
	"errors"
	"fmt"
	"net/url"
)

// Transport is err with any *url.Error in its chain replaced by one that
// names only the URL's scheme and host. A nil err is nil.
func Transport(err error) error {
	if err == nil {
		return nil
	}
	var ue *url.Error
	if !errors.As(err, &ue) {
		return err
	}
	return &redacted{op: ue.Op, where: Origin(ue.URL), cause: ue.Err}
}

// Origin is the scheme and host of raw, or "<url>" when it does not parse.
func Origin(raw string) string {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		return "<url>"
	}
	return u.Scheme + "://" + u.Host
}

// redacted keeps the cause unwrappable (timeouts, cancellations) while its
// text names only the origin. The cause of a *url.Error is the dial or TLS
// error, which does not spell the URL.
type redacted struct {
	op, where string
	cause     error
}

func (r *redacted) Error() string { return fmt.Sprintf("%s %s: %v", r.op, r.where, r.cause) }
func (r *redacted) Unwrap() error { return r.cause }
