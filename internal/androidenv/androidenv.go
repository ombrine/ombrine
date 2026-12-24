// Package androidenv describes the Android environment the browser runs
// in when the Java shell (android/shell) starts it as a child process.
//
// The shell passes its facts in environment variables at exec time (the
// contract is in android/PROTOCOL.md, "Environment"); later changes, such
// as a new network's DNS servers, arrive over the shell socket and are
// stored here by platform/android. Packages that behave differently on
// Android (netload, doh, gfx/text, internal/gctune, ui) ask this package
// rather than testing runtime.GOOS: the x86_64 Android build is a
// GOOS=linux binary, since android/amd64 needs cgo.
//
// Nothing here talks to the shell. Without the shell (desktop builds,
// tests) Active reports false and every getter returns its zero value.
package androidenv

import (
	"net/netip"
	"os"
	"strconv"
	"strings"
	"sync"
)

// Environment variables set by the Java shell (android/PROTOCOL.md).
const (
	EnvSock       = "OMBRINE_ANDROID_SOCK" // shell socket path: its presence means "running under the shell"
	EnvSDK        = "OMBRINE_ANDROID_SDK"  // Build.VERSION.SDK_INT
	EnvDNS        = "OMBRINE_DNS"          // comma-separated DNS server IPs of the active network
	EnvPrivateDNS = "OMBRINE_PRIVATE_DNS"  // "off", "opportunistic" or "hostname:<name>"
	EnvMemClass   = "OMBRINE_MEMCLASS"     // ActivityManager.getMemoryClass(), MB
	EnvTotalRAM   = "OMBRINE_TOTAL_RAM"    // MemoryInfo.totalMem, MB
	EnvLowRAM     = "OMBRINE_LOW_RAM"      // ActivityManager.isLowRamDevice(): 1 or 0
	EnvLocales    = "OMBRINE_LOCALES"      // LocaleList as comma-separated BCP 47 tags
	EnvFilesDir   = "OMBRINE_FILES_DIR"    // Context.getFilesDir()
	EnvCacheDir   = "OMBRINE_CACHE_DIR"    // Context.getCacheDir()
)

var (
	activeOnce sync.Once
	active     bool
)

// Active reports whether the process runs under the Android shell.
func Active() bool {
	activeOnce.Do(func() { active = os.Getenv(EnvSock) != "" })
	return active
}

// SDK returns the Android API level, 0 when unknown or not on Android.
func SDK() int { return envInt(EnvSDK, 0, 1000) }

// MemoryClassMB returns the per-app memory class in MB (the Java heap
// limit, a good proxy for how much the system expects one app to use),
// 0 when unknown.
func MemoryClassMB() int { return envInt(EnvMemClass, 0, 1<<20) }

// TotalRAMMB returns the device's total RAM in MB, 0 when unknown.
func TotalRAMMB() int { return envInt(EnvTotalRAM, 0, 1<<24) }

// LowRAM reports ActivityManager.isLowRamDevice().
func LowRAM() bool { return Active() && os.Getenv(EnvLowRAM) == "1" }

// FilesDir and CacheDir return the app's private directories ("" when
// unknown).
func FilesDir() string { return cleanDir(os.Getenv(EnvFilesDir)) }
func CacheDir() string { return cleanDir(os.Getenv(EnvCacheDir)) }

// Locales returns the system's preferred locales (BCP 47), nil when
// unknown. They may change at run time (SetLocales).
func Locales() []string {
	mu.Lock()
	defer mu.Unlock()
	if locales == nil && Active() {
		locales = parseLocales(os.Getenv(EnvLocales))
	}
	return append([]string(nil), locales...)
}

// SetLocales records a locale change reported by the shell.
func SetLocales(l []string) {
	mu.Lock()
	locales = parseLocales(strings.Join(l, ","))
	mu.Unlock()
}

// PrivateDNSMode is Android's Private DNS (DNS over TLS) setting.
type PrivateDNSMode uint8

const (
	PrivateDNSOff           PrivateDNSMode = iota
	PrivateDNSOpportunistic                // "Automatic": DoT when the resolver offers it
	PrivateDNSStrict                       // "Private DNS provider hostname": DoT to PrivateDNSHost only
)

