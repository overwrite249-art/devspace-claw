//go:build windows

package lannet

import (
	"errors"
	"fmt"
	"net/netip"
	"runtime"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
)

// onCOMThread runs f on a thread of its own with COM initialised there, and
// left again after.
func onCOMThread[T any](f func() (T, error)) (T, error) {
	type answer struct {
		value T
		err   error
	}
	done := make(chan answer, 1)
	go func() {
		runtime.LockOSThread()
		defer runtime.UnlockOSThread()
		var a answer
		hr, _, _ := coInitializeEx.Call(0, coinitMultithreaded)
		switch {
		case uint32(hr) == rpcEChangedMode:
			// The thread has COM already, in another mode: use it as it is.
		case failed(hr):
			a.err = fmt.Errorf("CoInitializeEx: 0x%08x", uint32(hr))
			done <- a
			return
		default:
			defer func() { _, _, _ = coUninitialize.Call() }()
		}
		a.value, a.err = f()
		done <- a
	}()
	a := <-done
	return a.value, a.err
}

// NetworkCategories are the connected networks' categories, from Windows'
// Network List Manager (INetworkListManager::GetNetworks, INetwork::GetCategory).
func NetworkCategories() ([]Category, error) { return onCOMThread(categories) }

// Listenable are the private addresses the chat may listen on: those of the
// adapters that are up, not a virtual switch, tunnel or VPN, and connected to
// a network Windows rates Private (each adapter's own network, through
// INetworkConnection::GetAdapterId: Iris F1, TODO #1004).
func Listenable() ([]Local, error) {
	cats, err := onCOMThread(adapterCategories)
	if err != nil {
		return nil, err
	}
	adapters, err := interfaces(cats)
	if err != nil {
		return nil, err
	}
	return listenableOf(adapters), nil
}

var (
	ole32            = windows.NewLazySystemDLL("ole32.dll")
	coInitializeEx   = ole32.NewProc("CoInitializeEx")
	coUninitialize   = ole32.NewProc("CoUninitialize")
	coCreateInstance = ole32.NewProc("CoCreateInstance")

	clsidNetworkListManager = windows.GUID{Data1: 0xDCB00C01, Data2: 0x570F, Data3: 0x4A9B, Data4: [8]byte{0x8D, 0x69, 0x19, 0x9F, 0xDB, 0xA5, 0x72, 0x3B}}
	iidINetworkListManager  = windows.GUID{Data1: 0xDCB00000, Data2: 0x570F, Data3: 0x4A9B, Data4: [8]byte{0x8D, 0x69, 0x19, 0x9F, 0xDB, 0xA5, 0x72, 0x3B}}
)

const (
	coinitMultithreaded     = 0x0
	clsctxAll               = 0x17
	nlmEnumNetworkConnected = 0x01
	rpcEChangedMode         = 0x80010106
	sFalse                  = 1
	// The vtable slots (IDispatch has the first seven).
	slotRelease               = 2
	slotGetNetworks           = 7  // INetworkListManager
	slotGetNetworkConnections = 9  // INetworkListManager
	slotNext                  = 8  // IEnumNetworks, IEnumNetworkConnections
	slotConnectionNetwork     = 7  // INetworkConnection::GetNetwork
	slotGetAdapterID          = 12 // INetworkConnection
	slotGetCategory           = 18 // INetwork
	// maxEnum bounds an enumeration.
	maxEnum = 64
)

// comObject is a COM interface pointer's target: its vtable first.
type comObject struct {
	vtbl *[32]uintptr
}

// call invokes obj's vtable slot with args; the HRESULT.
func call(obj *comObject, slot int, args ...uintptr) uintptr {
	r, _, _ := syscall.SyscallN(obj.vtbl[slot], append([]uintptr{uintptr(unsafe.Pointer(obj))}, args...)...)
	return r
}

func release(obj *comObject) {
	if obj != nil {
		call(obj, slotRelease)
	}
}

func failed(hr uintptr) bool { return int32(uint32(hr)) < 0 }

// networkListManager makes the Network List Manager (COM is initialised).
func networkListManager() (*comObject, error) {
	var nlm *comObject
	if hr, _, _ := coCreateInstance.Call(uintptr(unsafe.Pointer(&clsidNetworkListManager)), 0, clsctxAll,
		uintptr(unsafe.Pointer(&iidINetworkListManager)), uintptr(unsafe.Pointer(&nlm))); failed(hr) || nlm == nil {
		return nil, fmt.Errorf("the Network List Manager: 0x%08x", uint32(hr))
	}
	return nlm, nil
}

// each calls f with every object enum gives (released after f), at most
// maxEnum of them.
func each(enum *comObject, what string, f func(*comObject) error) error {
	for range maxEnum {
		var item *comObject
		var fetched uint32
		hr := call(enum, slotNext, 1, uintptr(unsafe.Pointer(&item)), uintptr(unsafe.Pointer(&fetched)))
		if failed(hr) {
			return fmt.Errorf("%s Next: 0x%08x", what, uint32(hr))
		}
		if hr == sFalse || fetched == 0 || item == nil {
			return nil
		}
		err := f(item)
		release(item)
		if err != nil {
			return err
		}
	}
	return fmt.Errorf("more than %d %s", maxEnum, what)
}

