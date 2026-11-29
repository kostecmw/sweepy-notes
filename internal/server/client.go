package server

import (
	"net/http"
	"net/netip"
	"strings"
)

// peerAddr returns the address of the direct peer, or the zero value.
func peerAddr(r *http.Request) netip.Addr {
	ap, err := netip.ParseAddrPort(r.RemoteAddr)
	if err != nil {
		return netip.Addr{}
	}
	return ap.Addr().Unmap().WithZone("")
}

// clientAddr returns the address of the client, or the zero value when it is unknown.
//
// X-Forwarded-For counts only when the peer is a trusted proxy. It is read from the right,
// because a client can put anything on the left. A trusted proxy that does not name the
// client makes it unknown: the address of the proxy itself must not grant access.
func clientAddr(r *http.Request, proxies []netip.Prefix) netip.Addr {
	peer := peerAddr(r)
	if !contains(proxies, peer) {
		return peer
	}
	hops := strings.Split(strings.Join(r.Header.Values("X-Forwarded-For"), ","), ",")
	for i := len(hops) - 1; i >= 0; i-- {
		addr, err := netip.ParseAddr(strings.TrimSpace(hops[i]))
		if err != nil || addr.Zone() != "" {
			return netip.Addr{}
		}
		if addr = addr.Unmap(); !contains(proxies, addr) {
			return addr
		}
	}
	return netip.Addr{}
}

// contains is false for the zero address.
func contains(networks []netip.Prefix, addr netip.Addr) bool {
	for _, n := range networks {
		if n.Contains(addr) {
			return true
		}
	}
	return false
}
