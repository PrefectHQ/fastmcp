package ssrf

import (
	"encoding/json"
	"net/netip"
	"os"
	"testing"
)

type ipVectors struct {
	Python  string `json:"python"`
	Vectors []struct {
		IP      string `json:"ip"`
		Allowed bool   `json:"allowed"`
	} `json:"vectors"`
}

// goRefuses are addresses Python allows that IsAllowed refuses on purpose.
var goRefuses = map[string]string{
	"fec0::": "site-local",
	"feff:ffff:ffff:ffff:ffff:ffff:ffff:ffff": "site-local",
}

// TestIsAllowedMatchesPython checks IsAllowed against the answers FastMCP's
// is_ip_allowed gave on the Python that testdata/ip_vectors.py names, apart
// from goRefuses.
func TestIsAllowedMatchesPython(t *testing.T) {
	t.Parallel()
	raw, err := os.ReadFile("testdata/ip_vectors.json")
	if err != nil {
		t.Fatal(err)
	}
	var file ipVectors
	if err := json.Unmarshal(raw, &file); err != nil {
		t.Fatal(err)
	}
	if file.Python != "3.15.0" {
		t.Errorf("vectors came from Python %s; update the tables in allow.go to match it", file.Python)
	}
	if len(file.Vectors) < 300 {
		t.Fatalf("only %d vectors", len(file.Vectors))
	}
	for _, v := range file.Vectors {
		t.Run(v.IP, func(t *testing.T) {
			t.Parallel()
			want := v.Allowed && goRefuses[v.IP] == ""
			if got := IsAllowed(netip.MustParseAddr(v.IP)); got != want {
				t.Errorf("IsAllowed(%s) = %v, want %v", v.IP, got, want)
			}
		})
	}
}

func TestIsAllowed(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		ip   netip.Addr
		want bool
	}{
		{"zero value", netip.Addr{}, false},
		{"public IPv4", netip.MustParseAddr("8.8.8.8"), true},
		{"public IPv6", netip.MustParseAddr("2001:4860:4860::8888"), true},
		{"metadata service", netip.MustParseAddr("169.254.169.254"), false},
		{"shared address space", netip.MustParseAddr("100.64.0.1"), false},
		{"IANA exception", netip.MustParseAddr("192.0.0.9"), true},
		{"multicast", netip.MustParseAddr("224.0.0.1"), false},
		{"site-local", netip.MustParseAddr("fec0::1"), false},
		{"last site-local", netip.MustParseAddr("feff:ffff:ffff:ffff:ffff:ffff:ffff:ffff"), false},
		{"after site-local", netip.MustParseAddr("ff00::1"), false},
		{"before site-local", netip.MustParseAddr("febf:ffff:ffff:ffff:ffff:ffff:ffff:ffff"), false},
		{"mapped loopback", netip.MustParseAddr("::ffff:127.0.0.1"), false},
		{"mapped public", netip.MustParseAddr("::ffff:8.8.8.8"), true},
		{"NAT64 private", netip.MustParseAddr("64:ff9b::a00:1"), false},
		{"ISATAP private", netip.MustParseAddr("2606:4700::5efe:c0a8:101"), false},
		{"ISATAP public", netip.MustParseAddr("2606:4700::5efe:808:808"), true},
		{"Teredo client private", netip.MustParseAddr("2001:0:808:808::f5fe:fefe"), false},
		{"zoned link-local", netip.MustParseAddr("fe80::1%eth0"), false},
		{"zoned public", netip.MustParseAddr("2606:4700::1%eth0"), true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if got := IsAllowed(tt.ip); got != tt.want {
				t.Errorf("IsAllowed(%v) = %v, want %v", tt.ip, got, tt.want)
			}
		})
	}
}
