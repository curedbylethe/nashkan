//go:build cgo

package netpath

/*
#cgo LDFLAGS: -framework SystemConfiguration -framework CoreFoundation
#include <SystemConfiguration/SystemConfiguration.h>
#include <dns_sd.h>
#include <poll.h>
#include <stdlib.h>
#include <string.h>
#include <unistd.h>

// networkChanged wakes the Go reader. A full pipe already holds a wake-up.
static void networkChanged(SCDynamicStoreRef store, CFArrayRef keys, void *info) {
	char wake = 0;
	(void)write((int)(intptr_t)info, &wake, 1);
}

static CFArrayRef patterns(void) {
	const void *values[] = {
		CFSTR("^Setup:/Network/Global/IPv4$"),
		CFSTR("^(Setup|State):/Network/Service/[^/]+(/(Interface|IPv4|IPv6|DNS))?$"),
	};
	return CFArrayCreate(NULL, values, 2, &kCFTypeArrayCallBacks);
}

static SCDynamicStoreRef openStore(int fd, dispatch_queue_t *queue) {
	SCDynamicStoreContext context = { .info = (void *)(intptr_t)fd };
	SCDynamicStoreRef store = SCDynamicStoreCreate(NULL, CFSTR("Nashkan network"), networkChanged, &context);
	if (!store)
		return NULL;
	*queue = dispatch_queue_create("nashkan.network", DISPATCH_QUEUE_SERIAL);
	CFArrayRef keys = patterns();
	bool ok = SCDynamicStoreSetNotificationKeys(store, NULL, keys) && SCDynamicStoreSetDispatchQueue(store, *queue);
	CFRelease(keys);
	if (!ok) {
		dispatch_release(*queue);
		CFRelease(store);
		return NULL;
	}
	return store;
}

static void nothing(void *unused) {}

static void closeStore(SCDynamicStoreRef store, dispatch_queue_t queue) {
	SCDynamicStoreSetDispatchQueue(store, NULL);
	// Wait for a running callback before the caller closes the pipe.
	dispatch_sync_f(queue, NULL, nothing);
	dispatch_release(queue);
	CFRelease(store);
}

static CFDictionaryRef copyRecords(SCDynamicStoreRef store) {
	CFArrayRef keys = patterns();
	CFDictionaryRef values = SCDynamicStoreCopyMultiple(store, NULL, keys);
	CFRelease(keys);
	return values;
}

struct lookup {
	DNSServiceRef service;
	DNSServiceErrorType error;
	bool done;
	int count;
	struct sockaddr_storage addresses[16];
};

static void DNSSD_API gotAddress(DNSServiceRef service, DNSServiceFlags flags, uint32_t interface,
	DNSServiceErrorType error, const char *host, const struct sockaddr *address, uint32_t ttl, void *context) {
	struct lookup *lookup = context;
	lookup->error = error;
	if (!error && address && (flags & kDNSServiceFlagsAdd) && lookup->count < 16)
		memcpy(&lookup->addresses[lookup->count++], address, address->sa_len);
	lookup->done = !(flags & kDNSServiceFlagsMoreComing);
}

static struct lookup *startLookup(uint32_t interface, DNSServiceProtocol family, const char *host, DNSServiceErrorType *error) {
	struct lookup *lookup = calloc(1, sizeof(*lookup));
	// ReturnIntermediates reports a missing name or family instead of waiting for one to appear.
	*error = DNSServiceGetAddrInfo(&lookup->service, kDNSServiceFlagsReturnIntermediates,
		interface, family, host, gotAddress, lookup);
	if (*error) {
		free(lookup);
		return NULL;
	}
	return lookup;
}

static DNSServiceErrorType waitLookup(struct lookup *lookup, int milliseconds) {
	struct pollfd ready = { .fd = DNSServiceRefSockFD(lookup->service), .events = POLLIN };
	return poll(&ready, 1, milliseconds) > 0 ? DNSServiceProcessResult(lookup->service) : kDNSServiceErr_NoError;
}

static void endLookup(struct lookup *lookup) {
	DNSServiceRefDeallocate(lookup->service);
	free(lookup);
}
*/
import "C"

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"os"
	"syscall"
	"time"
	"unsafe"
)

// Watch reports the current path before it returns, and again after each macOS
// network change until ctx ends. The channel closes after the last report.
func Watch(ctx context.Context, iface string, needResolver bool, report func(Path, error)) (<-chan struct{}, error) {
	reader, writer, err := os.Pipe()
	if err != nil {
		return nil, err
	}
	fd := writer.Fd()
	_ = syscall.SetNonblock(int(fd), true)
	var queue C.dispatch_queue_t
	store := C.openStore(C.int(fd), &queue)
	if store == 0 {
		_ = reader.Close()
		_ = writer.Close()
		return nil, errors.New("cannot open the macOS network configuration store")
	}
	report(current(store, iface, needResolver))

	done := make(chan struct{})
	stop := context.AfterFunc(ctx, func() { _ = reader.SetReadDeadline(time.Now()) })
	go func() {
		defer close(done)
		defer reader.Close()
		defer writer.Close()
		defer C.closeStore(store, queue)
		defer stop()
		wake := make([]byte, 64)
		for {
			if _, err := reader.Read(wake); err != nil || ctx.Err() != nil {
				return
			}
			report(current(store, iface, needResolver))
		}
	}()
	return done, nil
}

