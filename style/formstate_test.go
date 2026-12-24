package style

import (
	"fmt"
	"math/rand"
	"strings"
	"testing"

	"browser/dom"
	"browser/html"
)

// Form control state changes (checkedness, selectedness, indeterminate,
// values, and the attributes behind form pseudo-classes) restyle only the
// controls and the elements depending on them (formstate.go); every step
// is compared with a fresh resolver, and the IDL changes must not fall
// back to the full flush.
func TestFormStateRandom(t *testing.T) {
	sheets := []string{
		`input:checked + label { color: rgb(1,0,0) } .k input:checked ~ span { padding-top: 5px }
input:indeterminate + label { margin-top: 11px } option:checked { padding-left: 12px }
select:has(option:checked) { margin-right: 6px } div:has(> input:checked) { margin-left: 7px }
input.a:placeholder-shown { margin-top: 4px } input:invalid + label { margin-bottom: 3px }
input:nth-child(even of :checked) { padding-right: 9px } li:has(:checked) + li { margin-top: 3px } input:disabled { opacity: 0.5 }`,
		`form:valid .ok { color: rgb(8,0,0) } form:invalid .ok { color: rgb(9,0,0) }
fieldset:invalid > legend { margin-left: 2px } input:required:valid { padding-left: 1px }
:default { margin-right: 10px } select:invalid { margin-top: 13px } input:in-range + label { padding-bottom: 2px }
p:has(input[type=radio]:checked) { margin-top: 14px } input:checked { margin-left: 15px }`,
		`input:indeterminate + label { margin-top: 11px } select option:checked { padding-left: 12px }
input:checked + label { color: rgb(1,0,0) } input:placeholder-shown + label { margin-left: 1px }`,
	}
	body := `<form id=f1><fieldset><legend>l</legend><input type=checkbox id=c1 required><label>c1</label>` +
		`<input type=radio name=r id=r1 required><label>r1</label><input type=radio name=r id=r2><label>r2</label></fieldset>` +
		`<p><input type=radio name=q id=q1><input type=radio name=q id=q2 checked></p>` +
		`<select id=s1 required><option value="">-</option><option>a</option><option>b</option></select>` +
		`<input id=t1 class=a placeholder=p required><label>t</label><input type=number id=n1 min=1 max=3><label>n</label>` +
		`<button>b1</button><p class=ok>ok</p></form>` +
		`<div><input type=checkbox id=c2><label>c2</label><span>s</span></div>` +
		`<ul><li><input type=checkbox id=c3></li><li><input type=checkbox id=c4 checked></li><li>x</li><li><input type=checkbox id=c5></li></ul>`
	ids := []string{"c1", "r1", "r2", "q1", "q2", "s1", "t1", "n1", "c2", "c3", "c4", "c5"}
	for si, sheet := range sheets {
		for _, seed := range styleSeeds(30, 15) {
			rng := rand.New(rand.NewSource(seed))
			doc := html.ParseString(`<!DOCTYPE html><style>`+sheet+`</style><body class=k>`+body+`</body>`, html.ParseOptions{})
			r := newFullyTracked(doc)
			doc.Body().SetAttribute("data-x", "1") // (the first record makes the resolver incremental)
			for step := 0; step < 40; step++ {
				styleAll(doc, r)
				n := doc.GetElementByID(ids[rng.Intn(len(ids))])
				desc, idl := "", true
				switch k := rng.Intn(9); {
				case n.LocalName == "select":
					opts := n.Options()
					if k < 4 {
						i := rng.Intn(len(opts))
						n.SetSelectedIndex(i)
						desc = fmt.Sprintf("selectedIndex=%d", i)
					} else if k < 7 {
						o := opts[rng.Intn(len(opts))]
						v := rng.Intn(2) == 0
						o.SetSelected(v)
						desc = fmt.Sprintf("option %q selected=%v", o.TextContent(), v)
					} else {
						o := opts[rng.Intn(len(opts))]
						if o.HasAttribute("selected") {
							o.RemoveAttribute("selected")
						} else {
							o.SetAttribute("selected", "")
						}
						desc, idl = "toggle selected attr", false
					}
				case n.InputType() == "text" || n.InputType() == "number":
					if k < 6 {
						v := []string{"", "x", "2", "7"}[rng.Intn(4)]
						n.SetValue(v)
						desc = fmt.Sprintf("value=%q", v)
					} else {
						attr := []string{"required", "disabled", "value"}[rng.Intn(3)]
						if n.HasAttribute(attr) {
							n.RemoveAttribute(attr)
						} else {
							n.SetAttribute(attr, "2")
						}
						desc, idl = "toggle "+attr, false
					}
				default:
					switch {
					case k < 5:
						v := !n.Checked()
						if rng.Intn(4) == 0 {
							v = n.Checked() // same-value assignment
						}
						n.SetChecked(v)
						desc = fmt.Sprintf("checked=%v", v)
					case k < 7:
						v := !n.Indeterminate()
						n.SetIndeterminate(v)
						desc = fmt.Sprintf("indeterminate=%v", v)
					case k < 8:
						attr := []string{"checked", "required", "disabled"}[rng.Intn(3)]
						if n.HasAttribute(attr) {
							n.RemoveAttribute(attr)
						} else {
							n.SetAttribute(attr, "")
						}
						desc, idl = "toggle "+attr, false
					default:
						// radio group moves: name and type changes
						if rng.Intn(2) == 0 {
							v := []string{"r", "q", ""}[rng.Intn(3)]
							n.SetAttribute("name", v)
							desc = "name=" + v
						} else {
							v := []string{"radio", "checkbox"}[rng.Intn(2)]
							n.SetAttribute("type", v)
							desc = "type=" + v
						}
						idl = false
					}
				}
				if idl && !r.clean {
					t.Fatalf("sheet %d seed %d step %d: #%s %s took the full flush", si, seed, step, n.ID(), desc)
				}
				compareAll(t, fmt.Sprintf("sheet %d seed %d step %d (#%s %s)", si, seed, step, n.ID(), desc), doc, r)
				if t.Failed() {
					return
				}
			}
		}
	}
}

