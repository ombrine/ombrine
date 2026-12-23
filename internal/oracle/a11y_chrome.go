//go:build linux

package oracle

import (
	"context"
	"encoding/json"
	"strconv"
)

// AXEntry is one accessibility node of a reference or our tree, keyed by
// the DOM path of the node it belongs to (child indexes over all child
// node types from the document, "#" for a nested document: see
// a11yPathKey).
type AXEntry struct {
	Path    string `json:"path"`
	Tag     string `json:"tag,omitempty"` // element local name, "#text" for text nodes
	Role    string `json:"role"`
	Name    string `json:"name,omitempty"`
	Ignored bool   `json:"ignored,omitempty"`
	Depth   int    `json:"depth"` // depth in the (unignored) accessibility tree
}

type cdpAXValue struct {
	Type  string          `json:"type"`
	Value json.RawMessage `json:"value"`
}

func (v *cdpAXValue) str() string {
	if v == nil || len(v.Value) == 0 {
		return ""
	}
	var s string
	if json.Unmarshal(v.Value, &s) == nil {
		return s
	}
	return string(v.Value)
}

type cdpAXNode struct {
	NodeID           string      `json:"nodeId"`
	Ignored          bool        `json:"ignored"`
	Role             *cdpAXValue `json:"role"`
	ChromeRole       *cdpAXValue `json:"chromeRole"`
	Name             *cdpAXValue `json:"name"`
	ParentID         string      `json:"parentId"`
	ChildIDs         []string    `json:"childIds"`
	BackendDOMNodeID int64       `json:"backendDOMNodeId"`
}

type cdpDOMNode struct {
	BackendNodeID   int64        `json:"backendNodeId"`
	NodeType        int          `json:"nodeType"`
	NodeName        string       `json:"nodeName"`
	LocalName       string       `json:"localName"`
	Children        []cdpDOMNode `json:"children"`
	ContentDocument *cdpDOMNode  `json:"contentDocument"`
	ShadowRoots     []cdpDOMNode `json:"shadowRoots"`
	TemplateContent *cdpDOMNode  `json:"templateContent"`
	PseudoElements  []cdpDOMNode `json:"pseudoElements"`
}

// ChromeAXTree returns Chromium's full accessibility tree of the tab's
// main frame (Accessibility.getFullAXTree), keyed by DOM path. Nodes
// without a DOM node (pseudo-element text, inline text boxes) are dropped;
// ignored nodes are kept with Ignored set.
func ChromeAXTree(ctx context.Context, t *Tab) ([]AXEntry, error) {
	if err := t.Call(ctx, "Accessibility.enable", nil, nil); err != nil {
		return nil, err
	}
	var doc struct {
		Root cdpDOMNode `json:"root"`
	}
	if err := t.Call(ctx, "DOM.getDocument", map[string]any{"depth": -1, "pierce": true}, &doc); err != nil {
		return nil, err
	}
	paths := map[int64]string{}
	tags := map[int64]string{}
	var walk func(n *cdpDOMNode, path string, depth int)
	walk = func(n *cdpDOMNode, path string, depth int) {
		if depth > 512 {
			return
		}
		paths[n.BackendNodeID] = path
		switch n.NodeType {
		case 1:
			tags[n.BackendNodeID] = n.LocalName
		case 3:
			tags[n.BackendNodeID] = "#text"
		}
		for i := range n.Children {
			walk(&n.Children[i], path+"/"+strconv.Itoa(i), depth+1)
		}
		if n.ContentDocument != nil {
			walk(n.ContentDocument, path+"/#", depth+1)
		}
		for i := range n.ShadowRoots {
			walk(&n.ShadowRoots[i], path+"/s"+strconv.Itoa(i), depth+1)
		}
	}
	walk(&doc.Root, "", 0)
	var r struct {
		Nodes []cdpAXNode `json:"nodes"`
	}
	if err := t.Call(ctx, "Accessibility.getFullAXTree", map[string]any{}, &r); err != nil {
		return nil, err
	}
	byID := map[string]*cdpAXNode{}
	for i := range r.Nodes {
		byID[r.Nodes[i].NodeID] = &r.Nodes[i]
	}
	var out []AXEntry
	var visit func(n *cdpAXNode, depth, guard int)
	visit = func(n *cdpAXNode, depth, guard int) {
		if guard > 2048 {
			return
		}
		d := depth
		if n.BackendDOMNodeID != 0 {
			if p, ok := paths[n.BackendDOMNodeID]; ok {
				out = append(out, AXEntry{
					Path: p, Tag: tags[n.BackendDOMNodeID], Role: n.Role.str(), Name: n.Name.str(),
					Ignored: n.Ignored, Depth: depth,
				})
			}
		}
		if !n.Ignored {
			d++
		}
		for _, c := range n.ChildIDs {
			if cn := byID[c]; cn != nil {
				visit(cn, d, guard+1)
			}
		}
	}
	for i := range r.Nodes {
		if r.Nodes[i].ParentID == "" {
			visit(&r.Nodes[i], 0, 0)
		}
	}
	return out, nil
}
