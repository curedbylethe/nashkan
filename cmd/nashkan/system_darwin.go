//go:build cgo

package main

/*
#cgo LDFLAGS: -framework SystemConfiguration -framework CoreFoundation
#include <SystemConfiguration/SystemConfiguration.h>
#include <launch.h>
#include <stdlib.h>

static SCDynamicStoreRef openStore(void) {
	const void *key = kSCDynamicStoreUseSessionKeys;
	const void *value = kCFBooleanTrue;
	CFDictionaryRef options = CFDictionaryCreate(NULL, &key, &value, 1,
		&kCFTypeDictionaryKeyCallBacks, &kCFTypeDictionaryValueCallBacks);
	SCDynamicStoreRef store = SCDynamicStoreCreateWithOptions(NULL, CFSTR("Nashkan"), options, NULL, NULL);
	CFRelease(options);
	return store;
}

static CFStringRef serviceKey(void) {
	return CFSTR("State:/Network/Service/F3790828-DCE3-44D3-A480-3ACE19E72757/Proxies");
}

static bool enabled(CFDictionaryRef proxies, CFStringRef key) {
	CFTypeRef value = CFDictionaryGetValue(proxies, key);
	int on = 0;
	return value && (CFGetTypeID(value) != CFNumberGetTypeID() ||
		!CFNumberGetValue(value, kCFNumberIntType, &on) || on != 0);
}

static bool proxyConflict(CFTypeRef value, CFStringRef ownPrefix) {
	if (CFGetTypeID(value) != CFDictionaryGetTypeID())
		return true;
	CFDictionaryRef proxies = value;
	const CFStringRef flags[] = {
		kSCPropNetProxiesHTTPEnable, kSCPropNetProxiesHTTPSEnable,
		kSCPropNetProxiesSOCKSEnable, kSCPropNetProxiesFTPEnable,
		kSCPropNetProxiesGopherEnable, kSCPropNetProxiesRTSPEnable,
		kSCPropNetProxiesProxyAutoDiscoveryEnable
	};
	for (size_t i = 0; i < sizeof(flags) / sizeof(flags[0]); i++) {
		if (enabled(proxies, flags[i]))
			return true;
	}
	if (!enabled(proxies, kSCPropNetProxiesProxyAutoConfigEnable))
		return false;
	CFTypeRef url = CFDictionaryGetValue(proxies, kSCPropNetProxiesProxyAutoConfigURLString);
	return !ownPrefix || !url || CFGetTypeID(url) != CFStringGetTypeID() || !CFStringHasPrefix(url, ownPrefix);
}

static void checkScoped(const void *key, const void *value, void *conflict) {
	if (proxyConflict(value, NULL))
		*(bool *)conflict = true;
}

static bool globalConflict(CFDictionaryRef proxies, CFStringRef ownPrefix) {
	if (proxyConflict(proxies, ownPrefix))
		return true;
	CFTypeRef scoped = CFDictionaryGetValue(proxies, CFSTR("__SCOPED__"));
	bool conflict = false;
	if (scoped) {
		if (CFGetTypeID(scoped) != CFDictionaryGetTypeID())
			return true;
		CFDictionaryApplyFunction(scoped, checkScoped, &conflict);
	}
	CFTypeRef supplemental = CFDictionaryGetValue(proxies, CFSTR("__SUPPLEMENTAL__"));
	if (supplemental) {
		if (CFGetTypeID(supplemental) != CFArrayGetTypeID())
			return true;
		for (CFIndex i = 0; i < CFArrayGetCount(supplemental); i++) {
			if (proxyConflict(CFArrayGetValueAtIndex(supplemental, i), ownPrefix))
				return true;
		}
	}
	return conflict;
}

struct scan {
	CFStringRef ownURL;
	CFStringRef ownPrefix;
	bool conflict;
	bool ownsKey;
};

static void checkProxyKey(const void *key, const void *value, void *context) {
	struct scan *scan = context;
	if (CFEqual(key, serviceKey())) {
		if (proxyConflict(value, scan->ownPrefix) ||
			!enabled(value, kSCPropNetProxiesProxyAutoConfigEnable)) {
			scan->conflict = true;
		} else {
			CFTypeRef url = CFDictionaryGetValue(value, kSCPropNetProxiesProxyAutoConfigURLString);
			scan->conflict |= !scan->ownURL || !url || !CFEqual(url, scan->ownURL);
		}
		scan->ownsKey = true;
	} else if (CFEqual(key, CFSTR("State:/Network/Global/Proxies"))) {
		if (globalConflict(value, scan->ownPrefix))
			scan->conflict = true;
	} else if (proxyConflict(value, NULL)) {
		scan->conflict = true;
	}
}

static const char *checkStore(SCDynamicStoreRef store, CFStringRef ownURL) {
	// The global view can hide a competing supplemental service behind ours.
	const void *pattern = CFSTR("^State:/Network/(Global|Service/[^/]+)/Proxies$");
	CFArrayRef patterns = CFArrayCreate(NULL, &pattern, 1, &kCFTypeArrayCallBacks);
	CFDictionaryRef values = SCDynamicStoreCopyMultiple(store, NULL, patterns);
	CFRelease(patterns);
	if (!values)
		return "cannot read macOS proxy configuration";
	struct scan scan = { .ownURL = ownURL };
	if (ownURL) {
		// Global proxy synthesis can lag a publication by one or more revisions.
		CFRange slash = CFStringFind(ownURL, CFSTR("/"), kCFCompareBackwards);
		scan.ownPrefix = CFStringCreateWithSubstring(NULL, ownURL, CFRangeMake(0, slash.location + 1));
	}
	CFDictionaryApplyFunction(values, checkProxyKey, &scan);
	CFRelease(values);
	if (scan.ownPrefix)
		CFRelease(scan.ownPrefix);
	if (scan.conflict)
		return "another macOS proxy, PAC or auto-discovery configuration is active";
	if (ownURL && !scan.ownsKey)
		return "macOS removed the temporary PAC entry";
	return NULL;
}

static bool publishPAC(SCDynamicStoreRef store, CFStringRef url, bool update) {
	const void *empty = CFSTR("");
	CFArrayRef domains = CFArrayCreate(NULL, &empty, 1, &kCFTypeArrayCallBacks);
	int one = 1;
	CFNumberRef enabled = CFNumberCreate(NULL, kCFNumberIntType, &one);
	const void *keys[] = { CFSTR("SupplementalMatchDomains"),
		kSCPropNetProxiesProxyAutoConfigEnable, kSCPropNetProxiesProxyAutoConfigURLString };
	const void *values[] = { domains, enabled, url };
	CFDictionaryRef entry = CFDictionaryCreate(NULL, keys, values, 3,
		&kCFTypeDictionaryKeyCallBacks, &kCFTypeDictionaryValueCallBacks);
	bool ok = update ? SCDynamicStoreSetValue(store, serviceKey(), entry) :
		SCDynamicStoreAddTemporaryValue(store, serviceKey(), entry);
	CFRelease(entry);
	CFRelease(enabled);
	CFRelease(domains);
	return ok;
}

static bool isActiveUser(SCDynamicStoreRef store, uid_t uid) {
	uid_t active = 0;
	CFStringRef name = SCDynamicStoreCopyConsoleUser(store, &active, NULL);
	if (!name)
		return false;
	CFRelease(name);
	return active == uid;
}

static CFStringRef pacString(const char *url) {
	return CFStringCreateWithCString(NULL, url, kCFStringEncodingASCII);
}
*/
import "C"

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"os/signal"
	"os/user"
	"path/filepath"
	"regexp"
	"strconv"
	"syscall"
	"time"
	"unsafe"

	"github.com/curedbylethe/nashkan/internal/proxy"
)

