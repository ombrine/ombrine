package profile

// obsoleteExtraSections are feature sections that older versions wrote
// to prefs.json and that no code reads any more. decodePrefs drops them
// silently, from the profile's own file and from imported documents, so
// the next save removes them.
var obsoleteExtraSections = map[string]bool{
	// The release updater, removed 2026-12-24 (owner decision: no
	// in-browser updates; people download releases by hand). "updates"
	// held the automatic-check choice, "updateState" the last check, the
	// newest version seen and the HSTS refresh's release time.
	"updates":     true,
	"updateState": true,
}
