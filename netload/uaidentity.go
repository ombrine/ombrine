package netload

import (
	"context"
	"net/url"
	"runtime"
	"strconv"
	"strings"
	"sync"

	"browser/internal/androidenv"
	"browser/internal/brand"
	"browser/internal/iosenv"
)

// Browser identities: the browser and operating system the browser
// presents itself as, for sites that break with one of them (about:settings
// "Site compatibility", the site information popup, -ua on the command
// line).
//
// An identity changes only what identifies the browser: the User-Agent
// header and navigator.userAgent, the navigator fields that go with it
// (appVersion, platform, vendor, oscpu, productSub, maxTouchPoints on
// mobile systems), navigator.userAgentData and the Sec-CH-UA* client hints
// (Chromium identities only), the Fetch Metadata headers, and the Accept,
// Accept-Language and Accept-Encoding formats of the browser named. The
// engine, TLS, cookies, CORS and every security check stay the same.
//
// The default (Automatic) is the Firefox-compatible string for this
// device's system (Windows, macOS, Linux or Android) with the product
// token appended (Ombrine/<major.minor>), and Firefox's headers and
// navigator shape (no Sec-CH-UA* client hints, no navigator.userAgentData,
// Firefox Accept/Accept-Language, navigator.oscpu/productSub/vendor). The
// other identities use the named browser's current format with no product
// token.
//
// Combinations offered are the ones that exist: Safari only on macOS and
// iOS, the product's own string not on iOS (there is no iOS build yet;
// Firefox on iOS is WebKit-based, so the iOS app work decides later), and
// the command-line tools (curl, wget) without an operating system. Every
// browser on iOS is WebKit, so Chrome, Edge and Firefox on iOS have no
// client hints and Apple's navigator values. A mobile system implies a
// mobile string; Desktop site (the Android app) turns Android into Linux
// and iOS into macOS, as the mobile browsers do.

// UAVersions are the versions claimed by the identities whose versions do
// not follow ChromeMajor (Chrome and Edge do). Update them with the stable
// releases: Firefox from https://whattrainisitnow.com/release/ (major.0),
// Safari from Apple's Safari release notes (major.minor of the latest
// stable release; SafariIOSFrozen is the frozen "iPhone OS" token Safari
// 26 and later report, see WebKit's UserAgentIOS.cpp), curl from
// https://curl.se/docs/releases.html and wget from
// https://ftp.gnu.org/gnu/wget/ (wget 1.x, not wget2). Prefer a release
// that has been out a few weeks over one days old: an unreleased or brand
// new version is rarer than one a little behind. Last updated 2026-12-24.
var UAVersions = struct {
	Firefox         string // "162.0"
	Safari          string // "27.1"
	SafariIOSFrozen string // "18_7"
	Curl            string // "8.24.0"
	Wget            string // "1.25.0"
}{
	Firefox:         "162.0",
	Safari:          "27.1",
	SafariIOSFrozen: "18_7",
	Curl:            "8.24.0",
	Wget:            "1.25.0",
}

// UABrowser is the browser part of an identity.
type UABrowser string

// UABrowser values ("" is Automatic: the product's own string).
const (
	UABrowserAuto    UABrowser = ""
	UABrowserChrome  UABrowser = "chrome"
	UABrowserEdge    UABrowser = "edge"
	UABrowserFirefox UABrowser = "firefox"
	UABrowserSafari  UABrowser = "safari"
	UABrowserCurl    UABrowser = "curl"
	UABrowserWget    UABrowser = "wget"
)

// UABrowsers lists the browser choices in menu order.
var UABrowsers = []UABrowser{UABrowserAuto, UABrowserChrome, UABrowserEdge, UABrowserFirefox, UABrowserSafari, UABrowserCurl, UABrowserWget}

// IsTool reports whether b is a command-line tool (no operating system).
func (b UABrowser) IsTool() bool { return b == UABrowserCurl || b == UABrowserWget }