const publisherTimeout = 4 * time.Second

var systemPACURL = regexp.MustCompile(`\Ahttp://127\.0\.0\.1:([1-9][0-9]{0,4})/pac/[A-Z2-7]{26,64}/[1-9][0-9]{0,19}\.pac\z`)

func runSystem(ctx context.Context, out, errOut io.Writer, rulesPath, iface, resolver string, port uint16) error {
	uid, err := strconv.ParseUint(os.Getenv("SUDO_UID"), 10, 32)
	if os.Geteuid() != 0 || err != nil || uid == 0 {
		return errors.New("run nashkan system with sudo from a non-root account")
	}
	account, err := user.LookupId(strconv.FormatUint(uid, 10))
	if err != nil {
		return err
	}
	gid, err := strconv.ParseUint(account.Gid, 10, 32)
	if err != nil || gid == 0 {
		return errors.New("the sudo account must have a non-root primary group")
	}
	if rulesPath == "" {
		rulesPath = filepath.Join(account.HomeDir, "Library", "Application Support", "Nashkan", "rules.json")
	}
	store := C.openStore()
	if store == 0 {
		return errors.New("cannot open the macOS proxy store")
	}
	if conflict := C.checkStore(store, 0); conflict != nil {
		C.CFRelease(C.CFTypeRef(store))
		return errors.New(C.GoString(conflict))
	}

	cmd, channel, err := startSystemWorker(out, errOut, account, uint32(uid), uint32(gid), rulesPath, iface, resolver, port)
	if err != nil {
		C.CFRelease(C.CFTypeRef(store))
		return err
	}
	stop := context.AfterFunc(ctx, func() { _ = channel.Close() })
	defer stop()

	var current string
	var currentURL C.CFStringRef
	err = awaitPAC(channel, func(pacURL string) error {
		if conflict := C.checkStore(store, currentURL); conflict != nil {
			return errors.New(C.GoString(conflict))
		}
		if current == pacURL {
			return nil
		}
		raw := C.CString(pacURL)
		url := C.pacString(raw)
		C.free(unsafe.Pointer(raw))
		if !C.publishPAC(store, url, currentURL != 0) {
			C.CFRelease(C.CFTypeRef(url))
			return errors.New("cannot publish the temporary macOS PAC")
		}
		if currentURL != 0 {
			C.CFRelease(C.CFTypeRef(currentURL))
		}
		current, currentURL = pacURL, url
		return nil
	}, func() {
		// Release the session before waiting for the worker. configd also releases it on SIGKILL.
		C.CFRelease(C.CFTypeRef(store))
		if currentURL != 0 {
			C.CFRelease(C.CFTypeRef(currentURL))
		}
	})
	_ = channel.Close()
	timer := time.AfterFunc(publisherTimeout, func() { _ = cmd.Process.Kill() })
	defer timer.Stop()
	workerErr := cmd.Wait()
	if ctx.Err() != nil {
		return nil
	}
	if errors.Is(err, io.EOF) {
		if workerErr != nil {
			return fmt.Errorf("browser proxy stopped: %w", workerErr)
		}
		return errors.New("browser proxy stopped")
	}
	return err
}

