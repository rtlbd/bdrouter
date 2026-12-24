package clientip

import (
	"fmt"
	"net/http"
	"net/netip"
	"testing"
)

func TestOf(t *testing.T) {
	trusted := []netip.Prefix{netip.MustParsePrefix("10.0.0.0/8"), netip.MustParsePrefix("fd00::/8")}
	for _, c := range []struct {
		name, peer string
		forwarded  []string
		trusted    []netip.Prefix
		want       string
	}{
		{"no proxy", "192.0.2.1:5", nil, trusted, "192.0.2.1"},
		{"a header of the caller", "192.0.2.1:5", []string{"198.51.100.7"}, trusted, "192.0.2.1"},
		{"no proxy is trusted", "10.0.0.1:5", []string{"198.51.100.7"}, nil, "10.0.0.1"},
		{"one proxy", "10.0.0.1:5", []string{"198.51.100.7"}, trusted, "198.51.100.7"},
		{"a claim before the proxy", "10.0.0.1:5", []string{"203.0.113.9, 198.51.100.7"}, trusted, "198.51.100.7"},
		{"a claim in a header of its own", "10.0.0.1:5", []string{"203.0.113.9", "198.51.100.7"}, trusted, "198.51.100.7"},
		{"two proxies", "10.0.0.1:5", []string{"198.51.100.7, 10.0.0.2"}, trusted, "198.51.100.7"},
		{"a trusted address that is claimed", "10.0.0.1:5", []string{"10.9.9.9, 198.51.100.7"}, trusted, "198.51.100.7"},
		{"garbage", "10.0.0.1:5", []string{"198.51.100.7, unknown"}, trusted, "10.0.0.1"},
		{"proxies only", "10.0.0.1:5", []string{"10.0.0.3"}, trusted, "10.0.0.3"},
		{"no header", "10.0.0.1:5", nil, trusted, "10.0.0.1"},
		{"IPv6", "[fd00::1]:5", []string{"2001:db8::1"}, trusted, "2001:db8::1"},
		{"IPv4 in IPv6", "[::ffff:10.0.0.1]:5", []string{"::ffff:198.51.100.7"}, trusted, "198.51.100.7"},
		{"no connection", "", []string{"198.51.100.7"}, trusted, "invalid IP"},
	} {
		r := &http.Request{RemoteAddr: c.peer, Header: http.Header{"X-Forwarded-For": c.forwarded}}
		if got := Of(r, c.trusted).String(); got != c.want {
			t.Errorf("%s: %s, want %s", c.name, got, c.want)
		}
	}
}

func TestNetworks(t *testing.T) {
	for address, want := range map[string]string{
		"192.0.2.1": "[192.0.2.1/32]", "2001:db8:1:2:3::4": "[2001:db8:1:2::/64 2001:db8:1::/48]",
	} {
		if got := fmt.Sprint(Networks(netip.MustParseAddr(address))); got != want {
			t.Errorf("%s: %s, want %s", address, got, want)
		}
	}
	if got := Networks(netip.Addr{}); len(got) != 1 || got[0].IsValid() {
		t.Errorf("the invalid address: %v", got)
	}
}
