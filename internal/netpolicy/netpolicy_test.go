package netpolicy

import (
	"net"
	"net/netip"
	"testing"
)

func TestParseAndAllowed(t *testing.T) {
	n, err := Parse([]string{"10.0.0.0/8", "192.168.1.5"})
	if err != nil {
		t.Fatal(err)
	}
	if n.Empty() {
		t.Fatal("should not be empty")
	}
	mustAddr := func(s string) netip.Addr { return netip.MustParseAddr(s) }
	cases := []struct {
		ip   string
		want bool
	}{
		{"10.1.2.3", true},
		{"192.168.1.5", true},
		{"192.168.1.6", false},
		{"8.8.8.8", false},
	}
	for _, c := range cases {
		if got := n.Allowed(mustAddr(c.ip)); got != c.want {
			t.Errorf("Allowed(%s)=%v want %v", c.ip, got, c.want)
		}
	}
}

func TestEmptyAllowsAll(t *testing.T) {
	n, err := Parse(nil)
	if err != nil {
		t.Fatal(err)
	}
	if !n.Empty() || !n.Allowed(netip.MustParseAddr("1.2.3.4")) {
		t.Fatal("empty should allow all")
	}
}

func TestWildcardDisables(t *testing.T) {
	for _, w := range []string{"any", "*", "0.0.0.0/0", "::/0"} {
		n, err := Parse([]string{"10.0.0.0/8", w})
		if err != nil {
			t.Fatal(err)
		}
		if !n.Empty() {
			t.Fatalf("%q should disable restriction", w)
		}
	}
}

func TestIPv6AndMapped(t *testing.T) {
	n, err := Parse([]string{"2001:db8::/32"})
	if err != nil {
		t.Fatal(err)
	}
	if !n.Allowed(netip.MustParseAddr("2001:db8::1")) {
		t.Fatal("v6 should be allowed")
	}
	// v4-in-v6 mapped addr against a v4 allowlist.
	n4, err := Parse([]string{"203.0.113.0/24"})
	if err != nil {
		t.Fatal(err)
	}
	mapped := netip.MustParseAddr("::ffff:203.0.113.9")
	if !n4.Allowed(mapped) {
		t.Fatal("v4-mapped should match v4 prefix")
	}
}

func TestParseInvalid(t *testing.T) {
	if _, err := Parse([]string{"not-a-cidr"}); err == nil {
		t.Fatal("expected error")
	}
}

func TestAddrFromNetAddr(t *testing.T) {
	a, ok := AddrFromNetAddr(&net.TCPAddr{IP: net.ParseIP("203.0.113.7"), Port: 443})
	if !ok || a.String() != "203.0.113.7" {
		t.Fatalf("got %v %v", a, ok)
	}
	b, ok := AddrFromNetAddr(&net.UDPAddr{IP: net.ParseIP("2001:db8::5")})
	if !ok || !b.Is6() {
		t.Fatalf("udp v6 got %v %v", b, ok)
	}
}