// UAOS is the operating system part of an identity.
type UAOS string

// UAOS values ("" is Automatic: this device's system).
const (
	UAOSAuto    UAOS = ""
	UAOSWindows UAOS = "windows"
	UAOSMacOS   UAOS = "macos"
	UAOSLinux   UAOS = "linux"
	UAOSAndroid UAOS = "android"
	UAOSIOS     UAOS = "ios"
)

// UAOSes lists the system choices in menu order.
var UAOSes = []UAOS{UAOSAuto, UAOSWindows, UAOSMacOS, UAOSLinux, UAOSAndroid, UAOSIOS}

// Mobile reports whether o is a mobile system.
func (o UAOS) Mobile() bool { return o == UAOSAndroid || o == UAOSIOS }

// UAIdentity is a browser identity. The zero value is Automatic.
type UAIdentity struct {
	Browser UABrowser
	OS      UAOS
}

// IsAuto reports whether id is the default identity.
func (id UAIdentity) IsAuto() bool { return id == UAIdentity{} }

// String is the identity's name: "auto", "chrome-windows", "firefox-auto",
// "auto-linux", "curl", "wget" (ParseUAIdentity reads it back).
func (id UAIdentity) String() string {
	if id.IsAuto() {
		return "auto"
	}
	if id.Browser.IsTool() {
		return string(id.Browser)
	}
	b, o := string(id.Browser), string(id.OS)
	if b == "" {
		b = "auto"
	}
	if o == "" {
		o = "auto"
	}
	return b + "-" + o
}

// DeviceUAOS is the operating system of this device as an identity sees
// it: Android under the Android app, iOS under the iOS app, else the
// build's GOOS.
func DeviceUAOS() UAOS {
	if androidenv.Active() {
		return UAOSAndroid
	}
	if iosenv.Active() {
		return UAOSIOS
	}
	return uaOSOfGOOS(runtime.GOOS)
}

func uaOSOfGOOS(goos string) UAOS {
	switch goos {
	case "windows":
		return UAOSWindows
	case "darwin":
		return UAOSMacOS
	case "android":
		return UAOSAndroid
	case "ios":
		return UAOSIOS
	}
	return UAOSLinux
}

// ParseUAIdentity parses an identity name: "auto" (or "", "default",
// "ombrine"), a browser ("chrome", "edge", "firefox", "safari" with this
// device's system), a system ("windows", "macos", "linux", "android",
// "ios" with the default browser), "browser-system" ("chrome-windows",
// "safari-ios", "firefox-auto"), "curl" or "wget". Case and spaces are
// ignored; "mac", "osx", "win", "iphone" are accepted as systems. ok is
// false for an unknown name or a combination that does not exist on any
// device (see Valid).
func ParseUAIdentity(s string) (id UAIdentity, ok bool) {
	s = strings.ToLower(strings.TrimSpace(s))
	if len(s) > 64 {
		return UAIdentity{}, false
	}
	bs, os, two := strings.Cut(s, "-")
	if !two {
		if b, ok := parseUABrowser(s); ok {
			id.Browser = b
		} else if o, ok := parseUAOS(s); ok {
			id.OS = o
		} else {
			return UAIdentity{}, false
		}
	} else {
		b, ok1 := parseUABrowser(bs)
		o, ok2 := parseUAOS(os)
		if !ok1 || !ok2 {
			return UAIdentity{}, false
		}
		id = UAIdentity{b, o}
	}
	if id.Browser.IsTool() {
		if id.OS != UAOSAuto {
			return UAIdentity{}, false
		}
	}
	if !id.possible() {
		return UAIdentity{}, false
	}
	return id, true
}

func parseUABrowser(s string) (UABrowser, bool) {
	switch s {
	case "", "auto", "default", "automatic", brand.ID:
		return UABrowserAuto, true
	case "chrome", "edge", "firefox", "safari", "curl", "wget":
		return UABrowser(s), true
	}
	return "", false
}

