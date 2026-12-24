package contentblock

// starterList is our own small list of well-known third-party ad and
// tracking hosts: blocking works before the subscribed lists have been
// downloaded (first run, private windows without a regular profile).
const starterList = `! Title: Ombrine starter list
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
! Blocked ad and analytics scripts are answered with local stand-ins so
! pages waiting on them (ga() hitCallback, googletag.cmd) go on
||google-analytics.com/analytics.js$script,redirect-rule=google-analytics.com/analytics.js
||google-analytics.com/ga.js$script,redirect-rule=google-analytics.com/ga.js
||googletagmanager.com/gtag/js$script,redirect-rule=googletagmanager.com/gtag/js
||googletagmanager.com/gtm.js$script,redirect-rule=googletagmanager.com/gtm.js
||googletagservices.com/tag/js/gpt.js$script,redirect-rule=googletagservices.com/gpt.js
||securepubads.g.doubleclick.net/tag/js/gpt.js$script,redirect-rule=googletagservices.com/gpt.js
||pagead2.googlesyndication.com/pagead/js/adsbygoogle.js$script,redirect-rule=googlesyndication.com/adsbygoogle.js
! Google's cookie consent page waits on its logging requests (blocked by
! EasyPrivacy: /log?format= and ||google.com/log^): failing them makes
! "Reject all" / "Accept all" loop back with "There seems to be a
! problem". Answered with an empty response there only; still blocked
! everywhere else, and nothing is sent.
||play.google.com/log^$xhr,ping,redirect-rule=noop.txt,domain=consent.google.*|consent.youtube.com
! Click and campaign tracking parameters, removed from links
! (authentication parameters are never removed: protectedParams)
$removeparam=utm_source
$removeparam=utm_medium
$removeparam=utm_campaign
$removeparam=utm_term
$removeparam=utm_content
$removeparam=utm_id
$removeparam=utm_name
$removeparam=utm_reader
$removeparam=utm_social
$removeparam=utm_brand
$removeparam=fbclid
$removeparam=gclid
$removeparam=gclsrc
$removeparam=dclid
$removeparam=gbraid
$removeparam=wbraid
$removeparam=msclkid
$removeparam=yclid
$removeparam=twclid
$removeparam=ttclid
$removeparam=li_fat_id
$removeparam=igshid
$removeparam=mc_eid
$removeparam=_hsenc
$removeparam=_hsmi
$removeparam=mkt_tok
`

// StarterRules is the number of rules of the built-in starter list.
func StarterRules() int {
	st := starterEngine().Stats()
	return st.Network + st.Cosmetic
}
