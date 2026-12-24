package download

import (
	"encoding/json"
	"errors"
	"net/url"
	"sort"
	"sync"
	"time"

	"browser/profile"
)

// Automatic downloads, per site (Settings › Site settings › Automatic
// downloads): the user's Allow or Block for an origin, and the choice to
// let a site start one download on its own (Chromium's behaviour, off by
// default), kept in a prefs section of the profile (Config.Permissions,
// Request.Permissions). A private profile's prefs live in memory: its
// answers end with it.

const (
	autoDLKey      = "downloadPermissions"
	maxAutoDLSites = 400 // the prefs section stays well under 64 KiB
)

type autoDLData struct {
	OneFree bool                    `json:"oneFree,omitempty"`
	Origins map[string]autoDLRecord `json:"origins,omitempty"`
}

type autoDLRecord struct {
	V  profile.Toggle `json:"v"`
	At int64          `json:"at,omitempty"` // last change (Unix seconds), for eviction
}

var errBadOrigin = errors.New("download: invalid site setting")

var autoDLMu sync.Mutex // serializes read-modify-write of the section

// canonSiteOrigin returns the serialized http(s) origin of s ("" if s is
// not one).
func canonSiteOrigin(s string) string {
	if s == "" || len(s) > 2048 {
		return ""
	}
	u, err := url.Parse(s)
	if err != nil || u.Host == "" {
		return ""
	}
	return webOrigin(u)
}

func loadAutoDLLocked(ps *profile.PrefStore) autoDLData {
	var d, out autoDLData
	if ps == nil {
		return out
	}
	if raw := ps.Extra(autoDLKey); len(raw) > 0 {
		_ = json.Unmarshal(raw, &d)
	}
	out.OneFree = d.OneFree
	for k, v := range d.Origins {
		if len(out.Origins) >= maxAutoDLSites || canonSiteOrigin(k) != k ||
			(v.V != profile.ToggleAllow && v.V != profile.ToggleBlock) {
			continue
		}
		if out.Origins == nil {
			out.Origins = map[string]autoDLRecord{}
		}
		out.Origins[k] = v
	}
	return out
}

func saveAutoDLLocked(ps *profile.PrefStore, d autoDLData) error {
	if len(d.Origins) > maxAutoDLSites { // evict the oldest
		keys := make([]string, 0, len(d.Origins))
		for k := range d.Origins {
			keys = append(keys, k)
		}
		sort.Slice(keys, func(i, j int) bool { return d.Origins[keys[i]].At < d.Origins[keys[j]].At })
		for _, k := range keys[:len(keys)-maxAutoDLSites] {
			delete(d.Origins, k)
		}
	}
	if !d.OneFree && len(d.Origins) == 0 {
		return ps.SetExtra(autoDLKey, nil)
	}
	raw, err := json.Marshal(d)
	if err != nil {
		return err
	}
	return ps.SetExtra(autoDLKey, raw)
}

// AutoDownloadDecision returns the stored automatic-download decision of
// origin: allow, block or the default (ask).
func AutoDownloadDecision(ps *profile.PrefStore, origin string) profile.Toggle {
	if ps == nil {
		return profile.ToggleDefault
	}
	autoDLMu.Lock()
	defer autoDLMu.Unlock()
	return loadAutoDLLocked(ps).Origins[origin].V
}

// SetAutoDownloadDecision stores the decision of origin (an http(s)
// origin or URL); ToggleDefault forgets it (ask again).
func SetAutoDownloadDecision(ps *profile.PrefStore, origin string, v profile.Toggle) error {
	o := canonSiteOrigin(origin)
	if ps == nil || o == "" {
		return errBadOrigin
	}
	autoDLMu.Lock()
	defer autoDLMu.Unlock()
	d := loadAutoDLLocked(ps)
	if v != profile.ToggleAllow && v != profile.ToggleBlock {
		if _, ok := d.Origins[o]; !ok {
			return nil
		}
		delete(d.Origins, o)
	} else {
		if d.Origins == nil {
			d.Origins = map[string]autoDLRecord{}
		}
		d.Origins[o] = autoDLRecord{V: v, At: time.Now().Unix()}
	}
	return saveAutoDLLocked(ps, d)
}

// AutoDownloadSite is one origin's stored automatic-download decision.
type AutoDownloadSite struct {
	Origin string
	Value  profile.Toggle // allow or block
}

// AutoDownloadSites lists the origins with a stored decision, sorted.
func AutoDownloadSites(ps *profile.PrefStore) []AutoDownloadSite {
	autoDLMu.Lock()
	d := loadAutoDLLocked(ps)
	autoDLMu.Unlock()
	out := make([]AutoDownloadSite, 0, len(d.Origins))
	for o, r := range d.Origins {
		out = append(out, AutoDownloadSite{Origin: o, Value: r.V})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Origin < out[j].Origin })
	return out
}

// OneFreeDownload reports the user's choice to let a site start one
// download per tab on its own, without a user gesture (Chromium's
// behaviour). Off by default.
func OneFreeDownload(ps *profile.PrefStore) bool {
	if ps == nil {
		return false
	}
	autoDLMu.Lock()
	defer autoDLMu.Unlock()
	return loadAutoDLLocked(ps).OneFree
}

// SetOneFreeDownload stores that choice.
func SetOneFreeDownload(ps *profile.PrefStore, on bool) error {
	if ps == nil {
		return errBadOrigin
	}
	autoDLMu.Lock()
	defer autoDLMu.Unlock()
	d := loadAutoDLLocked(ps)
	if d.OneFree == on {
		return nil
	}
	d.OneFree = on
	return saveAutoDLLocked(ps, d)
}