func parseUAOS(s string) (UAOS, bool) {
	switch s {
	case "auto", "":
		return UAOSAuto, true
	case "windows", "win":
		return UAOSWindows, true
	case "macos", "mac", "osx", "darwin":
		return UAOSMacOS, true
	case "linux":
		return UAOSLinux, true
	case "android":
		return UAOSAndroid, true
	case "ios", "iphone":
		return UAOSIOS, true
	}
	return "", false
}

// possible reports whether the combination exists on some device (an
// Automatic system counts as possible: Valid decides on a device).
func (id UAIdentity) possible() bool {
	if id.OS == UAOSAuto {
		return true
	}
	return uaCombo(id.Browser, id.OS)
}

// uaCombo reports whether browser b exists on system o.
func uaCombo(b UABrowser, o UAOS) bool {
	switch b {
	case UABrowserSafari:
		return o == UAOSMacOS || o == UAOSIOS
	case UABrowserAuto:
		return true
	case UABrowserCurl, UABrowserWget:
		return o == UAOSAuto
	}
	return true
}

// Valid reports whether id can be used on a device whose system is dev
// (DeviceUAOS): its Automatic system is resolved to dev first.
func (id UAIdentity) Valid(dev UAOS) bool {
	if id.Browser.IsTool() {
		return id.OS == UAOSAuto
	}
	o := id.OS
	if o == UAOSAuto {
		o = dev
	}
	return uaCombo(id.Browser, o)
}

// ValidUAIdentities lists the identities offered on a device whose system
// is dev, in menu order (Automatic first).
func ValidUAIdentities(dev UAOS) []UAIdentity {
	var out []UAIdentity
	for _, b := range UABrowsers {
		if b.IsTool() {
			out = append(out, UAIdentity{Browser: b})
			continue
		}
		for _, o := range UAOSes {
			if id := (UAIdentity{b, o}); id.Valid(dev) {
				out = append(out, id)
			}
		}
	}
	return out
}

// UAFamily is the engine family a UA string claims.
type UAFamily uint8

const (
	UAFamilyOther    UAFamily = iota // a custom string of no known family
	UAFamilyChromium                 // Chrome, Edge, custom "Chrome/" strings
	UAFamilyGecko                    // Firefox (not on iOS) and the default identity
	UAFamilyWebKit                   // Safari and every iOS browser
	UAFamilyTool                     // curl, wget
)

// UAProfile is everything that follows from a UA string: the headers that
// identify the browser and the navigator values. UAProfileOf returns it
// for any string; identities give exact profiles. Shared: do not modify.
type UAProfile struct {
	UA       string
	Identity UAIdentity // the identity whose string UA is (zero for a custom string)
	Exact    bool       // UA is an identity's string
	Family   UAFamily
	OS       UAOS // the system UA claims ("" when it names none)
	Mobile   bool

	// ClientHints: Sec-CH-UA* headers, Accept-CH and Critical-CH, and
	// navigator.userAgentData (Chromium only). Brands and FullBrands are
	// the brand list with major and full versions, CHPlatform the
	// Sec-CH-UA-Platform value, FullVersion Sec-CH-UA-Full-Version.
	ClientHints bool
	Brands      []UABrand
	FullBrands  []UABrand
	CHPlatform  string
	FullVersion string

	// FetchMetadata: Sec-Fetch-* and Upgrade-Insecure-Requests (every
	// current browser; not the command-line tools).
	FetchMetadata bool

	// navigator values
	NavPlatform string // navigator.platform
	Vendor      string // navigator.vendor
	OSCPU       string // navigator.oscpu (HasOSCPU: Firefox, and custom non-Chromium strings)
	HasOSCPU    bool
	AppVersion  string // navigator.appVersion
	ProductSub  string // navigator.productSub
	TouchPoints int    // the least navigator.maxTouchPoints the system implies (mobile: 5)

	accept    map[Destination]string // nil: the default (acceptFor)
	acceptAll string                 // the value for destinations not in accept ("" with accept nil)
	langFmt   uaLangFormat
	encoding  string // Accept-Encoding ("" none); "-" the default
}

