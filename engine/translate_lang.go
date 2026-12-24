package engine

import (
	"strings"
	"unicode"

	"browser/dom"
	"browser/netload"
)

// The page language for in-page translation (translate.go): the lang
// attribute of the root element, <meta http-equiv=content-language>, the
// Content-Language response header, and a cheap detector over the page's
// text (scripts, then common words) that overrides a declared language
// when it clearly disagrees (many pages keep a template's lang="en").

// xlNoteResponse records the Content-Language of a document's response
// (loadResponse).
func (ds *docState) xlNoteResponse(resp *netload.Response) {
	if resp == nil || resp.Header == nil {
		return
	}
	ds.xl.contentLang = xlFirstTag(resp.Header.Get("Content-Language"))
}

// xlFirstTag returns the first well-formed language tag of a
// comma-separated list ("" if none).
func xlFirstTag(s string) string {
	if len(s) > 256 {
		s = s[:256]
	}
	first, _, _ := strings.Cut(s, ",")
	return xlCleanTag(first)
}

// xlCleanTag returns tag if it looks like a BCP 47 tag (letters, digits
// and hyphens, starting with 2-3 letters), with "_" read as "-".
func xlCleanTag(tag string) string {
	tag = strings.ReplaceAll(strings.TrimSpace(tag), "_", "-")
	if tag == "" || len(tag) > 35 {
		return ""
	}
	base, _, _ := strings.Cut(tag, "-")
	if len(base) < 2 || len(base) > 3 {
		return ""
	}
	for i := 0; i < len(tag); i++ {
		c := tag[i]
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '-') {
			return ""
		}
	}
	for i := 0; i < len(base); i++ {
		if c := base[i] | 0x20; c < 'a' || c > 'z' {
			return ""
		}
	}
	if strings.EqualFold(base, "und") || strings.EqualFold(base, "mul") || strings.EqualFold(base, "zxx") {
		return ""
	}
	return tag
}

// xlBase is the lowercase primary subtag of a tag.
func xlBase(tag string) string {
	b, _, _ := strings.Cut(tag, "-")
	b = strings.ToLower(b)
	switch b {
	case "nn", "no":
		return "nb"
	}
	return b
}

// xlPageLang returns the page's language and where it comes from.
func (ds *docState) xlPageLang() (tag, from string) {
	if root := ds.doc.DocumentElement(); root != nil {
		if v, ok := root.GetAttributeNS(dom.NamespaceXML, "lang"); ok {
			tag, from = xlCleanTag(v), "html"
		}
		if tag == "" {
			tag, from = xlCleanTag(root.GetAttr("lang")), "html"
		}
	}
	if tag == "" {
		tag, from = ds.xlMetaLang(), "meta"
	}
	if tag == "" {
		tag, from = ds.xl.contentLang, "header"
	}
	if tag == "" {
		from = ""
	}
	det, sure := DetectLanguage(ds.xlSample())
	switch {
	case det == "":
	case tag == "":
		return det, "detected"
	case sure && xlBase(det) != xlBase(tag):
		return det, "detected"
	}
	return tag, from
}

// xlMetaLang reads <meta http-equiv=content-language> in the head.
func (ds *docState) xlMetaLang() string {
	head := ds.doc.Head()
	if head == nil {
		return ""
	}
	i := 0
	for c := head.FirstChild; c != nil && i < 200; c, i = c.NextSibling, i+1 {
		if c.IsHTMLElement("meta") && strings.EqualFold(strings.TrimSpace(c.GetAttr("http-equiv")), "content-language") {
			return xlFirstTag(c.GetAttr("content"))
		}
	}
	return ""
}

// xlSample is up to xlLangSample bytes of the body's translatable text.
func (ds *docState) xlSample() string {
	root := ds.doc.Body()
	if root == nil {
		return ""
	}
	var b strings.Builder
	visits := 0
	var walk func(n *dom.Node, depth int)
	walk = func(n *dom.Node, depth int) {
		for c := n.FirstChild; c != nil && b.Len() < xlLangSample && visits < 20000; c = c.NextSibling {
			visits++
			switch {
			case c.IsText():
				if s := strings.TrimSpace(c.Data); s != "" {
					b.WriteString(s)
					b.WriteByte(' ')
				}
			case c.Type == dom.ElementNode && depth < 64 && !xlSkip(c):
				walk(c, depth+1)
			}
		}
	}
	walk(root, 0)
	return b.String()
}