func startSystemWorker(out, errOut io.Writer, account *user.User, uid, gid uint32, path, iface, resolver string, port uint16) (*exec.Cmd, net.Conn, error) {
	exe, err := os.Executable()
	if err != nil {
		return nil, nil, err
	}
	fds, err := syscall.Socketpair(syscall.AF_UNIX, syscall.SOCK_STREAM, 0)
	if err != nil {
		return nil, nil, err
	}
	for _, fd := range fds {
		syscall.CloseOnExec(fd)
	}
	parent := os.NewFile(uintptr(fds[0]), "system publisher channel")
	defer parent.Close()
	child := os.NewFile(uintptr(fds[1]), "system worker channel")
	defer child.Close()
	conn, err := net.FileConn(parent)
	if err != nil {
		return nil, nil, err
	}
	cmd := exec.Command(exe, systemWorkerCommand, path, iface, resolver, strconv.Itoa(int(port)))
	cmd.ExtraFiles = []*os.File{child}
	cmd.Env = []string{"HOME=" + account.HomeDir, "USER=" + account.Username}
	cmd.Stdout, cmd.Stderr = out, errOut
	cmd.SysProcAttr = &syscall.SysProcAttr{
		Credential: &syscall.Credential{Uid: uid, Gid: gid, Groups: []uint32{gid}},
	}
	if err := cmd.Start(); err != nil {
		_ = conn.Close()
		return nil, nil, err
	}
	return cmd, conn, nil
}

func awaitPAC(conn net.Conn, publish func(string) error, withdraw func()) error {
	defer withdraw()
	input := bufio.NewReaderSize(conn, 256)
	for {
		_ = conn.SetDeadline(time.Now().Add(publisherTimeout))
		url, err := input.ReadSlice('\n')
		if err != nil {
			return fmt.Errorf("PAC publisher channel: %w", err)
		}
		pacURL := string(url[:len(url)-1])
		parts := systemPACURL.FindStringSubmatch(pacURL)
		if parts == nil {
			return errors.New("invalid loopback PAC address from worker")
		}
		if _, err := strconv.ParseUint(parts[1], 10, 16); err != nil {
			return errors.New("invalid loopback PAC port from worker")
		}
		if err := publish(pacURL); err != nil {
			return err
		}
		if _, err := conn.Write([]byte{1}); err != nil {
			return fmt.Errorf("acknowledge PAC publication: %w", err)
		}
	}
}

func readPublisher(ctx context.Context, conn net.Conn, cancel context.CancelFunc) <-chan struct{} {
	acks := make(chan struct{})
	go func() {
		defer close(acks)
		defer cancel()
		var ack [1]byte
		for {
			if _, err := io.ReadFull(conn, ack[:]); err != nil || ack[0] != 1 {
				return
			}
			select {
			case acks <- struct{}{}:
			case <-ctx.Done():
				return
			}
		}
	}()
	return acks
}