type uaLangFormat uint8

const (
	uaLangChromium uaLangFormat = iota // en-US,en;q=0.9 (the loader's default)
	uaLangGecko                        // en-US,en;q=0.5 (Firefox: 1 - i/n, one decimal)
	uaLangNone                         // not sent (curl, wget)
)

// Accept is the Accept header for a destination.
func (p *UAProfile) Accept(d Destination) string {
	if p == nil || (p.accept == nil && p.acceptAll == "") {
		return acceptFor(d)
	}
	if v, ok := p.accept[d]; ok {
		return v
	}
	return p.acceptAll
}

// AcceptEncoding is the Accept-Encoding header ("" = not sent).
func (p *UAProfile) AcceptEncoding(d Destination) string {
	if p == nil || p.encoding == "-" {
		return acceptEncodingFor(d)
	}
	return p.encoding
}

// AcceptLanguage formats langs (the loader's preferred languages) as this
// browser does ("" = not sent).
func (p *UAProfile) AcceptLanguage(langs []string, def string) string {
	if p == nil {
		return def
	}
	switch p.langFmt {
	case uaLangNone:
		return ""
	case uaLangGecko:
		return geckoAcceptLanguage(langs)
	}
	return def
}

// geckoAcceptLanguage is Firefox's Accept-Language: q = 1 - i/n rounded
// to one decimal (at most maxLanguages, fewer than ten, are sent).
func geckoAcceptLanguage(langs []string) string {
	n := min(len(langs), maxLanguages)
	var b strings.Builder
	for i := 0; i < n; i++ {
		if i > 0 {
			b.WriteByte(',')
		}
		b.WriteString(langs[i])
		if i > 0 {
			q := (20*(n-i) + n) / (2 * n) // round(10·(1 - i/n)), half up
			b.WriteString(";q=0." + strconv.Itoa(max(q, 1)))
		}
	}
	return b.String()
}

// Accept values of the browsers (current stable releases).
var (
	acceptChromium = map[Destination]string{
		DestDocument: "text/html,application/xhtml+xml,application/xml;q=0.9,image/avif,image/webp,image/apng,*/*;q=0.8,application/signed-exchange;v=b3;q=0.7",
		DestIframe:   "text/html,application/xhtml+xml,application/xml;q=0.9,image/avif,image/webp,image/apng,*/*;q=0.8,application/signed-exchange;v=b3;q=0.7",
		DestStyle:    "text/css,*/*;q=0.1",
		DestImage:    "image/avif,image/webp,image/apng,image/svg+xml,image/*,*/*;q=0.8",
	}
	acceptGecko = map[Destination]string{
		DestDocument: "text/html,application/xhtml+xml,application/xml;q=0.9,*/*;q=0.8",
		DestIframe:   "text/html,application/xhtml+xml,application/xml;q=0.9,*/*;q=0.8",
		DestStyle:    "text/css,*/*;q=0.1",
		DestImage:    "image/avif,image/webp,image/png,image/svg+xml,image/*;q=0.8,*/*;q=0.5",
		DestFont:     "application/font-woff2;q=1.0,application/font-woff;q=0.9,*/*;q=0.8",
		DestMedia:    "video/webm,video/ogg,video/*;q=0.9,application/ogg;q=0.7,audio/*;q=0.6,*/*;q=0.5",
	}
	acceptWebKit = map[Destination]string{
		DestDocument: "text/html,application/xhtml+xml,application/xml;q=0.9,*/*;q=0.8",
		DestIframe:   "text/html,application/xhtml+xml,application/xml;q=0.9,*/*;q=0.8",
		DestStyle:    "text/css,*/*;q=0.1",
		DestImage:    "image/webp,image/avif,image/jxl,image/heic,image/heic-sequence,video/*;q=0.8,image/png,image/svg+xml,image/*;q=0.8,*/*;q=0.5",
	}
	acceptTool = map[Destination]string{}
)

