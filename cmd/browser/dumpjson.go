package main

import (
	"encoding/json"

	"browser/engine"
	"browser/textgrid"
)

// -dump -format=json: the text-mode rendering as one JSON object for
// scripts and agents: the page text (link markers [n] kept), the
// numbered links and the form controls.

type dumpJSON struct {
	URL      string        `json:"url"`
	Title    string        `json:"title"`
	Status   int           `json:"status,omitempty"` // HTTP status of the document (0: none)
	Text     string        `json:"text"`
	Links    []dumpLink    `json:"links"`
	Controls []dumpControl `json:"controls"`
}

type dumpLink struct {
	N      int    `json:"n"`
	Text   string `json:"text"`
	URL    string `json:"url"`
	Hidden bool   `json:"hidden,omitempty"` // not rendered (no cells)
}

type dumpControl struct {
	Kind        string   `json:"kind"` // text, textarea, checkbox, radio, select, button, file, other
	Type        string   `json:"type,omitempty"`
	Name        string   `json:"name,omitempty"`
	Label       string   `json:"label,omitempty"`
	Value       string   `json:"value,omitempty"`
	Placeholder string   `json:"placeholder,omitempty"`
	Checked     bool     `json:"checked,omitempty"`
	Disabled    bool     `json:"disabled,omitempty"`
	Options     []string `json:"options,omitempty"`
	Selected    []string `json:"selected,omitempty"`
}

var dumpKinds = map[textgrid.ElemKind]string{
	textgrid.ElemText: "text", textgrid.ElemTextArea: "textarea", textgrid.ElemCheckbox: "checkbox",
	textgrid.ElemRadio: "radio", textgrid.ElemSelect: "select", textgrid.ElemButton: "button",
	textgrid.ElemFile: "file", textgrid.ElemOther: "other",
}

// buildDumpJSON describes grid g of a page (info: its document).
func buildDumpJSON(g *textgrid.Grid, info engine.AgentInfo, noNumbers bool) dumpJSON {
	out := dumpJSON{URL: info.URL, Title: info.Title, Status: info.Status, Links: []dumpLink{}, Controls: []dumpControl{}}
	out.Text = g.Dump(textgrid.DumpOptions{NoNumbers: noNumbers, NoReferences: true})
	for i := range g.Elems {
		e := &g.Elems[i]
		if e.Kind == textgrid.ElemLink {
			out.Links = append(out.Links, dumpLink{N: e.N, Text: e.Text, URL: e.URL, Hidden: len(e.Rects) == 0})
			continue
		}
		c := dumpControl{Kind: dumpKinds[e.Kind], Type: e.Type, Name: e.Name, Label: e.Label, Value: e.Value,
			Placeholder: e.Placeholder, Checked: e.Checked, Disabled: e.Disabled}
		if c.Label == "" {
			c.Label = e.Text
		}
		if e.Kind == textgrid.ElemFile {
			c.Value = "" // never echo local paths
		}
		for _, o := range e.Options {
			c.Options = append(c.Options, o.Label)
			if o.Selected {
				c.Selected = append(c.Selected, o.Label)
			}
		}
		out.Controls = append(out.Controls, c)
	}
	return out
}

// marshalDumpJSON encodes d (indented, no HTML escaping).
func marshalDumpJSON(d dumpJSON) ([]byte, error) {
	b, err := json.MarshalIndent(d, "", "  ")
	if err != nil {
		return nil, err
	}
	return append(b, '\n'), nil
}
