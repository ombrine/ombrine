package contentblock

import (
	"sort"
	"strconv"
	"strings"
)

// Rule text for diagnostics (the request log): the deciding rule of a
// Decision rebuilt from its compiled form, in a normalized spelling
// (lower case, canonical option names), and the list it came from.

// RuleText returns the text of d's deciding rule ("" if none). d must
// come from this engine.
func (e *Engine) RuleText(d Decision) string {
	if e == nil || d.rule == 0 || int(d.rule) > len(e.filters) {
		return ""
	}
	id := d.rule - 1
	f := &e.filters[id]
	var b strings.Builder
	if f.flags&fException != 0 {
		b.WriteString("@@")
	}
	p := e.pattern(f)
	switch {
	case f.flags&fRegex != 0:
		b.WriteString("/" + p + "/")
	default:
		if f.flags&fHostAnchor != 0 {
			b.WriteString("||")
		} else if f.flags&fLeftAnchor != 0 {
			b.WriteString("|")
		} else if len(p) > 1 && p[0] == '/' && strings.HasSuffix(p, "/") {
			// "/ads/" as a plain substring must not read as a regex
			b.WriteString("*")
		}
		b.WriteString(p)
		if f.flags&fHostOnly != 0 {
			b.WriteString("^")
		}
		if f.flags&fRightAnchor != 0 {
			b.WriteString("|")
		}
	}
	var opts []string
	if f.flags&fThirdParty != 0 {
		opts = append(opts, "third-party")
	}
	if f.flags&fFirstParty != 0 {
		opts = append(opts, "first-party")
	}
	def := networkTypes
	if f.flags&fRemoveParam != 0 {
		def |= TypeDocument
	}
	if f.flags&fPageOnly == 0 && f.types != def {
		for i, n := range typeNames {
			if f.types&(1<<i) != 0 {
				opts = append(opts, n)
			}
		}
	}
	if f.flags&fImportant != 0 {
		opts = append(opts, "important")
	}
	if f.flags&fMatchCase != 0 {
		opts = append(opts, "match-case")
	}
	if f.flags&fElemHide != 0 {
		opts = append(opts, "elemhide")
	}
	if f.flags&fGenericHide != 0 {
		opts = append(opts, "generichide")
	}
	if f.flags&fSpecificHide != 0 {
		opts = append(opts, "specifichide")
	}
	if f.flags&(fRedirect|fRemoveParam) != 0 {
		v, prio, _ := e.aux(id)
		name := "redirect-rule"
		if f.flags&fRemoveParam != 0 {
			name = "removeparam"
		}
		if v != "" {
			name += "=" + v
			if prio != 0 {
				name += ":" + strconv.Itoa(prio)
			}
		}
		opts = append(opts, name)
	}
	if f.dom != 0 {
		if t := e.domainText(f.dom - 1); t != "" {
			opts = append(opts, "domain="+t)
		} else {
			opts = append(opts, "domain=…")
		}
	}
	if len(opts) > 0 {
		b.WriteString("$" + strings.Join(opts, ","))
	} else if b.Len() == 0 || b.String() == "@@" {
		b.WriteString("*")
	}
	return b.String()
}

// domainText returns the domain= option text of the domain list at off.
func (e *Engine) domainText(off uint32) string {
	if int(off)+1 >= len(e.domains) {
		return ""
	}
	v := e.domains[off+1]
	o, n := uint32(v>>32), uint32(v)&0xFFFF
	if uint64(o)+uint64(n) > uint64(len(e.arena)) {
		return ""
	}
	return e.arena[o : o+n]
}

// RuleList returns the ID of the list d's deciding rule came from ("" if
// none): a catalog list ID, BuiltinID or UserListID.
func (e *Engine) RuleList(d Decision) string {
	if e == nil || d.rule == 0 || len(e.listStart) == 0 {
		return ""
	}
	id := d.rule - 1
	i := sort.Search(len(e.listStart), func(m int) bool { return e.listStart[m] > id }) - 1
	if i < 0 {
		return ""
	}
	return e.listName[i]
}