// chromiumBrands is Chromium's brand list for a major version (seed) and
// a brand, as GenerateBrandVersionList and
// GetGreasedUserAgentBrandVersion build it in
// components/embedder_support/user_agent_utils.cc: a permutation and a
// GREASE brand chosen by the major version.
func chromiumBrands(major int, brandName, version string) []UABrand {
	if major < 0 {
		major = 0
	}
	orders := [6][3]int{{0, 1, 2}, {0, 2, 1}, {1, 0, 2}, {1, 2, 0}, {2, 0, 1}, {2, 1, 0}}
	chars := []string{" ", "(", ":", "-", ".", "/", ")", ";", "=", "?", "_"}
	versions := []string{"8", "99", "24"}
	grease := UABrand{Brand: "Not" + chars[major%len(chars)] + "A" + chars[(major+1)%len(chars)] + "Brand", Version: versions[major%len(versions)]}
	chromium := UABrand{Brand: "Chromium", Version: version}
	out := make([]UABrand, 3)
	order := orders[major%6]
	out[order[0]] = grease
	out[order[1]] = chromium
	out[order[2]] = UABrand{Brand: brandName, Version: version}
	return out
}

// fullBrands is a brand list with full versions: the GREASE entry gets
// ".0.0.0" appended, the others full.
func fullBrands(bs []UABrand, full string) []UABrand {
	out := make([]UABrand, len(bs))
	for i, b := range bs {
		v := full
		if strings.HasPrefix(b.Brand, "Not") {
			v = b.Version + ".0.0.0"
		}
		out[i] = UABrand{Brand: b.Brand, Version: v}
	}
	return out
}

// Resolve builds the identity's profile. desktopSite turns a mobile
// system into the desktop one the mobile browsers use for "Desktop site"
// (Android: Linux, iOS: macOS). An identity not valid on this device
// resolves as Automatic.
func (id UAIdentity) Resolve(desktopSite bool) *UAProfile {
	return id.resolveOn(DeviceUAOS(), runtime.GOARCH, desktopSite)
}

func (id UAIdentity) resolveOn(dev UAOS, goarch string, desktopSite bool) *UAProfile {
	if !id.Valid(dev) {
		id = UAIdentity{}
	}
	o := id.OS
	if o == UAOSAuto && !id.Browser.IsTool() {
		o = dev
	}
	if desktopSite {
		switch o {
		case UAOSAndroid:
			o = UAOSLinux
		case UAOSIOS:
			o = UAOSMacOS
		}
		if !uaCombo(id.Browser, o) { // cannot happen with the table above
			o = UAOSLinux
		}
	}
	p := buildUAProfile(id.Browser, o, goarch)
	p.Identity = id
	return p
}

// goosOfUAOS maps a desktop system to the GOOS ChromeUA/BrowserUA take.
func goosOfUAOS(o UAOS) string {
	switch o {
	case UAOSWindows:
		return "windows"
	case UAOSMacOS:
		return "darwin"
	}
	return "linux"
}

const iosWebKit = "AppleWebKit/605.1.15 (KHTML, like Gecko)"

func iosPrefix() string {
	return "Mozilla/5.0 (iPhone; CPU iPhone OS " + UAVersions.SafariIOSFrozen + " like Mac OS X) " + iosWebKit
}

