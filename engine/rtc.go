package engine

import (
	htmltemplate "html/template"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
	"sync"

	"browser/netload"
	"browser/profile"
	"browser/rtc"
	"browser/rtc/mdns"
	"browser/rtc/pc"
)

// WebRTC wiring for pages (webapi.RTCHost) and the about:settings section
// "Camera, microphone and WebRTC". Owner: PERM-UI (videoconferencing
// design, seat 14).
//
// Exposure (design b' "Exposure", decisions D3 and D5): RTCPeerConnection
// exists only while the WebRTC pref is on (off by default until the M2
// gate and a security review), only in documents with a non-opaque origin,
// and only in secure contexts unless the user allowed insecure ones
// (rtc.Prefs.AllowInsecureContexts, Chromium's behaviour). The network
// layer (rtc.Net) is installed by the embedder with SetRTCNet; without one
// the globals stay hidden.

var rtcGlobal struct {
	mu       sync.Mutex
	net      rtc.Net
	defaults rtc.Prefs // pages without a profile
	budget   *rtc.Budget
	mdns     *mdns.Conn // process-wide responder, opened with the first exposed Env
	override *rtc.Prefs // -webrtc flag
}

func init() { rtcGlobal.defaults = rtc.DefaultPrefs() }

// SetRTCNet installs the real network for peer connections (nil hides
// RTCPeerConnection again).
func SetRTCNet(n rtc.Net) {
	rtcGlobal.mu.Lock()
	rtcGlobal.net = n
	old := rtcGlobal.mdns
	rtcGlobal.mdns = nil
	rtcGlobal.mu.Unlock()
	if old != nil {
		old.Close()
	}
}

// SetDefaultRTCPrefs sets the WebRTC prefs of pages without a profile
// (headless tools, tests, demos).
func SetDefaultRTCPrefs(p rtc.Prefs) {
	rtcGlobal.mu.Lock()
	rtcGlobal.defaults = p
	rtcGlobal.mu.Unlock()
}

// SetRTCPrefsOverride replaces the WebRTC prefs of every page, profile or
// not, for this process (the -webrtc command-line flag); nil removes it.
func SetRTCPrefsOverride(p *rtc.Prefs) {
	rtcGlobal.mu.Lock()
	rtcGlobal.override = p
	rtcGlobal.mu.Unlock()
}

// rtcPrefs returns the page's WebRTC prefs.
func (p *Page) rtcPrefs() rtc.Prefs {
	rtcGlobal.mu.Lock()
	o := rtcGlobal.override
	rtcGlobal.mu.Unlock()
	if o != nil {
		return *o
	}
	if ps := p.prefStore(); ps != nil {
		return rtc.ParsePrefs(ps.Extra(rtc.PrefsKey))
	}
	rtcGlobal.mu.Lock()
	defer rtcGlobal.mu.Unlock()
	return rtcGlobal.defaults
}

func processRTCBudget() *rtc.Budget {
	rtcGlobal.mu.Lock()
	defer rtcGlobal.mu.Unlock()
	if rtcGlobal.budget == nil {
		rtcGlobal.budget = rtc.NewBudget(nil, rtc.ProcessCaps(rtc.DefaultLimits()))
	}
	return rtcGlobal.budget
}

// rtcBudget is the page level of the WebRTC resource budget.
func (c *pageCapture) rtcBudget() *rtc.Budget {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.budget == nil {
		c.budget = rtc.NewBudget(processRTCBudget(), rtc.PageCaps(rtc.DefaultLimits()))
	}
	return c.budget
}

// RTCEnv implements webapi.RTCHost: the environment of the document's
// peer connections, nil when it may not use WebRTC.
func (h webHost) RTCEnv() *pc.Env {
	ds := h.ds
	// webapi asks while the window is created, before the document is
	// installed as current (Page.install), so only unloaded documents
	// are refused here.
	if ds == nil || ds.unloaded || ds.org.IsOpaque() || ds.ipage != nil || ds.viewSource || ds.pdf != nil {
		return nil
	}
	p := ds.p
	prefs := p.rtcPrefs()
	if !prefs.Enabled {
		return nil
	}
	if !prefs.AllowInsecureContexts && !ds.secureContextChain() {
		return nil
	}
	rtcGlobal.mu.Lock()
	n := rtcGlobal.net
	rtcGlobal.mu.Unlock()
	if n == nil {
		return nil
	}
	md := rtcMDNS(n)
	top := ds.topOrigin()
	ps := p.prefStore()
	docSpace := ds.addrSpace
	var topURL *url.URL
	if t := ds.top(); t != nil && t.url != nil {
		u := *t.url
		topURL = &u
	}
	c := &p.capt
	policy := func() rtc.Policy {
		prefs := p.rtcPrefs()
		hasCap := MediaPermission(ps, top, PermissionCamera) == profile.ToggleAllow ||
			MediaPermission(ps, top, PermissionMicrophone) == profile.ToggleAllow || c.topGranted(top)
		pol := prefs.BasePolicy(hasCap, proxied(topURL))
		pol.AllowLoopback = docSpace == netload.AddressLoopback
		pol.Block = func(host string, port uint16, kind string) bool { return rtcBlocked(docSpace, host, port, kind) }
		return pol
	}
	return &pc.Env{
		Net:    n,
		Clock:  rtc.SystemClock,
		Policy: policy,
		Post:   func(fn func()) { ds.post("networking", fn) },
		Budget: c.rtcBudget(),
		Limits: rtc.DefaultLimits(),
		MDNS:   md,
		Audio:  rtcAudioEngine(), // remote audio plays through elements (rtcaudio.go)
	}
}

