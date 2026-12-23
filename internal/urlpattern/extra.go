package urlpattern

import (
	"strings"

	"browser/internal/whatwgurl"
)

// Tentative extensions tested by WPT (urlpattern-compare.tentative and
// urlpattern-generate.tentative), following Chromium's behaviour.

// CompareComponent implements URLPattern.compareComponent(component,
// left, right): -1, 0 or 1 ordering the component's part lists from less
// to more specific.
func CompareComponent(i int, left, right *Pattern) int {
	return comparePartLists(left.comps[i].parts, right.comps[i].parts)
}

func comparePartLists(l, r []part) int {
	i := 0
	for ; i < len(l) && i < len(r); i++ {
		if c := comparePart(&l[i], &r[i]); c != 0 {
			return c
		}
	}
	empty := part{typ: partFixed, mod: modNone}
	switch {
	case i < len(l):
		return comparePart(&l[i], &empty)
	case i < len(r):
		return comparePart(&empty, &r[i])
	}
	return 0
}

func sign(n int) int {
	switch {
	case n < 0:
		return -1
	case n > 0:
		return 1
	}
	return 0
}

// comparePart orders parts by type (fixed > regexp > segment wildcard >
// full wildcard), then modifier (none > one-or-more > optional >
// zero-or-more), then prefix, value and suffix. Names are ignored.
func comparePart(a, b *part) int {
	if a.typ != b.typ {
		return sign(int(a.typ) - int(b.typ))
	}
	if a.mod != b.mod {
		return sign(int(a.mod) - int(b.mod))
	}
	if c := strings.Compare(a.prefix, b.prefix); c != 0 {
		return c
	}
	if c := strings.Compare(a.value, b.value); c != 0 {
		return c
	}
	return strings.Compare(a.suffix, b.suffix)
}

// maxGenerateOutput caps the length of a Generate result: the URL
// parser's input limit (a longer component could not be part of a URL).
const maxGenerateOutput = whatwgurl.MaxInput

// Generate implements URLPattern.prototype.generate(component, groups):
// it substitutes groups into a component made only of fixed text and
// unmodified named segment wildcards, encoding each value with the
// component's canonicalization. lookup returns a group's value.
func (p *Pattern) Generate(i int, lookup func(name string) (string, bool)) (string, error) {
	c := p.comps[i]
	var b strings.Builder
	for k := range c.parts {
		pt := &c.parts[k]
		if pt.mod != modNone {
			return "", errorf("generate: groups with modifiers are not supported")
		}
		if pt.typ == partFixed {
			if b.Len()+len(pt.value) > maxGenerateOutput {
				return "", errorf("generate: result too long")
			}
			b.WriteString(pt.value)
			continue
		}
		if pt.typ != partSegmentWildcard {
			return "", errorf("generate: only named segment groups are supported")
		}
		v, ok := lookup(pt.name)
		if !ok {
			return "", errorf("generate: missing group %q", pt.name)
		}
		if len(v) > MaxPatternLength {
			return "", errorf("generate: group value too long")
		}
		enc, err := c.encode(v)
		if err != nil {
			return "", err
		}
		if enc == "" || (c.opts.delimiter != "" && strings.Contains(enc, c.opts.delimiter)) {
			return "", errorf("generate: invalid value for group %q", pt.name)
		}
		if b.Len()+len(pt.prefix)+len(enc)+len(pt.suffix) > maxGenerateOutput {
			return "", errorf("generate: result too long")
		}
		b.WriteString(pt.prefix)
		b.WriteString(enc)
		b.WriteString(pt.suffix)
	}
	return b.String(), nil
}
