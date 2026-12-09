package audit

import (
	"fmt"
	"net"
	"net/netip"
	"strconv"
	"sync"
)

// Older versions hashed the zone of link-local addresses (fe80::1%en0, a browser on the same
// network), which the ip column does not store: verify could not repeat the hash. A zone is the
// server's name of a network interface, so verify tries those of this machine and the common ones.
// Accepting such a row without a matching hash would let a forger pass any row off as one.

func linkLocal(ip string) bool {
	a, err := netip.ParseAddr(ip)
	return err == nil && a.Is6() && a.IsLinkLocalUnicast()
}

// zoneFinder remembers the zones that matched: a server has few.
type zoneFinder struct {
	known  []string
	failed int // full searches without a match; they are slow, so only the first hundred are made
}

func (z *zoneFinder) find(ip string, matches func(ip string) bool) bool {
	for _, zone := range z.known {
		if matches(ip + "%" + zone) {
			return true
		}
	}
	if z.failed >= 100 {
		return false
	}
	for _, zone := range commonZones() {
		if matches(ip + "%" + zone) {
			z.known = append(z.known, zone)
			return true
		}
	}
	z.failed++
	return false
}

var commonZones = sync.OnceValue(func() []string {
	var out []string
	if ifs, err := net.Interfaces(); err == nil {
		for _, i := range ifs {
			out = append(out, i.Name)
		}
	}
	for n := range 64 {
		for _, p := range []string{"", "en", "eth", "wlan", "ens", "eno", "bridge", "br", "vmbr", "bond", "utun", "awdl", "llw", "ap", "lo", "wg", "tailscale", "docker"} {
			out = append(out, p+strconv.Itoa(n))
		}
	}
	for bus := range 32 {
		for slot := range 32 {
			for _, p := range []string{"enp", "wlp"} {
				name := fmt.Sprintf("%s%ds%d", p, bus, slot)
				out = append(out, name, name+"f0", name+"f1", name+"f2", name+"f3")
			}
		}
	}
	return out
})
