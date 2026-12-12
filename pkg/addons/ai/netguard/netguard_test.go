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

package netguard

import (
	"net"
	"testing"
)

func TestCheck(t *testing.T) {
	for _, tc := range []struct {
		ip                   string
		strict, allowPrivate bool // whether each policy lets it through
	}{
		{"93.184.216.34", true, true},
		{"2606:4700::1111", true, true},
		{"127.0.0.1", false, true},
		{"::1", false, true},
		{"10.1.2.3", false, true},
		{"172.16.0.1", false, true},
		{"192.168.1.1", false, true},
		{"fd00::1", false, true},
		{"0.0.0.0", false, true},
		{"::ffff:127.0.0.1", false, true},
		{"169.254.169.254", false, false},
		{"fe80::1", false, false},
		{"::ffff:169.254.169.254", false, false},
		{"100.100.100.200", false, false},
		{"fd00:ec2::254", false, false},
		{"64:ff9b::169.254.169.254", false, false},
		{"100.64.0.1", false, true},
		{"0.0.0.1", false, true},
		{"198.18.0.1", false, true},
		{"224.0.0.1", false, false},
		{"239.0.0.1", false, true},
		{"255.255.255.255", false, true},
		{"64:ff9b::10.0.0.1", false, true},
	} {
		ip := net.ParseIP(tc.ip)
		if got := Check(ip, false) == nil; got != tc.strict {
			t.Errorf("Check(%s, strict) allowed = %v, want %v", tc.ip, got, tc.strict)
		}
		if got := Check(ip, true) == nil; got != tc.allowPrivate {
			t.Errorf("Check(%s, allowPrivate) allowed = %v, want %v", tc.ip, got, tc.allowPrivate)
		}
	}
}

func TestControl(t *testing.T) {
	control := Control(false)
	if err := control("tcp", "127.0.0.1:80", nil); err == nil {
		t.Error("loopback dialed")
	}
	if err := control("tcp", "[2606:4700::1111]:443", nil); err != nil {
		t.Errorf("public address refused: %v", err)
	}
	if err := control("tcp", "nonsense", nil); err == nil {
		t.Error("an address without a port dialed")
	}
}