// Toggling a checkbox keeps the styles of unrelated elements (the cached
// pointers survive) on a page whose sheets use :checked.
func TestCheckboxToggleScoped(t *testing.T) {
	var b strings.Builder
	b.WriteString(`<!DOCTYPE html><style>p { margin: 1px } input:checked + label { color: rgb(1,2,3) } form:invalid { margin-top: 1px }</style><body><form>`)
	for i := 0; i < 200; i++ {
		b.WriteString(`<p>x</p>`)
	}
	b.WriteString(`<input type=checkbox id=c><label id=l>l</label></form></body>`)
	doc := html.ParseString(b.String(), html.ParseOptions{})
	r := newFullyTracked(doc)
	doc.Body().SetAttribute("data-x", "1")
	styleAll(doc, r)
	before := map[*dom.Node]any{}
	doc.Walk(func(n *dom.Node) bool {
		if n.Type == dom.ElementNode {
			before[n] = r.Style(n)
		}
		return true
	})
	c, l := doc.GetElementByID("c"), doc.GetElementByID("l")
	c.SetChecked(true)
	if !r.clean {
		t.Fatal("checkbox toggle took the full flush")
	}
	kept := 0
	doc.Walk(func(n *dom.Node) bool {
		if n.Type == dom.ElementNode && any(r.Style(n)) == before[n] {
			kept++
		}
		return true
	})
	if want := len(before) - 3; kept < want {
		t.Errorf("%d of %d styles kept, want at least %d", kept, len(before), want)
	}
	if any(r.Style(l)) == before[l] {
		t.Error("the label's style was kept")
	}
	compareAll(t, "after toggle", doc, r)
}

// BenchmarkCheckboxToggle: a checkbox toggle on a 4000-element page whose
// sheets use :checked and :has(:checked), restyled through Settle;
// "unrecorded" is the full flush every such toggle used to cost.
func BenchmarkCheckboxToggle(b *testing.B) {
	var sb strings.Builder
	sb.WriteString(`<!DOCTYPE html><style>p { margin: 1px } .c:checked + label { color: rgb(1,2,3) }
li:has(:checked) { background: rgb(9,9,9) } form:invalid { margin-top: 1px } div.x p:nth-child(2n) { padding: 1px }</style><body><form><ul>`)
	for i := 0; i < 1000; i++ {
		sb.WriteString(`<li><div class=x><p>a</p><p>b</p></div></li>`)
	}
	sb.WriteString(`<li><input type=checkbox class=c id=c><label>l</label></li></ul></form></body>`)
	for _, mode := range []string{"targeted", "unrecorded"} {
		b.Run(mode, func(b *testing.B) {
			doc := html.ParseString(sb.String(), html.ParseOptions{})
			r := newFullyTracked(doc)
			doc.Body().SetAttribute("data-x", "1")
			styleAll(doc, r)
			c := doc.GetElementByID("c")
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				c.SetChecked(!c.Checked())
				if mode == "unrecorded" {
					doc.BumpVersion()
				}
				r.Settle()
				styleAll(doc, r)
			}
		})
	}
}
