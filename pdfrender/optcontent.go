package pdfrender

import (
	"browser/pdfread"
)

// Optional content (PDF 32000-1 8.11): marked content tagged /OC, form
// and image XObjects and annotations with an /OC entry are hidden when
// their optional content group (or membership dictionary) is off in the
// document's default viewing configuration (/OCProperties /D, including
// /AS /Event /View usage rules). Both /OCGs + /P and /VE visibility
// expressions are evaluated.

const (
	maxOCGs    = 4096
	maxASRules = 256
	maxASCats  = 32
	maxVEDepth = 32
	maxVENodes = 1024
)

// ocState returns the OCGs that are off in the default viewing
// configuration (computed once), after /BaseState, /ON, /OFF and /AS
// usage application rules for /Event /View.
func (r *Renderer) ocState() map[pdfread.Ref]bool {
	r.ocOnce.Do(func() {
		d := r.doc
		off := map[pdfread.Ref]bool{}
		props := d.Dict(d.Catalog()["OCProperties"])
		def := d.Dict(props["D"])
		if def == nil {
			r.ocOff = off
			return
		}
		refs := func(o pdfread.Object) []pdfread.Ref {
			var out []pdfread.Ref
			for i, x := range d.Array(o) {
				if i >= maxOCGs {
					break
				}
				if ref, ok := x.(pdfread.Ref); ok {
					out = append(out, ref)
				}
			}
			return out
		}
		if d.Name(def["BaseState"]) == "OFF" {
			for _, ref := range refs(props["OCGs"]) {
				off[ref] = true
			}
			for _, ref := range refs(def["ON"]) {
				delete(off, ref)
			}
		} else {
			for _, ref := range refs(def["OFF"]) {
				off[ref] = true
			}
		}
		// Apply /AS usage application rules for /Event /View (8.11.4.4).
		for i, entry := range d.Array(def["AS"]) {
			if i >= maxASRules {
				break
			}
			as := d.Dict(entry)
			if as == nil || d.Name(as["Event"]) != "View" {
				continue
			}
			hasView := false
			for j, c := range d.Array(as["Category"]) {
				if j >= maxASCats {
					break
				}
				if d.Name(c) == "View" {
					hasView = true
					break
				}
			}
			if !hasView {
				continue
			}
			for _, ref := range refs(as["OCGs"]) {
				ocg := d.Dict(ref)
				if ocg == nil {
					continue
				}
				view := d.Dict(d.Dict(ocg["Usage"])["View"])
				if view == nil {
					continue
				}
				switch d.Name(view["ViewState"]) {
				case "OFF":
					off[ref] = true
				case "ON":
					delete(off, ref)
				}
			}
		}
		r.ocOff = off
	})
	return r.ocOff
}

// ocVisible reports whether content marked with optional content o (an
// OCG or OCMD, usually a reference) is visible.
func (r *Renderer) ocVisible(o pdfread.Object) bool {
	off := r.ocState()
	d := r.doc
	dict := d.Dict(o)
	if dict == nil {
		return true
	}
	typ := d.Name(dict["Type"])
	isOCMD := typ == "OCMD" || (typ != "OCG" && (dict["VE"] != nil || dict["OCGs"] != nil))
	if !isOCMD {
		if len(off) == 0 {
			return true
		}
		ref, ok := o.(pdfread.Ref)
		return !ok || !off[ref]
	}
	// /VE takes precedence over /OCGs and /P (8.11.2.2.2).
	if dict["VE"] != nil {
		nodes := 0
		if v, ok := r.evalVE(dict["VE"], off, 0, &nodes, nil); ok {
			return v
		}
		return true
	}
	var groups []pdfread.Ref
	switch g := dict["OCGs"].(type) {
	case pdfread.Ref:
		if d.Name(d.Dict(g)["Type"]) == "OCG" {
			groups = append(groups, g)
		} else {
			for i, x := range d.Array(g) {
				if ref, ok := x.(pdfread.Ref); ok && i < maxOCGs {
					groups = append(groups, ref)
				}
			}
		}
	case pdfread.Array:
		for i, x := range g {
			if ref, ok := x.(pdfread.Ref); ok && i < maxOCGs {
				groups = append(groups, ref)
			}
		}
	}
	if len(groups) == 0 {
		return true
	}
	on, offN := 0, 0
	for _, g := range groups {
		if off[g] {
			offN++
		} else {
			on++
		}
	}
	switch d.Name(dict["P"]) {
	case "AllOn":
		return offN == 0
	case "AnyOff":
		return offN > 0
	case "AllOff":
		return on == 0
	default: // AnyOn
		return on > 0
	}
}

