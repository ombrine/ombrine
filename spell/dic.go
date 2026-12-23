package spell

import (
	"strconv"
	"strings"
	"unicode/utf8"
)

// wordEnt is one dictionary entry (homonyms are separate entries).
type wordEnt struct {
	off  uint32 // into wordTable.text
	n    uint16 // byte length
	fs   uint32 // index into wordTable.sets
	next uint32 // next entry in the bucket chain, index+1 (0: end)
}

// wordTable is a compact hash table of the dictionary words: the words
// are concatenated in one byte slice and flag sets are shared.
type wordTable struct {
	text    []byte
	ents    []wordEnt
	buckets []uint32 // entry index+1 (0: empty)
	sets    []flagSet
	setIDs  map[string]uint32
}

func newWordTable(capHint int) *wordTable {
	t := &wordTable{setIDs: map[string]uint32{}}
	t.sets = append(t.sets, nil) // id 0: no flags
	t.setIDs[""] = 0
	if capHint > 0 {
		t.ents = make([]wordEnt, 0, capHint)
		t.text = make([]byte, 0, capHint*8)
	}
	return t
}

func flagKey(fs flagSet) string {
	b := make([]byte, 0, 2*len(fs))
	for _, f := range fs {
		b = append(b, byte(f>>8), byte(f))
	}
	return string(b)
}

func (t *wordTable) setID(fs flagSet) uint32 {
	if len(fs) == 0 {
		return 0
	}
	k := flagKey(fs)
	if id, ok := t.setIDs[k]; ok {
		return id
	}
	id := uint32(len(t.sets))
	t.sets = append(t.sets, append(flagSet(nil), fs...))
	t.setIDs[k] = id
	return id
}

func (t *wordTable) add(word string, fs flagSet) {
	if len(word) == 0 || len(word) > maxWordBytes || int64(len(t.text))+int64(len(word)) > 1<<31-1 {
		return
	}
	t.ents = append(t.ents, wordEnt{off: uint32(len(t.text)), n: uint16(len(word)), fs: t.setID(fs)})
	t.text = append(t.text, word...)
}

func hashWord(s string) uint32 {
	h := uint32(2166136261)
	for i := 0; i < len(s); i++ {
		h ^= uint32(s[i])
		h *= 16777619
	}
	return h
}

func hashBytes(s []byte) uint32 {
	h := uint32(2166136261)
	for _, c := range s {
		h ^= uint32(c)
		h *= 16777619
	}
	return h
}

// build creates the hash index after all words were added.
func (t *wordTable) build() {
	n := 16
	for n < len(t.ents) {
		n <<= 1
	}
	t.buckets = make([]uint32, n)
	mask := uint32(n - 1)
	// insert in reverse so that chains list homonyms in file order
	for i := len(t.ents) - 1; i >= 0; i-- {
		e := &t.ents[i]
		h := hashBytes(t.wordBytes(e)) & mask
		e.next = t.buckets[h]
		t.buckets[h] = uint32(i + 1)
	}
	t.setIDs = nil
}

func (t *wordTable) wordBytes(e *wordEnt) []byte {
	return t.text[e.off : e.off+uint32(e.n)]
}

// lookup calls fn for every homonym of w until it returns true; it
// reports whether one did.
func (t *wordTable) lookup(w string, fn func(fs flagSet) bool) bool {
	if len(t.buckets) == 0 || len(w) == 0 || len(w) > maxWordBytes {
		return false
	}
	h := hashWord(w) & uint32(len(t.buckets)-1)
	for i := t.buckets[h]; i != 0; {
		e := &t.ents[i-1]
		if int(e.n) == len(w) && string(t.text[e.off:e.off+uint32(e.n)]) == w {
			if fn(t.sets[e.fs]) {
				return true
			}
		}
		i = e.next
	}
	return false
}

// exists reports whether w has an entry.
func (t *wordTable) exists(w string) bool {
	return t.lookup(w, func(flagSet) bool { return true })
}