// rtcMDNS returns the process's mDNS responder for host candidate names
// (nil when n has no multicast). It opens no socket until a name is
// registered, and is created only once a document may use WebRTC.
func rtcMDNS(n rtc.Net) *mdns.Conn {
	rtcGlobal.mu.Lock()
	defer rtcGlobal.mu.Unlock()
	if rtcGlobal.mdns == nil {
		rtcGlobal.mdns, _ = mdns.Open(n, mdns.LimitsFrom(rtc.DefaultLimits()))
	}
	return rtcGlobal.mdns
}

// proxied reports whether requests to u go through a proxy (the loader
// uses the environment's proxy settings).
func proxied(u *url.URL) bool {
	if u == nil {
		return false
	}
	pu, err := http.ProxyFromEnvironment(&http.Request{URL: u})
	return err == nil && pu != nil
}

// rtcBlocked is the destination policy for ICE servers and candidates
// (design b' "Network policy"): port 0, Fetch bad ports for servers, cloud
// metadata addresses, and private or loopback servers named by a public
// document are refused; loopback candidates only for loopback documents.
// Host names are checked again on the resolved address by rtc/ice.
func rtcBlocked(doc netload.AddressSpace, host string, port uint16, kind string) bool {
	if port == 0 {
		return true
	}
	server := kind == "stun" || kind == "turn"
	if server && netload.IsBadPort(int(port)) {
		return true
	}
	h := strings.TrimSuffix(strings.TrimPrefix(host, "["), "]")
	ip, err := netip.ParseAddr(h)
	if err != nil {
		if strings.EqualFold(h, "localhost") || strings.HasSuffix(strings.ToLower(h), ".localhost") {
			return doc != netload.AddressLoopback
		}
		return false // names: checked on the resolved address
	}
	if netload.IsCloudMetadataIP(ip) {
		return true
	}
	sp := netload.ClassifyIP(ip)
	switch {
	case sp == netload.AddressLoopback:
		return doc != netload.AddressLoopback
	case server && sp == netload.AddressPrivate:
		return doc == netload.AddressPublic || doc == netload.AddressUnknown
	}
	return false
}

// topGranted reports an "Allow this time" camera or microphone grant for
// top in this page (goroutine-safe).
func (c *pageCapture) topGranted(top string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.grantTops[top]
}

// noteGrant records a session grant for the network policy.
func (c *pageCapture) noteGrant(top string) {
	c.mu.Lock()
	if c.grantTops == nil {
		c.grantTops = map[string]bool{}
	}
	c.grantTops[top] = true
	c.mu.Unlock()
}

// ---------------------------------------------------------------------------
// about:settings: "Camera, microphone and WebRTC"

const permSettingsTmpl = `
{{define "s-media"}}
<form action="about:settings" method="get" data-apply="change" id="media-rtc">{{.C.Hidden}}<input type="hidden" name="op" value="rtc">
<div class="opt"><span class="lab">Real-time communication (WebRTC)<div class="desc">Lets sites make video calls and use your camera, microphone and screen when you allow it. Experimental: off by default.</div></span><input type="checkbox" name="enabled"{{if .R.Enabled}} checked{{end}}></div>
<div class="opt"><span class="lab">Network addresses used for calls<div class="desc">Which of your network addresses a call may use. "Default" uses all of them only on sites you allowed to use your camera or microphone.</div></span><select name="iph">{{range .IPH}}<option value="{{.V}}"{{if .Sel}} selected{{end}}>{{.L}}</option>{{end}}</select></div>
<div class="opt"><span class="lab">Allow calls on insecure (http) pages<div class="desc">As in Chrome. Off: only https pages and localhost can make calls.</div></span><input type="checkbox" name="insecure"{{if .R.AllowInsecureContexts}} checked{{end}}></div>
<div class="opt"><span class="lab">Send calls directly when a proxy is set<div class="desc">Off: with a proxy, calls go only through relay servers reached via the proxy, so your address is not revealed.</div></span><input type="checkbox" name="directudp"{{if .R.DirectUDPWithProxy}} checked{{end}}></div>
</form>
<h3 class="sub">Camera and microphone</h3>
{{if not .Sites}}<p class="note">No site has a saved camera or microphone permission. Sites ask when they want to use them.</p>{{else}}
{{range .Sites}}<form action="about:settings" method="get" data-apply="change" class="sgrid" id="media-{{.ID}}">{{$.C.Hidden}}<input type="hidden" name="op" value="site"><input type="hidden" name="origin" value="{{.Origin}}">
<span class="sname">{{.Origin}}{{if .Embargo}}<div class="desc">Blocked from asking until {{.Embargo}} (prompts were dismissed)</div>{{end}}</span>
<label>Camera <select name="camera"><option value=""{{if eq .Camera ""}} selected{{end}}>Ask</option><option value="allow"{{if eq .Camera "allow"}} selected{{end}}>Allow</option><option value="block"{{if eq .Camera "block"}} selected{{end}}>Block</option></select></label>
<label>Microphone <select name="microphone"><option value=""{{if eq .Microphone ""}} selected{{end}}>Ask</option><option value="allow"{{if eq .Microphone "allow"}} selected{{end}}>Allow</option><option value="block"{{if eq .Microphone "block"}} selected{{end}}>Block</option></select></label>
<button name="do2" value="reset" type="submit">Reset</button></form>
{{end}}{{end}}
<form action="about:settings" method="get" style="margin-top:12px" id="media-ids">{{.C.Hidden}}<input type="hidden" name="op" value="ids">
<div class="opt"><span class="lab">Reset device identifiers<div class="desc">Sites see new ids for your cameras and microphones (also done when you clear cookies and site data).</div></span><button type="submit">Reset</button></div></form>
{{end}}`

