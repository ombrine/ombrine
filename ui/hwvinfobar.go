package ui

import (
	"net/url"

	"browser/engine"
	"browser/internal/i18n"
	"browser/profile"
)

// The hardware video prompt. Under the hardware video policy
// (engine/hwvpolicy.go) a site without permission decodes VP8/VP9/AV1 in
// Go; when a media element's H.264 (or HEVC) video cannot play there, the
// engine calls Config.OnHWVideoPrompt (at most once per site per session,
// only in "Allowed sites" mode, never for muted autoplay without user
// activation) and the slow-3D bar (gpuinfobar.go, kind barHWVideo) asks
// "This site's video needs hardware decoding. Allow it for <site>?":
//
//   - "Allow": stores the site's "Hardware video" permission
//     (engine.SetHWVideoPermission; session-only in private windows); the
//     engine reloads the tabs whose video was refused.
//   - "Don't ask again for this site": stores block.
//   - the close button: hides the bar.
//
// The site named is the frame's (an embedded player's site may differ
// from the tab's); the bar disappears when the tab leaves the top-level
// site it appeared on or the site gets a decision elsewhere.

// hwvConfigure wires the prompt of t's page.
func (b *Browser) hwvConfigure(t *tab, cfg *engine.Config) {
	cfg.OnHWVideoPrompt = func(h engine.HWVideoPrompt) {
		t.postUser(func(b *Browser) { b.hwvGotPrompt(t, h) })
	}
}

// hwvGotPrompt queues the engine's prompt for t.
func (b *Browser) hwvGotPrompt(t *tab, h engine.HWVideoPrompt) {
	if !b.hasTab(t) || h.Site == "" {
		return
	}
	b.siteBarAdd(t, gpuBarReq{kind: barHWVideo, site: h.Site, top: h.TopSite})
}

// hwvBarValid reports whether a hardware video request still applies.
func (b *Browser) hwvBarValid(t *tab, r gpuBarReq) bool {
	if _, env := engine.HWVideoEnvOverride(); env {
		return false
	}
	return gpuSiteOfURL(t.url) == r.top &&
		engine.HWVideoModeOf(b.gpuGlobalPrefs(t)) == engine.HWVideoSites &&
		engine.HWVideoPermission(b.permPrefs(t), r.site) == profile.ToggleDefault
}

// hwvBarMessages are the forms of the prompt, longest first.
func hwvBarMessages(site string) []string {
	return []string{
		i18n.T("hwvinfobar.msg_site", "This site's video needs hardware decoding. Allow it for {site}?", "site", site),
		i18n.T("hwvinfobar.msg_this_site", "This site's video needs hardware decoding. Allow?"),
		i18n.T("hwvinfobar.msg_short", "Video needs hardware decoding. Allow?"),
	}
}

// hwvSitePermItem is the site-info popup's "Hardware video" switch
// (siteinfo.go): shown in "Allowed sites" mode (without BROWSER_HWCODEC)
// when the site has a decision, is on the built-in list, or the page
// asked about video codecs. On stores allow, off stores block. ok false:
// no row.
func (b *Browser) hwvSitePermItem() (popItem, bool) {
	t := b.pop.tab
	if t == nil || !b.hasTab(t) {
		return popItem{}, false
	}
	if _, env := engine.HWVideoEnvOverride(); env {
		return popItem{}, false
	}
	global := b.gpuGlobalPrefs(t)
	site := gpuSiteOfURL(b.pop.url)
	if site == "" || site == "file:" || engine.HWVideoModeOf(global) != engine.HWVideoSites {
		return popItem{}, false
	}
	ps := b.permPrefs(t)
	v := engine.HWVideoPermission(ps, site)
	builtin := false
	if u := parseURLHost(b.pop.url); u != "" {
		builtin = engine.HWVideoBuiltinHost(global, u)
	}
	if v == profile.ToggleDefault && !builtin && (t.page == nil || !t.page.UsesHWVideo()) {
		return popItem{}, false
	}
	on := engine.HWVideoAllowedForURL(global, ps, b.pop.url)
	hint := i18n.T("gpuinfobar.hint_off", "Off (software)")
	next := profile.ToggleAllow
	if on {
		hint, next = i18n.T("gpuinfobar.hint_allowed", "Allowed"), profile.ToggleBlock
		if v == profile.ToggleDefault {
			hint = i18n.T("hwvinfobar.hint_builtin", "Allowed (built-in list)")
		}
	}
	return popItem{kind: itemToggle, id: "perm-hwvideo", label: i18n.T("hwvinfobar.label", "Hardware video"), on: on, hint: hint,
		act: func() {
			_ = engine.SetHWVideoPermission(ps, site, next)
			b.pop.dirty, b.dirtyCh = true, true
		}}, true
}

// parseURLHost returns the host name of a page URL ("" if none).
func parseURLHost(raw string) string {
	u, err := url.Parse(raw)
	if err != nil {
		return ""
	}
	return u.Hostname()
}