func category(network *comObject) (Category, error) {
	var cat int32
	if hr := call(network, slotGetCategory, uintptr(unsafe.Pointer(&cat))); failed(hr) {
		return 0, fmt.Errorf("INetwork::GetCategory: 0x%08x", uint32(hr))
	}
	return Category(cat), nil
}

func categories() ([]Category, error) {
	nlm, err := networkListManager()
	if err != nil {
		return nil, err
	}
	defer release(nlm)
	var networks *comObject
	if hr := call(nlm, slotGetNetworks, nlmEnumNetworkConnected, uintptr(unsafe.Pointer(&networks))); failed(hr) || networks == nil {
		return nil, fmt.Errorf("GetNetworks: 0x%08x", uint32(hr))
	}
	defer release(networks)
	var out []Category
	err = each(networks, "connected networks", func(network *comObject) error {
		cat, err := category(network)
		out = append(out, cat)
		return err
	})
	return out, err
}

// adapterCategories is each connected adapter's network's category, by the
// adapter's GUID.
func adapterCategories() (map[windows.GUID]Category, error) {
	nlm, err := networkListManager()
	if err != nil {
		return nil, err
	}
	defer release(nlm)
	var conns *comObject
	if hr := call(nlm, slotGetNetworkConnections, uintptr(unsafe.Pointer(&conns))); failed(hr) || conns == nil {
		return nil, fmt.Errorf("GetNetworkConnections: 0x%08x", uint32(hr))
	}
	defer release(conns)
	out := map[windows.GUID]Category{}
	err = each(conns, "network connections", func(conn *comObject) error {
		var id windows.GUID
		if hr := call(conn, slotGetAdapterID, uintptr(unsafe.Pointer(&id))); failed(hr) {
			return fmt.Errorf("INetworkConnection::GetAdapterId: 0x%08x", uint32(hr))
		}
		var network *comObject
		if hr := call(conn, slotConnectionNetwork, uintptr(unsafe.Pointer(&network))); failed(hr) || network == nil {
			return fmt.Errorf("INetworkConnection::GetNetwork: 0x%08x", uint32(hr))
		}
		defer release(network)
		cat, err := category(network)
		if err != nil {
			return err
		}
		// An adapter on two networks of other categories counts as
		// Public: anything but Private on it wins (Iris n1).
		if was, ok := out[id]; !ok {
			out[id] = cat
		} else if was != cat {
			out[id] = CategoryPublic
		}
		return nil
	})
	return out, err
}

// interfaces are the machine's adapters with their unicast prefixes, each
// with its network's category from cats.
func interfaces(cats map[windows.GUID]Category) ([]adapter, error) {
	size := uint32(15 << 10)
	var buf []byte
	for range 4 {
		buf = make([]byte, size)
		err := windows.GetAdaptersAddresses(windows.AF_UNSPEC,
			windows.GAA_FLAG_SKIP_ANYCAST|windows.GAA_FLAG_SKIP_MULTICAST|windows.GAA_FLAG_SKIP_DNS_SERVER,
			0, (*windows.IpAdapterAddresses)(unsafe.Pointer(&buf[0])), &size)
		if err == nil {
			break
		}
		if !errors.Is(err, windows.ERROR_BUFFER_OVERFLOW) {
			return nil, fmt.Errorf("GetAdaptersAddresses: %w", err)
		}
		buf = nil
	}
	if buf == nil {
		return nil, errors.New("GetAdaptersAddresses: the list kept growing")
	}
	var out []adapter
	for aa := (*windows.IpAdapterAddresses)(unsafe.Pointer(&buf[0])); aa != nil; aa = aa.Next {
		a := adapter{
			name: windows.UTF16PtrToString(aa.FriendlyName),
			up:   aa.OperStatus == windows.IfOperStatusUp,
			virtual: aa.IfType == windows.IF_TYPE_TUNNEL || aa.IfType == windows.IF_TYPE_PPP ||
				aa.IfType == windows.IF_TYPE_SOFTWARE_LOOPBACK || virtualName(windows.UTF16PtrToString(aa.Description)),
		}
		if id, err := windows.GUIDFromString(windows.BytePtrToString(aa.AdapterName)); err == nil {
			a.category, a.known = cats[id]
		}
		for u := aa.FirstUnicastAddress; u != nil; u = u.Next {
			ip, ok := netip.AddrFromSlice(u.Address.IP())
			if !ok {
				continue
			}
			if p, err := ip.Unmap().Prefix(int(u.OnLinkPrefixLength)); err == nil {
				a.prefixes = append(a.prefixes, netip.PrefixFrom(ip.Unmap(), p.Bits()))
			}
		}
		out = append(out, a)
	}
	return out, nil
}