// buildUAProfile builds the exact profile of browser b on system o (o is
// resolved: never Automatic except for the tools).
func buildUAProfile(b UABrowser, o UAOS, goarch string) *UAProfile {
	major := ChromeMajor
	mi, _ := strconv.Atoi(major)
	full := major + ".0.0.0"
	ff := UAVersions.Firefox
	p := &UAProfile{Exact: true, OS: o, Mobile: o.Mobile(), ProductSub: "20030107", FetchMetadata: true, encoding: "-"}
	if p.Mobile {
		p.TouchPoints = 5
	}
	switch b {
	case UABrowserAuto:
		if o == UAOSIOS {
			webKitProfile(p, IOSUA())
			return p
		}
		firefoxProfile(p, o, goarch, true)
		return p
	case UABrowserChrome, UABrowserEdge:
		if o == UAOSIOS {
			ua := iosPrefix() + " CriOS/" + full + " Mobile/15E148 Safari/604.1"
			if b == UABrowserEdge {
				ua = iosPrefix() + " Version/" + safariMajor() + ".0 EdgiOS/" + full + " Mobile/15E148 Safari/604.1"
			}
			webKitProfile(p, ua)
			return p
		}
		ua := ChromeUA(goosOfUAOS(o))
		if o == UAOSAndroid {
			ua = AndroidChromeUA()
		}
		brandName := "Google Chrome"
		if b == UABrowserEdge {
			brandName = "Microsoft Edge"
			if o == UAOSAndroid {
				ua += " EdgA/" + full
			} else {
				ua += " Edg/" + full
			}
		}
		p.UA, p.Family = ua, UAFamilyChromium
		p.ClientHints = true
		p.Brands = chromiumBrands(mi, brandName, major)
		p.FullBrands = fullBrands(p.Brands, ChromeFullVersion)
		p.FullVersion = ChromeFullVersion
		p.CHPlatform = UAPlatformOf(ua)
		p.NavPlatform = NavigatorPlatformOf(ua, goarch)
		p.Vendor = "Google Inc."
		p.AppVersion = strings.TrimPrefix(ua, "Mozilla/")
		p.accept, p.acceptAll = acceptChromium, "*/*"
		p.encoding = "gzip, deflate, br, zstd"
		return p
	case UABrowserFirefox:
		if o == UAOSIOS {
			webKitProfile(p, iosPrefix()+" FxiOS/"+ff+" Mobile/15E148 Safari/605.1.15")
			return p
		}
		firefoxProfile(p, o, goarch, false)
		return p
	case UABrowserSafari:
		if o == UAOSIOS {
			webKitProfile(p, iosPrefix()+" Version/"+UAVersions.Safari+" Mobile/15E148 Safari/604.1")
		} else {
			webKitProfile(p, "Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) "+iosWebKit+" Version/"+UAVersions.Safari+" Safari/605.1.15")
		}
		return p
	case UABrowserCurl, UABrowserWget:
		ua := "curl/" + UAVersions.Curl
		p.encoding = ""
		if b == UABrowserWget {
			ua = "Wget/" + UAVersions.Wget
			p.encoding = "identity"
		}
		p.UA, p.Family, p.OS, p.Mobile, p.TouchPoints = ua, UAFamilyTool, UAOSAuto, false, 0
		p.FetchMetadata = false
		// navigator: no system named (platform and vendor empty);
		// appVersion is what follows the first "/", as Chromium
		// computes it for any string
		_, p.AppVersion, _ = strings.Cut(ua, "/")
		p.accept, p.acceptAll = acceptTool, "*/*"
		p.langFmt = uaLangNone
		return p
	}
	firefoxProfile(p, o, goarch, true)
	return p
}

