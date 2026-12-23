package contentblock

// starterList is our own small list of well-known third-party ad and
// tracking hosts: blocking works before the subscribed lists have been
// downloaded (first run, private windows without a regular profile).
const starterList = `! Title: browser-go starter list
! Well-known ad and tracking hosts; replaced in practice by the
! subscribed lists (EasyList, EasyPrivacy), merged with them.
||doubleclick.net^$third-party
||googlesyndication.com^$third-party
||googleadservices.com^$third-party
||adservice.google.com^$third-party
||google-analytics.com^$third-party
||googletagservices.com^$third-party
||amazon-adsystem.com^$third-party
||adnxs.com^$third-party
||adsrvr.org^$third-party
||criteo.com^$third-party
||criteo.net^$third-party
||taboola.com^$third-party
||outbrain.com^$third-party
||scorecardresearch.com^$third-party
||quantserve.com^$third-party
||rubiconproject.com^$third-party
||pubmatic.com^$third-party
||openx.net^$third-party
||casalemedia.com^$third-party
||moatads.com^$third-party
||hotjar.com^$third-party
||chartbeat.net^$third-party
||adform.net^$third-party
||smartadserver.com^$third-party
||yieldmo.com^$third-party
||33across.com^$third-party
||bidswitch.net^$third-party
||teads.tv^$third-party
||media.net^$third-party
##ins.adsbygoogle
##[id^="google_ads_iframe"]
##[id^="div-gpt-ad"]
##.adsbygoogle
`

// StarterRules is the number of rules of the built-in starter list.
func StarterRules() int {
	st := starterEngine().Stats()
	return st.Network + st.Cosmetic
}