// evalVE evaluates a visibility expression (/VE, ISO 32000-1 8.11.2.2.2),
// bounded by depth, total visited nodes, and cycle detection on indirect
// sub-expressions. ok is false when the entry is malformed, cyclic, over
// budget, or has no valid operands.
func (r *Renderer) evalVE(o pdfread.Object, off map[pdfread.Ref]bool, depth int, nodes *int, onPath map[pdfread.Ref]bool) (val, ok bool) {
	if depth > maxVEDepth || *nodes >= maxVENodes {
		return false, false
	}
	*nodes++
	d := r.doc
	var arr pdfread.Array
	switch v := o.(type) {
	case pdfread.Ref:
		if onPath[v] {
			return false, false
		}
		res := d.Resolve(v)
		switch rv := res.(type) {
		case pdfread.Array:
			if onPath == nil {
				onPath = map[pdfread.Ref]bool{}
			}
			onPath[v] = true
			defer delete(onPath, v)
			arr = rv
		case pdfread.Dict:
			if depth == 0 || rv == nil {
				return false, false
			}
			return !off[v], true
		default:
			return false, false
		}
	case pdfread.Array:
		arr = v
	default:
		return false, false
	}
	if len(arr) < 2 {
		return false, false
	}
	n := min(len(arr), maxOCGs+1)
	switch d.Name(arr[0]) {
	case "Not":
		v, valid := r.evalVE(arr[1], off, depth+1, nodes, onPath)
		if !valid {
			return false, false
		}
		return !v, true
	case "And":
		any := false
		for i := 1; i < n; i++ {
			v, valid := r.evalVE(arr[i], off, depth+1, nodes, onPath)
			if !valid {
				continue
			}
			any = true
			if !v {
				return false, true
			}
		}
		if !any {
			return false, false
		}
		return true, true
	case "Or":
		any := false
		for i := 1; i < n; i++ {
			v, valid := r.evalVE(arr[i], off, depth+1, nodes, onPath)
			if !valid {
				continue
			}
			any = true
			if v {
				return true, true
			}
		}
		if !any {
			return false, false
		}
		return false, true
	default:
		return false, false
	}
}

// markedContent handles BMC/BDC/EMC; hidden optional content suppresses
// painting until the matching EMC.
func (in *interp) markedContent(op string, args []pdfread.Operand) {
	switch op {
	case "BMC":
		in.pushMC(false)
	case "BDC":
		hide := false
		if nameArg(args, 0) == "OC" && len(args) > 1 {
			prop := args[1].Obj
			if n, ok := prop.(pdfread.Name); ok {
				prop = in.r.doc.Dict(in.res["Properties"])[n]
			}
			hide = prop != nil && !in.r.ocVisible(prop)
		}
		in.pushMC(hide)
	case "EMC":
		if in.mcDepth > 0 {
			in.mcDepth--
			if in.mcDepth < len(in.mc) {
				if in.mc[in.mcDepth] {
					in.hidden--
				}
				in.mc = in.mc[:in.mcDepth]
			}
		}
	}
}

const maxMCDepth = 256

func (in *interp) pushMC(hide bool) {
	in.mcDepth++
	if len(in.mc) >= maxMCDepth {
		return // deeper sequences are tracked only by count (never hidden)
	}
	in.mc = append(in.mc, hide)
	if hide {
		in.hidden++
	}
}

// hiddenOp reports (and handles) an operator suppressed by hidden
// optional content: painting operators consume the path (applying a
// pending clip) and draw nothing.
func (in *interp) hiddenOp(op string) bool {
	if in.hidden <= 0 {
		return false
	}
	switch op {
	case "f", "F", "f*", "B", "B*", "b", "b*", "S", "s":
		in.endPath()
		return true
	case "sh", "Do", "BI", "Tj", "TJ", "'", "\"":
		return true
	}
	return false
}