// firefoxProfile fills p for a non-iOS Firefox identity, optionally
// appending ProductToken (the Automatic default).
func firefoxProfile(p *UAProfile, o UAOS, goarch string, withToken bool) {
	ff := UAVersions.Firefox
	var plat, oscpu, navPlat, appVer string
	gecko := "Gecko/20100101"
	linuxArch := "Linux x86_64"
	if goarch == "arm64" {
		linuxArch = "Linux aarch64"
	}
	switch o {
	case UAOSWindows:
		plat, oscpu, navPlat, appVer = "Windows NT 10.0; Win64; x64", "Windows NT 10.0; Win64; x64", "Win32", "5.0 (Windows)"
	case UAOSMacOS:
		plat, oscpu, navPlat, appVer = "Macintosh; Intel Mac OS X 10.15", "Intel Mac OS X 10.15", "MacIntel", "5.0 (Macintosh)"
	case UAOSAndroid:
		plat, oscpu, navPlat, appVer = "Android 10; Mobile", "Linux aarch64", "Linux aarch64", "5.0 (Android 10)"
		gecko = "Gecko/" + ff
	default:
		plat, oscpu, navPlat, appVer = "X11; "+linuxArch, linuxArch, linuxArch, "5.0 (X11)"
	}
	p.UA = "Mozilla/5.0 (" + plat + "; rv:" + ff + ") " + gecko + " Firefox/" + ff
	if withToken {
		p.UA += " " + ProductToken
	}
	p.Family = UAFamilyGecko
	p.NavPlatform, p.OSCPU, p.HasOSCPU, p.AppVersion = navPlat, oscpu, true, appVer
	p.ProductSub = "20100101"
	p.accept, p.acceptAll = acceptGecko, "*/*"
	p.langFmt = uaLangGecko
	p.encoding = "gzip, deflate, br, zstd"
}

func safariMajor() string {
	m, _, _ := strings.Cut(UAVersions.Safari, ".")
	return m
}

// webKitProfile fills p for a WebKit string (Safari, iOS browsers).
func webKitProfile(p *UAProfile, ua string) {
	p.UA, p.Family = ua, UAFamilyWebKit
	p.NavPlatform = "MacIntel"
	if p.OS == UAOSIOS {
		p.NavPlatform = "iPhone"
	}
	p.Vendor = "Apple Computer, Inc."
	p.AppVersion = strings.TrimPrefix(ua, "Mozilla/")
	p.accept, p.acceptAll = acceptWebKit, "*/*"
	p.encoding = "gzip, deflate, br"
}

// legacyUAProfile is the profile of a string that is not an identity's
// (the default, a custom -ua or Config.UserAgent): Chromium rules when it
// contains "Chrome/" (the product's brand list in Chromium's GREASE order
// for the string's major, the loader's default Accept formats), else no client hints and no Fetch Metadata, as before
// identities existed.
func legacyUAProfile(ua, goarch string) *UAProfile {
	p := &UAProfile{UA: ua, OS: UAOS(""), Mobile: UAMobile(ua), ProductSub: "20030107", encoding: "-",
		NavPlatform: NavigatorPlatformOf(ua, goarch), AppVersion: strings.TrimPrefix(ua, "Mozilla/")}
	switch UAPlatformOf(ua) {
	case "Windows":
		p.OS = UAOSWindows
	case "macOS":
		p.OS = UAOSMacOS
	case "Linux", "Chrome OS":
		p.OS = UAOSLinux
	case "Android":
		p.OS = UAOSAndroid
	case "iOS":
		p.OS = UAOSIOS
	}
	if !strings.Contains(ua, "Chrome/") {
		p.HasOSCPU, p.OSCPU = true, p.NavPlatform
		return p
	}
	major := ChromeMajorOf(ua)
	p.Family = UAFamilyChromium
	p.ClientHints, p.FetchMetadata = true, true
	p.Vendor = "Google Inc."
	p.CHPlatform = UAPlatformOf(ua)
	p.FullVersion = major + ".0.0.0"
	bs := UABrands
	if major != ChromeMajor {
		bs = defaultBrands(major)
	}
	for _, b := range bs {
		fv := b.Version + ".0.0.0"
		switch b.Brand {
		case "Chromium":
			fv = major + ".0.0.0"
		case brand.Name:
			fv = ProductVersion + ".0.0" // major.minor only (coarse)
		}
		p.Brands = append(p.Brands, b)
		p.FullBrands = append(p.FullBrands, UABrand{Brand: b.Brand, Version: fv})
	}
	return p
}

// uaProfiles caches profiles by string: every identity's (built once for
// this device) and the last custom strings seen.
var uaProfiles struct {
	once   sync.Once
	exact  map[string]*UAProfile
	mu     sync.Mutex
	custom map[string]*UAProfile
}