func current(store C.SCDynamicStoreRef, iface string, needResolver bool) (Path, error) {
	values := C.copyRecords(store)
	if values == 0 {
		return Path{}, errors.New("cannot read the macOS network configuration")
	}
	defer C.CFRelease(C.CFTypeRef(values))
	entries, _ := goValue(C.CFTypeRef(values)).(map[string]any)
	path, err := choose(entries, iface, needResolver)
	if err != nil {
		return Path{}, err
	}
	device, err := net.InterfaceByName(path.Interface)
	if err != nil {
		return Path{}, fmt.Errorf("interface %s: %w", path.Interface, err)
	}
	path.Index = device.Index
	return path, nil
}

// goValue converts the property list types that choose reads.
func goValue(value C.CFTypeRef) any {
	switch C.CFGetTypeID(value) {
	case C.CFStringGetTypeID():
		text := C.CFStringRef(value)
		buffer := make([]byte, C.CFStringGetMaximumSizeForEncoding(C.CFStringGetLength(text), C.kCFStringEncodingUTF8)+1)
		if C.CFStringGetCString(text, (*C.char)(unsafe.Pointer(&buffer[0])), C.CFIndex(len(buffer)), C.kCFStringEncodingUTF8) == 0 {
			return nil
		}
		return C.GoString((*C.char)(unsafe.Pointer(&buffer[0])))
	case C.CFArrayGetTypeID():
		array := C.CFArrayRef(value)
		items := make([]any, C.CFArrayGetCount(array))
		for i := range items {
			items[i] = goValue(C.CFTypeRef(C.CFArrayGetValueAtIndex(array, C.CFIndex(i))))
		}
		return items
	case C.CFDictionaryGetTypeID():
		dictionary := C.CFDictionaryRef(value)
		count := int(C.CFDictionaryGetCount(dictionary))
		entries := make(map[string]any, count)
		if count == 0 {
			return entries
		}
		keys, values := make([]C.CFTypeRef, count), make([]C.CFTypeRef, count)
		C.CFDictionaryGetKeysAndValues(dictionary, (*unsafe.Pointer)(unsafe.Pointer(&keys[0])), (*unsafe.Pointer)(unsafe.Pointer(&values[0])))
		for i, key := range keys {
			if name, ok := goValue(key).(string); ok {
				entries[name] = goValue(values[i])
			}
		}
		return entries
	}
	return nil
}

// Lookup resolves host on this path only. The system resolver sends the query,
// so it works where local network privacy blocks a direct socket to the server.
func (p Path) Lookup(ctx context.Context, host string) ([]netip.Addr, error) {
	ctx, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()
	type answer struct {
		addresses []netip.Addr
		err       error
	}
	ask := func(available bool, family C.DNSServiceProtocol) <-chan answer {
		result := make(chan answer, 1)
		if !available {
			result <- answer{}
			return result
		}
		go func() {
			addresses, err := lookup(ctx, p.Index, family, host)
			result <- answer{addresses, err}
		}()
		return result
	}
	ipv4 := ask(p.IPv4, C.kDNSServiceProtocol_IPv4)
	ipv6 := ask(p.IPv6, C.kDNSServiceProtocol_IPv6)
	first, second := <-ipv4, <-ipv6
	addresses := append(first.addresses, second.addresses...)
	if len(addresses) == 0 {
		return nil, errors.Join(first.err, second.err)
	}
	return addresses, nil
}

func lookup(ctx context.Context, index int, family C.DNSServiceProtocol, host string) ([]netip.Addr, error) {
	name := C.CString(host)
	defer C.free(unsafe.Pointer(name))
	var code C.DNSServiceErrorType
	query := C.startLookup(C.uint32_t(index), family, name, &code)
	if query == nil {
		return nil, fmt.Errorf("system resolver error %d", code)
	}
	defer C.endLookup(query)
	for !query.done {
		if ctx.Err() != nil {
			return nil, fmt.Errorf("no answer from the network's DNS server: %w", ctx.Err())
		}
		if code := C.waitLookup(query, 100); code != C.kDNSServiceErr_NoError {
			return nil, fmt.Errorf("system resolver error %d", code)
		}
	}
	switch query.error {
	case C.kDNSServiceErr_NoError, C.kDNSServiceErr_NoSuchRecord, C.kDNSServiceErr_NoSuchName:
	default:
		return nil, fmt.Errorf("system resolver error %d", query.error)
	}
	var addresses []netip.Addr
	for i := range query.addresses[:query.count] {
		switch raw := unsafe.Pointer(&query.addresses[i]); query.addresses[i].ss_family {
		case syscall.AF_INET:
			addresses = append(addresses, netip.AddrFrom4((*syscall.RawSockaddrInet4)(raw).Addr))
		case syscall.AF_INET6:
			addresses = append(addresses, netip.AddrFrom16((*syscall.RawSockaddrInet6)(raw).Addr))
		}
	}
	return addresses, nil
}
