// Package clientip finds the address of a caller behind reverse proxies.
package clientip

import (
	"net/http"
	"net/netip"
	"slices"
	"strings"
)

// Of returns the address of the caller. The header X-Forwarded-For counts only as far as it was
// written by a proxy of the trusted networks: everything left of the first other address is
// what the caller claims. Without trusted proxies it is the address of the connection. The
// result is invalid only for a request that came through no network connection.
func Of(r *http.Request, trusted []netip.Prefix) netip.Addr {
	peer, err := netip.ParseAddrPort(r.RemoteAddr)
	if err != nil {
		return netip.Addr{}
	}
	address := clean(peer.Addr())
	hops := strings.Split(strings.Join(r.Header.Values("X-Forwarded-For"), ","), ",")
	for _, hop := range slices.Backward(hops) {
		if !slices.ContainsFunc(trusted, func(network netip.Prefix) bool { return network.Contains(address) }) {
			break
		}
		next, err := netip.ParseAddr(strings.TrimSpace(hop))
		if err != nil {
			break // the proxy added nothing usable, so its own address is the last known one
		}
		address = clean(next)
	}
	return address
}

func clean(a netip.Addr) netip.Addr { return a.Unmap().WithZone("") }

// Networks returns the networks by which a limit per address counts, the narrow one first. An IPv4
// address counts alone. A customer of a provider has at least a /64 of IPv6 and chooses its
// addresses freely, and many get a /48, so an IPv6 address counts for both, and the /48 may have
// WideShare times as much. Callers with the invalid address share one count.
func Networks(a netip.Addr) []netip.Prefix {
	lengths := []int{32}
	if a.Is6() {
		lengths = []int{64, 48}
	}
	networks := make([]netip.Prefix, len(lengths))
	for i, bits := range lengths {
		networks[i], _ = a.Prefix(bits) // fails only for the invalid address
	}
	return networks
}

// WideShare says how many /64 of one /48 may use up their limits: a working default.
const WideShare = 4