const maxCustomUAProfiles = 64

// UAProfileOf returns the profile of a UA string ("" = DefaultUserAgent):
// the identity's exact profile when ua is one's string, else the legacy
// rules (legacyUAProfile). Goroutine-safe; the result is shared.
func UAProfileOf(ua string) *UAProfile {
	if ua == "" {
		ua = DefaultUserAgent
	}
	uaProfiles.once.Do(func() {
		m := map[string]*UAProfile{}
		dev := DeviceUAOS()
		add := func(p *UAProfile) {
			if _, ok := m[p.UA]; !ok {
				m[p.UA] = p
			}
		}
		// Automatic first: the device's default string keeps the
		// Automatic identity
		for _, desk := range []bool{false, true} {
			add(UAIdentity{}.resolveOn(dev, runtime.GOARCH, desk))
		}
		for _, b := range UABrowsers {
			for _, o := range UAOSes {
				id := UAIdentity{b, o}
				if !id.Valid(UAOSLinux) && !id.Valid(UAOSMacOS) {
					continue
				}
				// resolve explicit systems the same on every device
				for _, desk := range []bool{false, true} {
					if o == UAOSAuto && !b.IsTool() {
						continue
					}
					add(id.resolveOn(dev, runtime.GOARCH, desk))
				}
			}
		}
		uaProfiles.exact = m
	})
	if p := uaProfiles.exact[ua]; p != nil {
		return p
	}
	uaProfiles.mu.Lock()
	defer uaProfiles.mu.Unlock()
	if p := uaProfiles.custom[ua]; p != nil {
		return p
	}
	p := legacyUAProfile(ua, runtime.GOARCH)
	if len(ua) <= 1024 {
		if uaProfiles.custom == nil || len(uaProfiles.custom) >= maxCustomUAProfiles {
			uaProfiles.custom = map[string]*UAProfile{}
		}
		uaProfiles.custom[ua] = p
	}
	return p
}

// UserAgentOf is the UA string of an identity on this device (Resolve's).
func UserAgentOf(id UAIdentity, desktopSite bool) string { return id.Resolve(desktopSite).UA }

type uaFuncCtxKey struct{}

// WithUserAgentFunc returns a context whose fetches ask f for their
// User-Agent with the request's top-level URL (the URL of each hop for a
// top-level navigation, so a redirect to another site gets that site's
// identity); "" from f keeps the loader's. A UA set with WithUserAgent
// wins. The engine passes its per-site identities this way.
func WithUserAgentFunc(ctx context.Context, f func(top *url.URL) string) context.Context {
	if f == nil {
		return ctx
	}
	return context.WithValue(ctx, uaFuncCtxKey{}, f)
}

// userAgentFor is the User-Agent of a request to u with context ctx.
func (l *Loader) userAgentFor(ctx context.Context, req *Request, u *url.URL) string {
	if ua, _ := ctx.Value(uaCtxKey{}).(string); ua != "" {
		return ua
	}
	if f, _ := ctx.Value(uaFuncCtxKey{}).(func(*url.URL) string); f != nil && req != nil {
		if top := chTopLevel(req, u); top != nil {
			if ua := f(top); ua != "" {
				return ua
			}
		}
	}
	return l.userAgent()
}

// UserAgentForContext is the User-Agent a fetch with context ctx to a
// top-level URL top would send with loader l (nil: the default).
func UserAgentForContext(ctx context.Context, l *Loader, top *url.URL) string {
	if l == nil {
		l = &Loader{}
	}
	return l.userAgentFor(ctx, &Request{Dest: DestDocument}, top)
}

// acceptLanguageFor is the Accept-Language a request with profile p sends
// ("" = none): the loader's value, reformatted for Firefox.
func (l *Loader) acceptLanguageFor(p *UAProfile) string {
	def := l.acceptLanguage()
	if p == nil || p.langFmt == uaLangChromium {
		return def
	}
	return p.AcceptLanguage(LanguagesOf(def), def)
}
