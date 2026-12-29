package contentblock

import "slices"

// The phishing and malware lists of the catalog. None is on by default:
// nothing is downloaded until the user turns one on (settings, "Phishing
// and malware protection") or picks a posture that does
// (RecommendedThreatLists). All are public lists fetched from their
// publishers over HTTPS and matched locally.
var threatCatalog = []ListInfo{
	{ID: "ubo-badware", Name: "uBlock Badware risks",
		URL:      "https://ublockorigin.github.io/uAssets/filters/badware.txt",
		Homepage: "https://github.com/uBlockOrigin/uAssets", Threat: ThreatDeceptive, Recommended: true,
		License: "GPL-3.0"},
	{ID: "urlhaus", Name: "URLhaus malicious hosts",
		URL:      "https://malware-filter.gitlab.io/malware-filter/urlhaus-filter-agh-online.txt",
		Homepage: "https://gitlab.com/malware-filter/urlhaus-filter", Threat: ThreatMalware, Recommended: true,
		License: "CC0-1.0 and MIT (data: URLhaus by abuse.ch)"},
	{ID: "phishing-filter", Name: "Phishing URL Blocklist",
		URL:      "https://malware-filter.gitlab.io/malware-filter/phishing-filter.txt",
		Homepage: "https://gitlab.com/malware-filter/phishing-filter", Threat: ThreatDeceptive, Recommended: true,
		License: "CC BY-SA 4.0 (data: OpenPhish, PhishTank, IPThreat)"},
	{ID: "phishing-database", Name: "Phishing.Database (large)",
		URL:      "https://phish.co.za/latest/phishing-domains-ACTIVE.txt",
		Homepage: "https://github.com/Phishing-Database/Phishing.Database", Threat: ThreatDeceptive,
		License: "MIT"},
	{ID: "netapi-compromised", Name: "NetAPI compromised domains",
		URL:      "https://netapi.com/api2/netapi-compromised-domains-short.txt",
		Homepage: "https://netapi.com/compromised-urls/", Threat: ThreatDeceptive,
		License: "CC BY 4.0"},
}

func init() { Catalog = append(Catalog, threatCatalog...) }

// ThreatLists returns the IDs of the catalog's threat lists.
func ThreatLists() []string {
	var out []string
	for _, l := range Catalog {
		if l.Threat != ThreatNone {
			out = append(out, l.ID)
		}
	}
	return out
}

// RecommendedThreatLists returns the threat lists the Strict posture
// turns on: small, curated lists that exclude popular sites.
func RecommendedThreatLists() []string {
	var out []string
	for _, l := range Catalog {
		if l.Threat != ThreatNone && l.Recommended {
			out = append(out, l.ID)
		}
	}
	return out
}

// IsThreatList reports whether id is a threat list.
func IsThreatList(id string) bool {
	l, ok := LookupList(id)
	return ok && l.Threat != ThreatNone
}

// withoutThreats returns ids without the threat lists.
func withoutThreats(ids []string) []string {
	out := make([]string, 0, len(ids))
	for _, id := range ids {
		if !IsThreatList(id) {
			out = append(out, id)
		}
	}
	return out
}

// WithThreatLists returns the value of Prefs.BlockLists that keeps the
// ad and tracker lists of current (a BlockLists value: empty means the
// defaults) and turns on exactly the threat lists threats (unknown IDs
// dropped). Settings and the first-run postures use it.
func WithThreatLists(current, threats []string) []string {
	var out []string
	for _, id := range effectiveLists(current) {
		if !IsThreatList(id) {
			out = append(out, id)
		}
	}
	if len(out) == 0 {
		out = append(out, BuiltinID) // explicitly no ad list: keep it so
	}
	for _, id := range threats {
		if IsThreatList(id) && !slices.Contains(out, id) {
			out = append(out, id)
		}
	}
	return out
}

// listMaxBytes is the download and storage cap of list id.
func listMaxBytes(id string) int {
	if IsThreatList(id) {
		return MaxThreatListBytes
	}
	return MaxListBytes
}

// listMaxBytesURL is the download cap of the list at rawURL.
func listMaxBytesURL(rawURL string) int {
	for _, l := range Catalog {
		if l.URL == rawURL {
			return listMaxBytes(l.ID)
		}
	}
	return MaxListBytes
}

// EnabledThreatLists returns the threat lists a Prefs.BlockLists value
// turns on.
func EnabledThreatLists(blockLists []string) []string {
	var out []string
	for _, id := range effectiveLists(blockLists) {
		if IsThreatList(id) {
			out = append(out, id)
		}
	}
	return out
}