// xlWords are frequent short words of languages written in Latin script.
var xlWords = map[string][]string{
	"en": {"the", "and", "of", "to", "is", "in", "that", "for", "with", "you", "this", "are", "on", "it", "was", "be", "your", "have", "from", "by"},
	"fr": {"le", "la", "les", "et", "des", "du", "un", "une", "est", "en", "que", "pour", "dans", "pas", "sur", "qui", "au", "vous", "nous", "avec"},
	"de": {"der", "die", "und", "das", "ist", "nicht", "ein", "eine", "zu", "den", "mit", "von", "sie", "auf", "für", "sich", "dem", "auch", "wir", "ich"},
	"es": {"el", "la", "los", "las", "de", "que", "y", "en", "un", "una", "es", "por", "con", "para", "del", "se", "al", "como", "más", "su"},
	"it": {"il", "di", "che", "e", "la", "per", "un", "una", "non", "sono", "con", "del", "della", "gli", "le", "si", "è", "da", "nel", "anche"},
	"pt": {"o", "a", "os", "as", "de", "que", "e", "do", "da", "em", "um", "uma", "para", "com", "não", "por", "dos", "das", "mais", "você"},
	"nl": {"de", "het", "een", "en", "van", "is", "dat", "niet", "op", "te", "zijn", "met", "voor", "je", "ik", "ook", "maar", "aan", "wordt", "deze"},
	"sv": {"och", "att", "det", "som", "en", "är", "på", "av", "för", "med", "till", "den", "inte", "har", "jag", "om", "ett", "vi", "kan", "men"},
	"da": {"og", "at", "det", "er", "en", "til", "på", "af", "med", "for", "den", "ikke", "som", "har", "de", "jeg", "et", "vi", "kan", "fra"},
	"nb": {"og", "er", "det", "som", "en", "til", "på", "av", "med", "for", "ikke", "har", "jeg", "de", "et", "vi", "kan", "fra", "eller", "også"},
	"fi": {"ja", "on", "ei", "että", "se", "oli", "hän", "mutta", "kun", "ovat", "myös", "tai", "jos", "niin", "sen", "kuin", "joka", "voi", "olla", "tämä"},
	"pl": {"i", "w", "nie", "na", "się", "z", "jest", "do", "to", "że", "o", "jak", "ale", "po", "co", "tak", "dla", "od", "przez", "jego"},
	"cs": {"a", "je", "se", "na", "v", "to", "že", "s", "z", "do", "jsou", "pro", "jak", "ale", "o", "by", "jako", "které", "také", "není"},
	"tr": {"ve", "bir", "bu", "da", "de", "için", "ile", "çok", "daha", "gibi", "olan", "ne", "var", "ama", "en", "kadar", "sonra", "olarak", "veya", "değil"},
	"ro": {"și", "de", "în", "la", "cu", "pe", "nu", "este", "că", "un", "o", "din", "pentru", "sunt", "care", "mai", "ce", "se", "al", "lui"},
	"hu": {"a", "az", "és", "hogy", "nem", "is", "egy", "van", "meg", "de", "ez", "csak", "már", "mint", "vagy", "volt", "még", "kell", "lesz", "sem"},
	"id": {"yang", "dan", "di", "ini", "itu", "dengan", "untuk", "tidak", "dari", "dalam", "akan", "ada", "pada", "juga", "saya", "kami", "bisa", "atau", "anda", "oleh"},
	"vi": {"và", "của", "là", "có", "không", "được", "các", "những", "cho", "này", "một", "với", "người", "trong", "đã", "khi", "để", "như", "từ", "cũng"},
}

var xlWordSet map[string][]string // word -> languages

func init() {
	xlWordSet = map[string][]string{}
	for lang, ws := range xlWords {
		for _, w := range ws {
			xlWordSet[w] = append(xlWordSet[w], lang)
		}
	}
}

// DetectLanguage guesses the language of text: a BCP 47 tag ("" when it
// can't tell) and whether it is sure. Scripts other than Latin decide
// alone; Latin text is scored by frequent words (at most 6000 bytes are
// read).
func DetectLanguage(s string) (tag string, sure bool) {
	if len(s) > xlLangSample {
		s = s[:xlLangSample]
	}
	var latin, han, kana, hangul, cyr, ukr, greek, arabic, persian, hebrew, thai, deva int
	for _, r := range s {
		switch {
		case r < 0x80:
			if r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' {
				latin++
			}
		case unicode.Is(unicode.Latin, r):
			latin++
		case unicode.Is(unicode.Hiragana, r) || unicode.Is(unicode.Katakana, r):
			kana++
		case unicode.Is(unicode.Han, r):
			han++
		case unicode.Is(unicode.Hangul, r):
			hangul++
		case unicode.Is(unicode.Cyrillic, r):
			cyr++
			switch r {
			case 'і', 'ї', 'є', 'ґ', 'І', 'Ї', 'Є', 'Ґ':
				ukr++
			}
		case unicode.Is(unicode.Greek, r):
			greek++
		case unicode.Is(unicode.Arabic, r):
			arabic++
			switch r {
			case 'پ', 'چ', 'ژ', 'گ', 'ی':
				persian++
			}
		case unicode.Is(unicode.Hebrew, r):
			hebrew++
		case unicode.Is(unicode.Thai, r):
			thai++
		case unicode.Is(unicode.Devanagari, r):
			deva++
		}
	}
	total := latin + han + kana + hangul + cyr + greek + arabic + hebrew + thai + deva
	if total < 20 {
		return "", false
	}
	// the dominant script
	type sc struct {
		n   int
		tag string
	}
	best := sc{latin, ""}
	for _, c := range []sc{{han + kana, "zh"}, {hangul, "ko"}, {cyr, "ru"}, {greek, "el"}, {arabic, "ar"}, {hebrew, "he"}, {thai, "th"}, {deva, "hi"}} {
		if c.n > best.n {
			best = c
		}
	}
	if best.tag != "" {
		sure = best.n*2 > total
		switch best.tag {
		case "zh":
			if kana*10 > han+kana {
				return "ja", sure
			}
		case "ru":
			if ukr*50 > cyr {
				return "uk", sure
			}
		case "ar":
			if persian*30 > arabic {
				return "fa", sure
			}
		}
		return best.tag, sure
	}
	// Latin: frequent words
	score := map[string]int{}
	words := 0
	for _, f := range strings.FieldsFunc(strings.ToLower(s), func(r rune) bool {
		return !unicode.IsLetter(r) && r != '\''
	}) {
		words++
		for _, l := range xlWordSet[f] {
			score[l]++
		}
		if words >= 1500 {
			break
		}
	}
	first, second := "", ""
	for l, n := range score {
		switch {
		case first == "" || n > score[first] || n == score[first] && l < first:
			first, second = l, first
		case second == "" || n > score[second] || n == score[second] && l < second:
			second = l
		}
	}
	if first == "" || score[first] < 3 {
		return "", false
	}
	sure = score[first] >= 8 && score[first]*2 >= score[second]*3 && score[first]*12 >= words
	return first, sure
}
