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
	"net/netip"
	"syscall"
	"time"
)

var (
	metadataPrefixes = []netip.Prefix{
		netip.MustParsePrefix("169.254.0.0/16"),           // AWS/GCP/Azure link-local IMDS
		netip.MustParsePrefix("fe80::/10"),                // IPv6 link-local
		netip.MustParsePrefix("100.100.100.200/32"),       // Alibaba Cloud IMDS
		netip.MustParsePrefix("fd00:ec2::254/128"),        // AWS IPv6 IMDS
		netip.MustParsePrefix("64:ff9b::169.254.0.0/112"), // NAT64-mapped link-local IMDS
	}
	nonPublicPrefixes = []netip.Prefix{
		netip.MustParsePrefix("0.0.0.0/8"),     // "This network" RFC 1122
		netip.MustParsePrefix("100.64.0.0/10"), // CGNAT / overlay RFC 6598
		netip.MustParsePrefix("192.0.0.0/24"),  // IETF protocol assignments
		netip.MustParsePrefix("198.18.0.0/15"), // Benchmarking RFC 2544
		netip.MustParsePrefix("224.0.0.0/4"),   // IPv4 multicast
		netip.MustParsePrefix("240.0.0.0/4"),   // Reserved / broadcast
		netip.MustParsePrefix("64:ff9b::/96"),  // NAT64 RFC 6052
		netip.MustParsePrefix("64:ff9b:1::/48"),
		netip.MustParsePrefix("100::/64"), // Discard-only RFC 6666
	}
)

func matchPrefix(addr netip.Addr, prefixes []netip.Prefix) bool {
	for _, p := range prefixes {
		if p.Contains(addr) {
			return true
		}
	}
	return false
}

// Check refuses link-local and cloud metadata addresses always, and loopback,
// private, CGNAT, multicast, NAT64, and unspecified addresses unless allowPrivate.
func Check(ip net.IP, allowPrivate bool) error {
	if ip == nil {
		return fmt.Errorf("unparseable address")
	}
	addr, ok := netip.AddrFromSlice(ip)
	if !ok {
		return fmt.Errorf("unparseable address")
	}
	addr = addr.Unmap()
	if ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() || matchPrefix(addr, metadataPrefixes) {
		return fmt.Errorf("refusing link-local address %s", ip)
	}
	if !allowPrivate && (ip.IsLoopback() || ip.IsPrivate() || ip.IsUnspecified() || addr.IsMulticast() || matchPrefix(addr, nonPublicPrefixes)) {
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
