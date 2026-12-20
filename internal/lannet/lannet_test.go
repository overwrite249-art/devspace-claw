package lannet

import (
	"net"
	"net/netip"
	"runtime"
	"testing"
)

func TestOnlyPrivateUnicastAddressesAreKept(t *testing.T) {
	var addrs []net.Addr
	for _, s := range []string{"192.168.1.20/24", "10.0.0.5/8", "172.16.3.4/12", "127.0.0.1/8", "169.254.1.1/16",
		"8.8.8.8/32", "fd12:3456::1/64", "fe80::1/64", "::1/128", "2001:db8::1/64", "0.0.0.0/0", "192.168.1.20/24"} {
		_, n, err := net.ParseCIDR(s)
		if err != nil {
			t.Fatal(err)
		}
		ip, _, _ := net.ParseCIDR(s)
		addrs = append(addrs, &net.IPNet{IP: ip, Mask: n.Mask})
	}
	got := privateOf(addrs)
	want := []string{"10.0.0.5", "172.16.3.4", "192.168.1.20", "fd12:3456::1"}
	if len(got) != len(want) {
		t.Fatalf("got %v, want %v", got, want)
	}
	for i, w := range want {
		if got[i] != netip.MustParseAddr(w) {
			t.Fatalf("got %v, want %v", got, want)
		}
	}
}

// Only an adapter that is up, not virtual, on a network rated Private gets a
// listener: not a domain's (office, VPN), a Public one, a virtual switch
// (WSL, Hyper-V), a tunnel, or one whose network is unknown (Iris F1, TODO
// #1004).
func TestOnlyPrivateNetworksAdaptersAreListenable(t *testing.T) {
	p := netip.MustParsePrefix
	got := listenableOf([]adapter{
		{name: "Wi-Fi", up: true, known: true, category: CategoryPrivate, prefixes: []netip.Prefix{p("192.168.1.20/24"), p("fe80::1/64"), p("fd12:3456::20/64"), p("2001:db8::20/64")}},
		{name: "Office", up: true, known: true, category: CategoryDomain, prefixes: []netip.Prefix{p("10.1.2.3/16")}},
		{name: "Cafe", up: true, known: true, category: CategoryPublic, prefixes: []netip.Prefix{p("10.0.0.7/24")}},
		{name: "vEthernet (WSL)", up: true, known: true, category: CategoryPrivate, virtual: true, prefixes: []netip.Prefix{p("172.20.0.1/20")}},
		{name: "Ethernet", up: false, known: true, category: CategoryPrivate, prefixes: []netip.Prefix{p("192.168.2.5/24")}},
		{name: "Unknown", up: true, prefixes: []netip.Prefix{p("192.168.3.5/24")}},
		{name: "Odd", up: true, known: true, category: CategoryPrivate, prefixes: []netip.Prefix{p("10.9.9.9/0"), p("10.8.8.8/7"), p("fd00:1::5/32")}},
	})
	want := []string{"192.168.1.20/24", "fd12:3456::20/64"}
	if len(got) != len(want) {
		t.Fatalf("got %v, want %v", got, want)
	}
	for i, w := range want {
		if got[i].Prefix != p(w) || got[i].Adapter != "Wi-Fi" || got[i].Addr() != p(w).Addr() {
			t.Errorf("%d: %+v, want %s on Wi-Fi", i, got[i], w)
		}
	}
	for _, d := range []string{"Hyper-V Virtual Ethernet Adapter", "VirtualBox Host-Only Ethernet Adapter", "WireGuard Tunnel", "Wintun Userspace Tunnel"} {
		if !virtualName(d) {
			t.Errorf("%q is not taken for virtual", d)
		}
	}
	if virtualName("Intel(R) Wi-Fi 6E AX211 160MHz") {
		t.Error("a Wi-Fi card is taken for virtual")
	}
}

// The real adapters and their networks are read on this machine.
func TestTheListenableAddressesAreRead(t *testing.T) {
	locals, err := Listenable()
	if runtime.GOOS != "windows" {
		if err == nil {
			t.Fatal("listenable addresses outside Windows")
		}
		return
	}
	if err != nil {
		t.Fatal(err)
	}
	for _, l := range locals {
		if !Private(l.Addr()) || !l.Prefix.IsValid() {
			t.Errorf("%+v", l)
		}
	}
	t.Logf("listenable here: %+v", locals)
}

// The real Network List Manager answers on this machine (TODO #1001).
func TestTheNetworkCategoriesAreRead(t *testing.T) {
	cats, err := NetworkCategories()
	if runtime.GOOS != "windows" {
		if err == nil {
			t.Fatal("categories outside Windows")
		}
		return
	}
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range cats {
		if c < CategoryPublic || c > CategoryDomain {
			t.Errorf("category %d", c)
		}
	}
	t.Logf("connected networks' categories: %v; all private: %v", cats, AllPrivate())
}
