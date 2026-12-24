package pdfform

import (
	"errors"
	"fmt"

	"browser/pdfread"
)

// ErrNotSavable is returned by Save when a changed field cannot be
// written (its dictionary or a widget is a direct object).
var ErrNotSavable = errors.New("pdfform: field cannot be saved")

// Save returns the document with the current values as an incremental
// update (the original bytes unchanged, followed by the changed field
// and widget dictionaries and their new appearance streams). Without
// changes it returns the original bytes. A hybrid form's XFA entry is
// dropped when values change, so that XFA-aware viewers show the
// AcroForm values rather than the stale XFA data.
func (f *Form) Save() (out []byte, err error) {
	defer func() {
		if r := recover(); r != nil {
			out, err = nil, fmt.Errorf("pdfform: save: %v", r)
		}
	}()
	d := f.doc
	if !f.Modified() {
		return d.Data(), nil
	}
	objs := map[pdfread.Ref]pdfread.Object{}
	next := d.MaxObjectNumber() + 1
	alloc := func(o pdfread.Object) pdfread.Ref {
		r := pdfread.Ref{Num: next}
		next++
		objs[r] = o
		return r
	}
	// copies of the dictionaries being changed (a field dictionary may
	// also be its only widget)
	edited := map[pdfread.Ref]pdfread.Dict{}
	edit := func(r pdfread.Ref, src pdfread.Dict) pdfread.Dict {
		if e, ok := edited[r]; ok {
			return e
		}
		c := make(pdfread.Dict, len(src)+2)
		for k, v := range src {
			c[k] = v
		}
		edited[r] = c
		return c
	}
	var skipped error
	for _, fd := range f.Fields {
		f.mu.Lock()
		val := append([]string(nil), fd.value...)
		changed := !equalStrings(fd.value, fd.orig)
		f.mu.Unlock()
		if !changed {
			continue
		}
		if fd.ref.Num == 0 {
			skipped = fmt.Errorf("%w: %q", ErrNotSavable, fd.Name)
			continue
		}
		direct := false
		for _, w := range fd.Widgets {
			if w.Ref.Num == 0 {
				direct = true
			}
		}
		if direct {
			skipped = fmt.Errorf("%w: %q", ErrNotSavable, fd.Name)
			continue
		}
		nd := edit(fd.ref, fd.dict)
		switch fd.Kind {
		case Text, Combo:
			s := ""
			if len(val) > 0 {
				s = val[0]
			}
			nd["V"] = pdfread.EncodeTextString(s)
			delete(nd, "RV")
		case List:
			switch len(val) {
			case 0:
				delete(nd, "V")
			case 1:
				nd["V"] = pdfread.EncodeTextString(val[0])
			default:
				a := make(pdfread.Array, len(val))
				for i, v := range val {
					a[i] = pdfread.EncodeTextString(v)
				}
				nd["V"] = a
			}
			var idx pdfread.Array
			for i, o := range fd.Options {
				for _, v := range val {
					if v == o.Export {
						idx = append(idx, i)
						break
					}
				}
			}
			if len(idx) > 0 {
				nd["I"] = idx
			} else {
				delete(nd, "I")
			}
		case Check, Radio:
			if len(val) > 0 {
				nd["V"] = pdfread.Name(val[0])
			} else {
				nd["V"] = pdfread.Name("Off")
			}
		default:
			continue
		}
		for _, w := range fd.Widgets {
			wd := edit(w.Ref, w.dict)
			switch fd.Kind {
			case Check, Radio:
				on := len(val) > 0 && val[0] == w.OnState
				st := pdfread.Name("Off")
				if on {
					st = pdfread.Name(w.OnState)
				}
				wd["AS"] = st
				// no appearance of the on state (none at all, a single
				// stream, a dictionary without it): write both states
				if !w.hasAP || f.stateStream(w, true) == nil {
					onAP, offAP := f.buttonAppearance(w, true), f.buttonAppearance(w, false)
					if onAP != nil && offAP != nil { // (nil: a degenerate /Rect)
						wd["AP"] = pdfread.Dict{"N": pdfread.Dict{
							pdfread.Name(w.OnState): alloc(onAP),
							"Off":                   alloc(offAP),
						}}
					}
				}
			default:
				if s := f.generate(w, val); s != nil {
					wd["AP"] = pdfread.Dict{"N": alloc(s)}
				}
			}
		}
	}
	if len(edited) == 0 {
		if skipped != nil {
			return nil, skipped
		}
		return d.Data(), nil
	}
	for r, dict := range edited {
		objs[r] = dict
	}
	if f.XFA {
		// a hybrid form: drop the XFA so that the AcroForm values count
		if f.acroRef.Num != 0 {
			if _, done := edited[f.acroRef]; !done {
				a := edit(f.acroRef, f.acro)
				delete(a, "XFA")
				objs[f.acroRef] = a
			}
			if root, ok := d.Trailer()["Root"].(pdfread.Ref); ok && d.Catalog()["NeedsRendering"] != nil {
				cat := edit(root, d.Catalog())
				delete(cat, "NeedsRendering")
				objs[root] = cat
			}
		} else if root, ok := d.Trailer()["Root"].(pdfread.Ref); ok {
			cat := edit(root, d.Catalog())
			a := make(pdfread.Dict, len(f.acro))
			for k, v := range f.acro {
				if k != "XFA" {
					a[k] = v
				}
			}
			cat["AcroForm"] = a
			delete(cat, "NeedsRendering")
			objs[root] = cat
		}
	}
	out, err = d.WriteUpdate(objs)
	if err == nil && skipped != nil {
		err = skipped // written, but some fields were left out
	}
	return out, err
}