// Network is the DNS configuration of the active network.
type Network struct {
	DNS            []netip.Addr // the network's DNS servers (LinkProperties.getDnsServers), at most MaxDNSServers
	PrivateDNS     PrivateDNSMode
	PrivateDNSHost string // the strict-mode provider host name
	Metered        bool
}

// MaxDNSServers bounds Network.DNS.
const MaxDNSServers = 8

var (
	mu      sync.Mutex
	locales []string
	curNet  *Network
	netSubs []func(Network)
	netInit bool
)

// CurrentNetwork returns the active network's DNS configuration (zero
// when unknown or not on Android).
func CurrentNetwork() Network {
	mu.Lock()
	defer mu.Unlock()
	if !netInit {
		netInit = true
		if Active() {
			n := ParseNetwork(os.Getenv(EnvDNS), os.Getenv(EnvPrivateDNS))
			curNet = &n
		}
	}
	if curNet == nil {
		return Network{}
	}
	n := *curNet
	n.DNS = append([]netip.Addr(nil), n.DNS...)
	return n
}

// SetNetwork records a network change reported by the shell and calls
// the subscribers (on the caller's goroutine, outside the lock).
func SetNetwork(n Network) {
	if len(n.DNS) > MaxDNSServers {
		n.DNS = n.DNS[:MaxDNSServers]
	}
	n.DNS = append([]netip.Addr(nil), n.DNS...)
	mu.Lock()
	netInit = true
	curNet = &n
	subs := append(make([]func(Network), 0, len(netSubs)), netSubs...)
	mu.Unlock()
	for _, f := range subs {
		f(n)
	}
}

// OnNetworkChange registers fn, called after each SetNetwork (keep it
// short: it runs on the shell connection's goroutine).
func OnNetworkChange(fn func(Network)) {
	mu.Lock()
	netSubs = append(netSubs, fn)
	mu.Unlock()
}

// ParseNetwork parses the OMBRINE_DNS and OMBRINE_PRIVATE_DNS values.
// Invalid entries are skipped.
func ParseNetwork(dns, private string) Network {
	var n Network
	for _, s := range strings.Split(dns, ",") {
		if len(n.DNS) >= MaxDNSServers {
			break
		}
		s = strings.TrimSpace(s)
		if i := strings.IndexByte(s, '%'); i >= 0 {
			s = s[:i] // drop an IPv6 zone: link-local servers are reached through the default route
		}
		if a, err := netip.ParseAddr(s); err == nil && !a.IsUnspecified() {
			n.DNS = append(n.DNS, a.Unmap())
		}
	}
	switch {
	case private == "opportunistic":
		n.PrivateDNS = PrivateDNSOpportunistic
	case strings.HasPrefix(private, "hostname:"):
		h := strings.ToLower(strings.TrimSpace(private[len("hostname:"):]))
		if validHost(h) {
			n.PrivateDNS, n.PrivateDNSHost = PrivateDNSStrict, h
		}
	}
	return n
}

func validHost(h string) bool {
	if h == "" || len(h) > 253 {
		return false
	}
	for _, l := range strings.Split(h, ".") {
		if l == "" || len(l) > 63 {
			return false
		}
		for i := 0; i < len(l); i++ {
			c := l[i]
			if !(c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '-') {
				return false
			}
		}
	}
	return true
}

func parseLocales(s string) []string {
	var out []string
	for _, t := range strings.Split(s, ",") {
		t = strings.TrimSpace(t)
		if t == "" || len(t) > 35 || len(out) >= 16 {
			continue
		}
		ok := true
		for i := 0; i < len(t); i++ {
			c := t[i]
			if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '-') {
				ok = false
				break
			}
		}
		if ok {
			out = append(out, t)
		}
	}
	return out
}

func envInt(name string, def, max int) int {
	if !Active() {
		return def
	}
	v, err := strconv.Atoi(strings.TrimSpace(os.Getenv(name)))
	if err != nil || v < 0 || v > max {
		return def
	}
	return v
}

func cleanDir(d string) string {
	if !Active() || d == "" || d[0] != '/' || strings.IndexByte(d, 0) >= 0 || len(d) > 4096 {
		return ""
	}
	return d
}
