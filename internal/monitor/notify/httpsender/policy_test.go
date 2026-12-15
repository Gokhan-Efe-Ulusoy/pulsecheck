package httpsender

import (
	"errors"
	"net"
	"testing"
)

func TestIsBlockedIP(t *testing.T) {
	blocked := []string{
		"0.0.0.0",
		"0.1.2.3",
		"127.0.0.1",
		"127.255.255.255",
		"::1",
		"::",
		"10.0.0.1",
		"172.16.0.1",
		"172.31.255.255",
		"192.168.1.1",
		"169.254.1.1",
		"fe80::1",
		"fc00::1",
		"fdff::1",
		"ff02::1",
		"224.0.0.1",
		"239.255.255.255",
		"100.64.0.1",
		"100.127.255.255",
		"198.18.0.1",
		"198.19.255.255",
		"192.0.0.1",
		"240.0.0.1",
		"255.255.255.255",
		"::ffff:127.0.0.1",
		"::ffff:10.0.0.1",
		"::192.168.1.1",
		"64:ff9b::7f00:1",
		"64:ff9b:1::1",
		"2002:7f00:1::",
		"2001:0:0:0:0:0:8000:1",
	}
	for _, raw := range blocked {
		ip := net.ParseIP(raw)
		if ip == nil {
			t.Fatalf("cannot parse blocked address %q", raw)
		}
		if !isBlockedIP(ip) {
			t.Errorf("isBlockedIP(%s) = false, want true", raw)
		}
	}

	allowed := []string{
		"8.8.8.8",
		"1.1.1.1",
		"93.184.216.34",
		"172.15.255.255",
		"172.32.0.1",
		"100.63.255.255",
		"100.128.0.1",
		"198.17.255.255",
		"198.20.0.1",
		"192.0.1.1",
		"223.255.255.255",
		"2606:4700:4700::1111",
		"2001:4860:4860::8888",
		"2001:db8::1",
		"::ffff:8.8.8.8",
		"64:ff9b::808:808",
		"2002:808:808::",
		"2001:0:0:0:0:0:f7f7:f7f7",
	}
	for _, raw := range allowed {
		ip := net.ParseIP(raw)
		if ip == nil {
			t.Fatalf("cannot parse allowed address %q", raw)
		}
		if isBlockedIP(ip) {
			t.Errorf("isBlockedIP(%s) = true, want false", raw)
		}
	}

	if !isBlockedIP(nil) {
		t.Error("nil IP is not blocked")
	}
	if !isBlockedIP(net.IP{1, 2, 3}) {
		t.Error("short IP is not blocked")
	}
}

func TestAddressPolicyAllowPrivateNetworks(t *testing.T) {
	blocked := addressPolicy{}
	if blocked.allows(net.ParseIP("127.0.0.1")) {
		t.Error("default policy allows loopback")
	}
	if !blocked.allows(net.ParseIP("8.8.8.8")) {
		t.Error("default policy blocks a public address")
	}

	allowed := addressPolicy{allowPrivate: true}
	if !allowed.allows(net.ParseIP("127.0.0.1")) {
		t.Error("allow_private_networks blocks loopback")
	}
	if !allowed.allows(net.ParseIP("10.0.0.1")) {
		t.Error("allow_private_networks blocks a private address")
	}
}

func TestDialControlChecksResolvedAddress(t *testing.T) {
	policy := addressPolicy{}
	tests := []struct {
		name    string
		address string
		wantErr bool
	}{
		{name: "public IPv4", address: "8.8.8.8:443"},
		{name: "public IPv6", address: "[2606:4700:4700::1111]:443"},
		{name: "loopback IPv4", address: "127.0.0.1:80", wantErr: true},
		{name: "loopback IPv6", address: "[::1]:80", wantErr: true},
		{name: "private IPv4", address: "10.0.0.1:80", wantErr: true},
		{name: "link-local IPv6", address: "[fe80::1%eth0]:80", wantErr: true},
		{name: "hostname is not trusted", address: "example.com:443", wantErr: true},
		{name: "malformed", address: "not-an-address", wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := policy.control("tcp", tt.address, nil)
			if (err != nil) != tt.wantErr {
				t.Fatalf("control(%q) = %v, wantErr %t", tt.address, err, tt.wantErr)
			}
			if tt.wantErr && !errors.Is(err, ErrBlockedAddress) {
				t.Fatalf("control(%q) = %v, want blocked address", tt.address, err)
			}
		})
	}

	allowed := addressPolicy{allowPrivate: true}
	if err := allowed.control("tcp", "127.0.0.1:80", nil); err != nil {
		t.Fatalf("allow_private_networks control: %v", err)
	}
}

func TestIsBlockedIPv4MappedNormalization(t *testing.T) {
	// net.IP treats IPv4-mapped addresses as IPv4; the policy must not be
	// bypassed by writing an internal address in mapped form.
	if !isBlockedIP(net.ParseIP("::ffff:192.168.1.1")) {
		t.Fatal("IPv4-mapped private address was allowed")
	}
	if isBlockedIP(net.ParseIP("::ffff:8.8.8.8")) {
		t.Fatal("IPv4-mapped public address was blocked")
	}
}
