package engine

import (
	"net/url"

	"browser/profile"
)

// Per-site content settings (profile.PrefStore): JavaScript and images
// can be turned off globally or per site. Like Chromium, the setting of
// the top-level document's site applies to the whole page (frames
// included). Without a profile, scripting follows Config.ScriptingEnabled
// and images load.

// siteSettings returns the effective settings for a document at u nested
// in parent (nil: top-level).
func (p *Page) siteSettings(u *url.URL, parent *docState) profile.Effective {
	top := u
	for d := parent; d != nil; d = d.parent {
		top = d.url
	}
	if p.cfg.Profile == nil {
		return profile.Effective{JavaScript: true, Images: true, Zoom: 1}
	}
	return p.cfg.Profile.Prefs().For(top)
}

// imagesBlocked reports whether the user turned images off for this
// document's page: no image is fetched (img, picture, CSS images, SVG
// image, preloads); images show their alt text.
func (ds *docState) imagesBlocked() bool { return ds.noImages }
