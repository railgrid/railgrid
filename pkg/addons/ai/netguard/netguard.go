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

// Package netguard decides which addresses the add-on may dial for an address
// a workspace's people wrote: a provider's base URL, a tool's endpoint. The
// add-on runs inside the platform's network, so an address someone supplies
// must not be a way to reach that network.
//
// The resolved address is checked, at dial time, which is what defeats DNS
// rebinding: a name that resolved to a public address when it was saved and
// to a private one now is refused now.
package netguard

import (
	"fmt"
	"net"
	"syscall"
	"time"
)

// Check refuses link-local addresses always (cloud metadata lives there),
// and loopback, private and unspecified ones unless allowPrivate.
func Check(ip net.IP, allowPrivate bool) error {
	switch {
	case ip == nil:
		return fmt.Errorf("unparseable address")
	case ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast():
		return fmt.Errorf("refusing link-local address %s", ip)
	case !allowPrivate && (ip.IsLoopback() || ip.IsPrivate() || ip.IsUnspecified()):
		return fmt.Errorf("refusing non-public address %s", ip)
	}
	return nil
}

// Control is a net.Dialer's Control: it checks the address about to be
// dialed.
func Control(allowPrivate bool) func(network, address string, _ syscall.RawConn) error {
	return func(_, address string, _ syscall.RawConn) error {
		host, _, err := net.SplitHostPort(address)
		if err != nil {
			return err
		}
		ip := net.ParseIP(host)
		if ip == nil {
			return fmt.Errorf("unparseable address %q", host)
		}
		return Check(ip, allowPrivate)
	}
}

// Dialer is a dialer that reaches only the addresses Check allows.
func Dialer(timeout time.Duration, allowPrivate bool) *net.Dialer {
	return &net.Dialer{Timeout: timeout, Control: Control(allowPrivate)}
}