func systemWorker(args []string) error {
	if os.Geteuid() == 0 || len(args) != 4 {
		return errors.New("system worker requires an invoking-user process and publisher channel")
	}
	port, err := strconv.ParseUint(args[3], 10, 16)
	if err != nil {
		return err
	}
	fd := os.NewFile(3, "system worker channel")
	if fd == nil {
		return errors.New("missing system publisher channel")
	}
	conn, err := net.FileConn(fd)
	_ = fd.Close()
	if err != nil {
		return err
	}
	defer conn.Close()
	signalCtx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	ctx, cancel := context.WithCancel(signalCtx)
	defer cancel()
	acks := readPublisher(ctx, conn, cancel)
	var announced bool
	return proxy.ServeSystemContext(ctx, args[0], args[1], args[2], uint16(port), func(pacURL string) error {
		_ = conn.SetDeadline(time.Now().Add(publisherTimeout))
		if _, err := io.WriteString(conn, pacURL+"\n"); err != nil {
			return fmt.Errorf("system publisher disconnected: %w", err)
		}
		select {
		case _, ok := <-acks:
			if !ok {
				return errors.New("system publisher withdrew the PAC")
			}
		case <-ctx.Done():
			return ctx.Err()
		}
		if !announced {
			fmt.Fprintln(os.Stdout, "Nashkan published a temporary device-wide PAC for enabled HTTPS sites. Press Ctrl-C to stop.")
			fmt.Fprintln(os.Stdout, "A site can see the VPN address while Nashkan is stopped, during a PAC failure, on Firefox's first request after enabling, or in a page that was already open. Open a new Safari window after enabling.")
			announced = true
		}
		return nil
	}, func() { _ = conn.Close() })
}

// pacEntry is the helper's macOS proxy entry for one user.
type pacEntry struct {
	uid     uint32
	store   C.SCDynamicStoreRef
	current string
	ref     C.CFStringRef
}

func (e *pacEntry) Publish(pacURL string) error {
	if e.store == 0 {
		if e.store = C.openStore(); e.store == 0 {
			return errors.New("cannot open the macOS proxy store")
		}
	}
	if !C.isActiveUser(e.store, C.uid_t(e.uid)) {
		return errors.New("another user is active on this Mac")
	}
	if conflict := C.checkStore(e.store, e.ref); conflict != nil {
		return errors.New(C.GoString(conflict))
	}
	if e.current == pacURL {
		return nil
	}
	raw := C.CString(pacURL)
	defer C.free(unsafe.Pointer(raw))
	ref := C.pacString(raw)
	if !C.publishPAC(e.store, ref, e.ref != 0) {
		C.CFRelease(C.CFTypeRef(ref))
		return errors.New("cannot publish the temporary macOS PAC")
	}
	if e.ref != 0 {
		C.CFRelease(C.CFTypeRef(e.ref))
	}
	e.current, e.ref = pacURL, ref
	return nil
}

// Withdraw ends the store session, which removes the entry. The next Publish
// opens a new session, so it also recovers from a restart of configd.
func (e *pacEntry) Withdraw() {
	if e.store != 0 {
		C.CFRelease(C.CFTypeRef(e.store))
	}
	if e.ref != 0 {
		C.CFRelease(C.CFTypeRef(e.ref))
	}
	*e = pacEntry{uid: e.uid}
}

const hasHelper = true

// runHelper serves the socket that launchd holds for the user in args.
func runHelper(args []string) error {
	if os.Geteuid() != 0 || len(args) != 1 {
		return errors.New("only macOS starts the helper; run nashkan setup")
	}
	uid, err := strconv.ParseUint(args[0], 10, 32)
	if err != nil || uid == 0 {
		return errors.New("the helper needs a non-root user")
	}
	name := C.CString(helperSocketName)
	defer C.free(unsafe.Pointer(name))
	var fds *C.int
	var count C.size_t
	if code := C.launch_activate_socket(name, &fds, &count); code != 0 {
		return fmt.Errorf("get the helper socket: %w", syscall.Errno(code))
	}
	defer C.free(unsafe.Pointer(fds))
	if count != 1 {
		return fmt.Errorf("expected one helper socket, got %d", count)
	}
	file := os.NewFile(uintptr(*fds), "helper socket")
	ln, err := net.FileListener(file)
	_ = file.Close()
	if err != nil {
		return err
	}
	listener, ok := ln.(*net.UnixListener)
	if !ok {
		return errors.New("the helper socket is not a Unix socket")
	}
	return proxy.ServeHelper(listener, uint32(uid), helperIdle, &pacEntry{uid: uint32(uid)})
}
