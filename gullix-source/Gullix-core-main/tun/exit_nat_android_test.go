//go:build android

package tun

import (
	"context"
	"encoding/binary"
	"net/netip"
	"testing"
)

func TestExitTCPPacketRoundTrip(t *testing.T) {
	src := netip.MustParseAddr("203.0.113.10")
	dst := netip.MustParseAddr("10.240.1.2")
	packet := buildExitTCPPacket(src, dst, 443, 51000, 100, 200, exitTCPFlagACK|exitTCPFlagPSH, []byte("hello"))
	parsed, ok := parseExitIPv4(packet)
	if !ok {
		t.Fatal("generated TCP packet was rejected")
	}
	if parsed.src != src || parsed.dst != dst || parsed.proto != ipTCP {
		t.Fatalf("unexpected IP tuple: %s -> %s proto=%d", parsed.src, parsed.dst, parsed.proto)
	}
	tcp, ok := parseExitTCP(parsed.payload)
	if !ok {
		t.Fatal("generated TCP payload was rejected")
	}
	if tcp.srcPort != 443 || tcp.dstPort != 51000 || tcp.seq != 100 || tcp.ack != 200 || string(tcp.payload) != "hello" {
		t.Fatalf("unexpected TCP payload: %+v", tcp)
	}
	if checksum := ipChecksum(packet[:20]); checksum != 0 {
		t.Fatalf("invalid IPv4 checksum: %#x", checksum)
	}
	if checksum := exitTransportChecksum(src, dst, ipTCP, parsed.payload); checksum != 0 {
		t.Fatalf("invalid TCP checksum: %#x", checksum)
	}
}

func TestExitUDPPacketRoundTrip(t *testing.T) {
	src := netip.MustParseAddr("1.1.1.1")
	dst := netip.MustParseAddr("10.240.1.2")
	packet := buildExitUDPPacket(src, dst, 53, 53000, []byte("dns"))
	parsed, ok := parseExitIPv4(packet)
	if !ok {
		t.Fatal("generated UDP packet was rejected")
	}
	udp, ok := parseExitUDP(parsed.payload)
	if !ok || udp.srcPort != 53 || udp.dstPort != 53000 || string(udp.payload) != "dns" {
		t.Fatalf("unexpected UDP payload: %+v", udp)
	}
	if checksum := exitTransportChecksum(src, dst, ipUDP, parsed.payload); checksum != 0 {
		t.Fatalf("invalid UDP checksum: %#x", checksum)
	}
}

func TestExitPeerRejectsInvalidConfiguration(t *testing.T) {
	ctx := context.Background()
	for _, test := range []struct {
		name, local, remote, cidr string
	}{
		{"non-ipv4-local", "2001:db8::1", "10.240.1.2", "10.240.1.0/24"},
		{"same-address", "10.240.1.2", "10.240.1.2", "10.240.1.0/24"},
		{"remote-outside-cidr", "10.240.1.1", "10.240.2.2", "10.240.1.0/24"},
	} {
		t.Run(test.name, func(t *testing.T) {
			if _, err := OpenExitPeer(ctx, "test", test.local, test.remote, test.cidr); err == nil {
				t.Fatal("expected invalid configuration error")
			}
		})
	}
}

func TestExitPeerDropsUnsupportedPackets(t *testing.T) {
	peer, err := OpenExitPeer(context.Background(), "test", "10.240.1.1", "10.240.1.2", "10.240.1.0/24")
	if err != nil {
		t.Fatal(err)
	}
	defer peer.Close()
	if _, err := peer.Write([]byte{0}); err != nil {
		t.Fatal(err)
	}
}

func TestExitIPv4RejectsFragments(t *testing.T) {
	packet := buildExitUDPPacket(netip.MustParseAddr("1.1.1.1"), netip.MustParseAddr("10.240.1.2"), 53, 53000, []byte("dns"))
	binary.BigEndian.PutUint16(packet[6:8], 1)
	if _, ok := parseExitIPv4(packet); ok {
		t.Fatal("fragmented packet was accepted")
	}
}
