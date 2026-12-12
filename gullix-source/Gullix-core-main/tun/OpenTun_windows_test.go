//go:build windows

package tun

import (
	"net"
	"testing"
)

func TestParseDefaultGateway(t *testing.T) {
	output := []byte(`
IPv4 Route Table
=========================================================================== 
Active Routes:
Network Destination        Netmask          Gateway       Interface  Metric
          0.0.0.0          0.0.0.0      192.168.1.1    192.168.1.22     25
===========================================================================
`)

	got, err := parseDefaultGateway(output)
	if err != nil {
		t.Fatalf("parseDefaultGateway returned error: %v", err)
	}
	if got.String() != "192.168.1.1" {
		t.Fatalf("gateway = %s, want 192.168.1.1", got)
	}
}

func TestParseDefaultGatewayRejectsMissingRoute(t *testing.T) {
	if _, err := parseDefaultGateway([]byte("Network Destination Netmask Gateway Interface\n")); err == nil {
		t.Fatal("parseDefaultGateway accepted output without a default route")
	}
}

func TestUniqueIPv4(t *testing.T) {
	addresses := uniqueIPv4([]net.IP{
		net.ParseIP("192.0.2.1"),
		net.ParseIP("192.0.2.1"),
		net.ParseIP("2001:db8::1"),
		net.IPv4zero,
	})
	if len(addresses) != 1 || addresses[0].String() != "192.0.2.1" {
		t.Fatalf("uniqueIPv4 = %v, want [192.0.2.1]", addresses)
	}
}
