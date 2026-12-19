// Package sourceip normalizes observed peers, not physical devices.
package sourceip

import "net/netip"

func Normalize(raw string) string {
	addr, err := netip.ParseAddr(raw)
	if err != nil {
		peer, err := netip.ParseAddrPort(raw)
		if err != nil {
			return ""
		}
		addr = peer.Addr()
	}
	addr = addr.Unmap().WithZone("")
	if addr.IsUnspecified() || addr.IsMulticast() {
		return ""
	}
	return addr.String()
}