// parseDic adds the words of decoded .dic text to t.
func (d *Dict) parseDic(text string) error {
	a := d.a
	first := true
	var err error
	eachLine(text, func(line string) bool {
		if first {
			first = false
			s := strings.TrimSpace(line)
			if isDigits(s) {
				if n, e := strconv.Atoi(s); e == nil && n > 0 {
					if n > d.lim.MaxWords {
						n = d.lim.MaxWords
					}
					if cap(d.words.ents) < n {
						d.words.ents = make([]wordEnt, 0, min(n+n/8, d.lim.MaxWords))
					}
				}
				return true
			}
		}
		if strings.TrimSpace(line) == "" || line[0] == '\t' {
			return true
		}
		if len(d.words.ents) >= d.lim.MaxWords {
			err = ErrTooLarge
			return false
		}
		word, flags, morph := splitDicLine(line)
		if word == "" {
			return true
		}
		if morph != "" && strings.Contains(morph, "ph:") {
			d.addPhonetic(word, morph)
		}
		if a.ignore != "" {
			word = removeChars(word, a.ignore)
		}
		var fs flagSet
		if flags != "" {
			fs = a.flagsOf(flags)
		}
		d.addWord(word, fs)
		return true
	})
	return err
}

// splitDicLine separates "word/flags<TAB>morph" into word, flags and
// the morphological fields.
func splitDicLine(line string) (word, flags, morph string) {
	if i := strings.IndexByte(line, '\t'); i >= 0 {
		line, morph = line[:i], line[i+1:]
	}
	// morphological fields after a space: "word/AB po:noun"
	for i := 0; i < len(line); i++ {
		if line[i] == ' ' && i+3 < len(line) && isMorphStart(line[i+1:]) {
			morph = line[i+1:] + " " + morph
			line = line[:i]
			break
		}
	}
	line = strings.TrimRight(line, " ")
	// find the first unescaped '/' (not at position 0)
	var b strings.Builder
	esc := false
	for i := 0; i < len(line); i++ {
		c := line[i]
		if c == '\\' && i+1 < len(line) && line[i+1] == '/' {
			esc = true
			b.WriteByte('/')
			i++
			continue
		}
		if c == '/' && i > 0 {
			if esc {
				return b.String(), line[i+1:], morph
			}
			return line[:i], line[i+1:], morph
		}
		b.WriteByte(c)
	}
	if esc {
		return b.String(), "", morph
	}
	return line, "", morph
}

// addPhonetic turns "ph:" fields into REP entries (Hunspell 1.7):
// "pretty ph:prity" -> prity->pretty, "ph:prity*" -> prit->prett,
// "ph:priti->pretti" -> priti->pretti.
func (d *Dict) addPhonetic(word, morph string) {
	a := d.a
	for _, f := range strings.Fields(morph) {
		if !strings.HasPrefix(f, "ph:") || len(a.reps) >= 4*d.lim.MaxTableLines {
			continue
		}
		ph := f[3:]
		if ph == "" {
			continue
		}
		to := word
		if i := strings.Index(ph, "->"); i > 0 && i < len(ph)-2 {
			ph, to = ph[:i], ph[i+2:]
		}
		if strings.HasSuffix(ph, "*") {
			ph = ph[:len(ph)-1]
			_, n1 := utf8.DecodeLastRuneInString(ph)
			_, n2 := utf8.DecodeLastRuneInString(to)
			if len(ph) > n1 && len(to) > n2 {
				ph, to = ph[:len(ph)-n1], to[:len(to)-n2]
			}
		}
		if ph == "" {
			continue
		}
		a.reps = append(a.reps, repEntry{from: ph, to: to})
		if capType(word, a.turkic) == capInit && capType(ph, a.turkic) == capNone {
			a.reps = append(a.reps, repEntry{from: initCap(ph, a.turkic), to: to})
		}
	}
}

func isMorphStart(s string) bool {
	// two ASCII lowercase letters and a colon ("po:", "st:", "is:")
	return len(s) >= 3 && s[0] >= 'a' && s[0] <= 'z' && s[1] >= 'a' && s[1] <= 'z' && s[2] == ':'
}

// addWord adds a dictionary word and, for mixed-case words, the hidden
// capitalized form used when checking all-caps text.
func (d *Dict) addWord(word string, fs flagSet) {
	if !utf8.ValidString(word) {
		return
	}
	d.words.add(word, fs)
	a := d.a
	ct := capType(word, a.turkic)
	if (ct == capHuh || ct == capHuhInit || (ct == capAll && len(fs) > 0)) && !fs.has(a.forbidden) {
		fs2 := append(append(flagSet(nil), fs...), a.onlyUpcase)
		fs2 = sortFlags(fs2)
		d.words.add(capitalize(word, a.turkic), fs2)
	}
}
