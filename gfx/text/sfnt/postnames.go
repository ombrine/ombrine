package sfnt

import "strings"

// GlyphName returns the post table name of glyph g (formats 1 and 2), or
// "" if the font has none.
func (f *Font) GlyphName(g GlyphID) string {
	p := f.post
	if p == nil || int(g) >= f.numGlyphs {
		return ""
	}
	switch p.Version {
	case 0x00010000:
		if int(g) < len(macGlyphNames) {
			return macGlyphNames[g]
		}
	case 0x00020000:
		if int(g) >= p.numGlyphs || !p.names.has(2*int(g), 2) {
			return ""
		}
		idx := int(p.names.u16(2 * int(g)))
		if idx < len(macGlyphNames) {
			return macGlyphNames[idx]
		}
		// Walk the Pascal strings after the index array: O(n) in the
		// string number, bounded by the table size.
		pos := 2 * p.numGlyphs
		for k := idx - len(macGlyphNames); ; k-- {
			if !p.names.has(pos, 1) {
				return ""
			}
			n := int(p.names.u8(pos))
			if k == 0 {
				s, ok := p.names.sub(pos+1, n)
				if !ok {
					return ""
				}
				return string(s)
			}
			pos += 1 + n
		}
	}
	return ""
}

// macGlyphNames are the 258 standard Macintosh glyph names.
var macGlyphNames = strings.Fields(`.notdef .null nonmarkingreturn space exclam quotedbl numbersign dollar
percent ampersand quotesingle parenleft parenright asterisk plus comma hyphen period slash zero one two
three four five six seven eight nine colon semicolon less equal greater question at A B C D E F G H I J
K L M N O P Q R S T U V W X Y Z bracketleft backslash bracketright asciicircum underscore grave a b c d
e f g h i j k l m n o p q r s t u v w x y z braceleft bar braceright asciitilde Adieresis Aring
Ccedilla Eacute Ntilde Odieresis Udieresis aacute agrave acircumflex adieresis atilde aring ccedilla
eacute egrave ecircumflex edieresis iacute igrave icircumflex idieresis ntilde oacute ograve
ocircumflex odieresis otilde uacute ugrave ucircumflex udieresis dagger degree cent sterling section
bullet paragraph germandbls registered copyright trademark acute dieresis notequal AE Oslash infinity
plusminus lessequal greaterequal yen mu partialdiff summation product pi integral ordfeminine
ordmasculine Omega ae oslash questiondown exclamdown logicalnot radical florin approxequal Delta
guillemotleft guillemotright ellipsis nonbreakingspace Agrave Atilde Otilde OE oe endash emdash
quotedblleft quotedblright quoteleft quoteright divide lozenge ydieresis Ydieresis fraction currency
guilsinglleft guilsinglright fi fl daggerdbl periodcentered quotesinglbase quotedblbase perthousand
Acircumflex Ecircumflex Aacute Edieresis Egrave Iacute Icircumflex Idieresis Igrave Oacute Ocircumflex
apple Ograve Uacute Ucircumflex Ugrave dotlessi circumflex tilde macron breve dotaccent ring cedilla
hungarumlaut ogonek caron Lslash lslash Scaron scaron Zcaron zcaron brokenbar Eth eth Yacute yacute
Thorn thorn minus multiply onesuperior twosuperior threesuperior onehalf onequarter threequarters franc
Gbreve gbreve Idotaccent Scedilla scedilla Cacute cacute Ccaron ccaron dcroat`)