var permSettingsT = htmltemplate.Must(htmltemplate.New("media").Parse(permSettingsTmpl))

type mediaSiteRow struct {
	ID, Origin, Camera, Microphone, Embargo string
}

type optLV struct {
	V, L string
	Sel  bool
}

func renderMediaSettings(c *SettingsContext) htmltemplate.HTML {
	var ps *profile.PrefStore
	if c.Prefs != nil {
		ps = c.Prefs
	}
	r := rtc.DefaultPrefs()
	if ps != nil {
		r = rtc.ParsePrefs(ps.Extra(rtc.PrefsKey))
	}
	iph := []optLV{
		{rtc.IPHandlingDefault, "Default", false},
		{rtc.IPHandlingPublicInterfaceOnly, "Public address only", false},
		{rtc.IPHandlingDisableNonProxiedUDP, "Relay or proxy only", false},
	}
	for i := range iph {
		iph[i].Sel = iph[i].V == r.IPHandling
	}
	var rows []mediaSiteRow
	for i, s := range MediaPermissionSites(ps) {
		row := mediaSiteRow{ID: itoa(i), Origin: s.Origin, Camera: string(s.Camera), Microphone: string(s.Microphone)}
		if len(s.Embargoed) > 0 {
			row.Embargo = s.EmbargoUntil.Local().Format("2 Jan 2006 15:04")
		}
		rows = append(rows, row)
		if len(rows) >= 200 {
			break
		}
	}
	var b strings.Builder
	if err := permSettingsT.ExecuteTemplate(&b, "s-media", map[string]any{"C": c, "R": r, "IPH": iph, "Sites": rows}); err != nil {
		return ""
	}
	return htmltemplate.HTML(b.String())
}

func mediaSettingsAction(c *SettingsContext, f url.Values) string {
	ps := c.Prefs
	if ps == nil {
		return ""
	}
	switch f.Get("op") {
	case "rtc":
		r := rtc.ParsePrefs(ps.Extra(rtc.PrefsKey))
		r.Enabled = f.Get("enabled") == "on"
		r.AllowInsecureContexts = f.Get("insecure") == "on"
		r.DirectUDPWithProxy = f.Get("directudp") == "on"
		if v := f.Get("iph"); v != "" {
			r.IPHandling = v
		}
		return savedMsg(ps.SetExtra(rtc.PrefsKey, r.Marshal()))
	case "site":
		o := canonPermOrigin(f.Get("origin"))
		if o == "" {
			return "Invalid site."
		}
		if f.Get("do2") == "reset" {
			if err := ClearMediaPermissions(ps, o); err != nil {
				return savedMsg(err)
			}
			return "Reset the camera and microphone permissions of " + o + "."
		}
		if err := SetMediaPermission(ps, o, PermissionCamera, profile.Toggle(f.Get("camera"))); err != nil {
			return savedMsg(err)
		}
		return savedMsg(SetMediaPermission(ps, o, PermissionMicrophone, profile.Toggle(f.Get("microphone"))))
	case "ids":
		if err := ResetMediaDeviceIDs(ps); err != nil {
			return savedMsg(err)
		}
		return "Sites will see new device identifiers."
	}
	return ""
}

func init() {
	RegisterSettingsSection(SettingsSection{ID: "media", Title: "Camera, microphone and WebRTC", Group: "Privacy and security", Order: 610,
		Render: renderMediaSettings, Action: mediaSettingsAction})
}
