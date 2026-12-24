package contentblock

import (
	"strings"

	"golang.org/x/net/publicsuffix"
)

// popularDomains are about 500 widely used registrable domains: sites
// people sign in to, pay with or download from, and the usual targets of
// phishing. They serve two purposes:
//
//   - threat lists may not block one of them (or a subdomain) as a
//     whole: an entry like docs.google.com is dropped as too broad
//     (threat.go), while host+path entries under them still apply;
//   - Lookalike (lookalike.go) warns about internationalized names whose
//     characters imitate one of them.
//
// The list is hand-curated (no ranking data is bundled). It leaves out
// hosting platforms whose subdomains are other people's sites and are
// not public suffixes, so that threat lists can still block those
// subdomains. Hosts registrable under a private public suffix
// (raw.githubusercontent.com under githubusercontent.com) are listed
// themselves.
var popularDomains = `
google.com google.co.uk google.de google.fr google.es google.it google.ca google.com.au google.co.in
google.co.jp google.com.br google.com.mx google.nl google.pl google.ru google.com.tr youtube.com gmail.com
googleusercontent.com gstatic.com android.com chrome.com goo.gl blogger.com
facebook.com fb.com messenger.com instagram.com whatsapp.com whatsapp.net threads.net meta.com oculus.com
twitter.com x.com t.co linkedin.com pinterest.com reddit.com redd.it tiktok.com snapchat.com discord.com
discord.gg discordapp.com telegram.org t.me signal.org quora.com vk.com ok.ru mail.ru yandex.ru yandex.com
weibo.com qq.com baidu.com wechat.com line.me kakao.com naver.com daum.net twitch.tv
microsoft.com microsoftonline.com live.com outlook.com office.com office365.com hotmail.com msn.com bing.com
skype.com xbox.com azure.com windows.com windowsupdate.com onedrive.com onenote.com
visualstudio.com github.com raw.githubusercontent.com storage.googleapis.com
fonts.googleapis.com ajax.googleapis.com gitlab.com bitbucket.org atlassian.com
apple.com icloud.com me.com itunes.com appleid.apple.com
amazon.com amazon.co.uk amazon.de amazon.fr amazon.es amazon.it amazon.ca amazon.co.jp amazon.in
amazon.com.br amazon.com.mx amazon.com.au amazon.nl amazon.pl amazon.se amazonaws.com aws.amazon.com
primevideo.com audible.com kindle.com zappos.com
ebay.com ebay.co.uk ebay.de ebay.fr ebay.it ebay.es ebay.ca ebay.com.au aliexpress.com alibaba.com
taobao.com tmall.com jd.com temu.com shein.com etsy.com walmart.com target.com bestbuy.com costco.com
homedepot.com lowes.com ikea.com wayfair.com newegg.com rakuten.com rakuten.co.jp mercadolibre.com
mercadolivre.com.br shopify.com wish.com zalando.de zalando.com otto.de cdiscount.com fnac.com
leboncoin.fr vinted.com vinted.fr allegro.pl bol.com asos.com hm.com zara.com nike.com adidas.com
booking.com airbnb.com expedia.com tripadvisor.com hotels.com agoda.com kayak.com skyscanner.net
trivago.com uber.com lyft.com doordash.com ubereats.com deliveroo.co.uk just-eat.co.uk grubhub.com
instacart.com
paypal.com paypal.me stripe.com squareup.com venmo.com cash.app wise.com revolut.com klarna.com
afterpay.com payoneer.com skrill.com westernunion.com moneygram.com remitly.com zelle.com n26.com
monzo.com
chase.com bankofamerica.com wellsfargo.com citi.com citibank.com usbank.com capitalone.com pnc.com
truist.com tdbank.com americanexpress.com discover.com ally.com schwab.com fidelity.com vanguard.com
etrade.com robinhood.com sofi.com navyfederal.org usaa.com regions.com key.com citizensbank.com
santander.com santander.co.uk bbva.com bbva.es caixabank.es bankinter.com ing.com ing.de ing.nl
abnamro.nl rabobank.nl deutsche-bank.de commerzbank.de sparkasse.de dkb.de postbank.de comdirect.de
hsbc.com hsbc.co.uk barclays.co.uk barclays.com lloydsbank.com natwest.com halifax.co.uk
nationwide.co.uk rbs.co.uk tsb.co.uk bnpparibas.com bnpparibas.net credit-agricole.fr
societegenerale.fr labanquepostale.fr lcl.fr caisse-epargne.fr banquepopulaire.fr boursorama.com
creditmutuel.fr unicredit.it intesasanpaolo.com poste.it ubs.com credit-suisse.com postfinance.ch
nordea.com danskebank.com swedbank.se seb.se handelsbanken.se dnb.no rbc.com td.com scotiabank.com
bmo.com cibc.com desjardins.com commbank.com.au westpac.com.au anz.com nab.com.au icicibank.com
hdfcbank.com onlinesbi.sbi sbi.co.in axisbank.com kotak.com paytm.com phonepe.com itau.com.br
bradesco.com.br bb.com.br caixa.gov.br nubank.com.br santander.com.br mufg.jp smbc.co.jp mizuhobank.co.jp
binance.com coinbase.com kraken.com crypto.com bitfinex.com kucoin.com okx.com bybit.com gemini.com
bitstamp.net blockchain.com metamask.io trustwallet.com ledger.com trezor.io exodus.com opensea.io
uniswap.org etherscan.io phantom.app myetherwallet.com
netflix.com hulu.com disneyplus.com hbomax.com max.com spotify.com soundcloud.com deezer.com
pandora.com vimeo.com dailymotion.com crunchyroll.com paramountplus.com peacocktv.com roku.com
steampowered.com steamcommunity.com epicgames.com ea.com origin.com ubisoft.com blizzard.com
battle.net riotgames.com leagueoflegends.com playstation.com playstation.net nintendo.com
minecraft.net roblox.com xboxlive.com gog.com
dropbox.com box.com wetransfer.com mega.nz mediafire.com zoom.us webex.com slack.com notion.so
trello.com asana.com monday.com evernote.com adobe.com adobelogin.com docusign.com docusign.net
salesforce.com intuit.com quickbooks.com turbotax.com
xero.com sage.com oracle.com sap.com ibm.com cisco.com dell.com hp.com lenovo.com samsung.com
intel.com amd.com nvidia.com logitech.com sony.com lg.com huawei.com xiaomi.com oneplus.com
yahoo.com yahoo.co.jp aol.com protonmail.com proton.me gmx.net gmx.de web.de zoho.com fastmail.com
tutanota.com mail.com orange.fr free.fr sfr.fr laposte.net bouyguestelecom.fr t-online.de
telekom.de vodafone.com vodafone.de vodafone.co.uk o2.co.uk bt.com sky.com virginmedia.com ee.co.uk
verizon.com att.com t-mobile.com xfinity.com comcast.net spectrum.net cox.com
wikipedia.org wikimedia.org wiktionary.org mozilla.org firefox.com archive.org stackoverflow.com
stackexchange.com wordpress.org imdb.com cnn.com bbc.co.uk bbc.com nytimes.com
theguardian.com washingtonpost.com wsj.com reuters.com bloomberg.com forbes.com foxnews.com nbcnews.com
cnbc.com espn.com lemonde.fr spiegel.de bild.de elpais.com corriere.it weather.com accuweather.com
fedex.com ups.com usps.com dhl.com dhl.de dpd.com gls-group.eu royalmail.com laposte.fr colissimo.fr
chronopost.fr hermesworld.com canadapost-postescanada.ca auspost.com.au postnl.nl correos.es
irs.gov ssa.gov usa.gov hmrc.gov.uk impots.gouv.fr ameli.fr service-public.fr
caf.fr francetravail.fr elster.de canada.ca cra-arc.gc.ca australia.gov.au mygov.au
openai.com chatgpt.com anthropic.com claude.ai perplexity.ai cloudflare.com godaddy.com namecheap.com
ovh.com ovhcloud.com hostinger.com bluehost.com digitalocean.com heroku.com
vercel.com netlify.com docker.com npmjs.com pypi.org python.org golang.org go.dev rust-lang.org
java.com jetbrains.com unity.com canva.com figma.com grammarly.com duolingo.com
coursera.org udemy.com khanacademy.org chegg.com quizlet.com
indeed.com glassdoor.com monster.com upwork.com fiverr.com craigslist.org zillow.com realtor.com
redfin.com trulia.com rightmove.co.uk idealista.com seloger.com immobilienscout24.de
mcafee.com norton.com nortonlifelock.com avast.com avg.com kaspersky.com bitdefender.com eset.com
malwarebytes.com lastpass.com 1password.com bitwarden.com dashlane.com nordvpn.com expressvpn.com
surfshark.com
`

var popularSet, popularLabels = buildPopular()

// buildPopular returns the popular domains and, for Lookalike, the
// first label of each (the name before its public suffix, for the
// simple suffixes used here) mapped to its domain.
func buildPopular() (map[string]bool, map[string]string) {
	set := map[string]bool{}
	labels := map[string]string{}
	for _, d := range strings.Fields(popularDomains) {
		set[d] = true
		l, _, _ := strings.Cut(d, ".")
		if ps, icann := publicsuffix.PublicSuffix(d); !icann || d != l+"."+ps {
			continue // appleid.apple.com, raw.githubusercontent.com: no name of their own
		}
		if _, dup := labels[l]; !dup && len(l) >= 3 {
			labels[l] = d
		}
	}
	return set, labels
}

// IsPopularSite reports whether host's registrable domain is one of the
// popular domains.
func IsPopularSite(host string) bool {
	return popularSet[siteOf(strings.ToLower(strings.TrimSuffix(host, ".")))]
}
