// Package lannet finds where the chat may listen on the local network
// (TODO #1001): the machine's private addresses, and whether the networks it
// is on are ones Windows calls Private (a café's Wi-Fi is RFC 1918 too, with
// strangers on it: Iris #31826).
package lannet

import (
	"net"
	"net/netip"
	"slices"
	"strings"
)

// PrivateAddrs are the machine's private unicast addresses, IPv4 RFC 1918 and
// IPv6 ULA, sorted: never loopback, link-local or a wildcard.
func PrivateAddrs() []netip.Addr {
	addrs, err := net.InterfaceAddrs()
	if err != nil {
		return nil
	}
	return privateOf(addrs)
}

func privateOf(addrs []net.Addr) []netip.Addr {
	var out []netip.Addr
	for _, a := range addrs {
		prefix, err := netip.ParsePrefix(a.String())
		if err != nil {
			continue
		}
		if ip := prefix.Addr().Unmap(); Private(ip) && !slices.Contains(out, ip) {
			out = append(out, ip)
		}
	}
	slices.SortFunc(out, func(a, b netip.Addr) int { return a.Compare(b) })
	return out
}

// Private reports whether ip is a private unicast address the chat may
// serve: RFC 1918 or ULA, not loopback, link-local, multicast or unspecified.
func Private(ip netip.Addr) bool {
	ip = ip.Unmap()
	return ip.IsValid() && ip.IsPrivate() && !ip.IsLoopback() && !ip.IsLinkLocalUnicast() && !ip.IsMulticast() && !ip.IsUnspecified() && ip.Zone() == ""
}

// Category is how Windows rates a network (NLM_NETWORK_CATEGORY).
type Category int

// The categories.
const (
	CategoryPublic  Category = 0
	CategoryPrivate Category = 1
	CategoryDomain  Category = 2
)

// AllPrivate reports whether every connected network is one Windows rates
// Private (NetworkCategories); false with none, or when they can't be read.
// A domain's network is not: an office or a VPN, not home (Iris F1, TODO
// #1004).
func AllPrivate() bool {
	cats, err := NetworkCategories()
	if err != nil || len(cats) == 0 {
		return false
	}
	for _, c := range cats {
		if c != CategoryPrivate {
			return false
		}
	}
	return true
}

// Local is an address the chat may listen on, with its interface's on-link
// prefix: a source outside it came through a router (a VPN's route), not
// from the same Wi-Fi.
type Local struct {
	Prefix  netip.Prefix
	Adapter string // the interface's friendly name, for the console
}

// Addr is the local address itself.
func (l Local) Addr() netip.Addr { return l.Prefix.Addr() }

// adapter is what Listenable looks at of one interface.
type adapter struct {
	name     string
	category Category
	known    bool // its network's category was found
	up       bool
	virtual  bool // a virtual switch, tunnel or VPN adapter
	prefixes []netip.Prefix
}

// listenableOf keeps the private addresses of the adapters that are up, not
// virtual, and on a network Windows rates Private, sorted by address.
func listenableOf(adapters []adapter) []Local {
	var out []Local
	for _, a := range adapters {
		if !a.up || a.virtual || !a.known || a.category != CategoryPrivate {
			continue
		}
		for _, p := range a.prefixes {
			ip := p.Addr().Unmap()
			if !Private(ip) || !sane(ip, p.Bits()) || slices.ContainsFunc(out, func(l Local) bool { return l.Addr() == ip }) {
				continue
			}
			out = append(out, Local{Prefix: netip.PrefixFrom(ip, p.Bits()), Adapter: a.name})
		}
	}
	slices.SortFunc(out, func(a, b Local) int { return a.Addr().Compare(b.Addr()) })
	return out
}

// sane reports whether an on-link prefix of bits is narrow enough to stand
// for one network: a /0 would let the source check pass any private address
// (Iris n2); IPv4 /8 at the widest, IPv6 /48.
func sane(ip netip.Addr, bits int) bool {
	if ip.Is4() {
		return bits >= 8 && bits <= 32
	}
	return bits >= 48 && bits <= 128
}

// virtualName tells a virtual switch's or VM's adapter by its description:
// Hyper-V's vEthernet (WSL, Docker, the Default Switch), VirtualBox, VMware.
func virtualName(description string) bool {
	d := strings.ToLower(description)
	for _, v := range []string{"hyper-v virtual", "virtualbox", "vmware", "wsl", "virtual ethernet", "tap-windows", "wintun", "wireguard"} {
		if strings.Contains(d, v) {
			return true
		}
	}
	return false
}
