package svg

import (
	"net/url"
	"strconv"
	"strings"

	"browser/dom"
)

// ApplyFragment applies the fragment identifier of an SVG image's URL
// (sprite.svg#name; SVG 2 §16.1.2 "SVG fragment identifiers") to doc, a
// document parsed for that URL alone and not yet shared with any other
// goroutine:
//
//   - svgView(viewBox(...);preserveAspectRatio(...)) overrides the root's
//     view specification;
//   - an id naming a <view> element overrides the view specification of
//     the view's closest <svg> ancestor with the view's viewBox (when
//     valid) and preserveAspectRatio, as Chromium does (icon sprites:
//     each icon is a <view> of one sheet);
//   - an id naming any element makes it the :target element (sprite
//     "stacks" showing g:target only).
//
// frag is the fragment without '#', percent-encoded or not. Anything else
// leaves doc unchanged.
func ApplyFragment(doc *dom.Document, frag string) {
	if doc == nil || frag == "" || len(frag) > 4096 {
		return
	}
	if s, err := url.PathUnescape(frag); err == nil {
		frag = s
	}
	root := doc.DocumentElement()
	if !isSVG(root, "svg") {
		return
	}
	if strings.HasPrefix(frag, "svgView(") {
		if vb, par, ok := parseSVGView(frag); ok {
			if vb != "" {
				root.SetAttribute("viewBox", vb)
			}
			if par != "" {
				root.SetAttribute("preserveAspectRatio", par)
			}
		}
		return
	}
	el := doc.GetElementByID(frag)
	if el == nil {
		return
	}
	doc.SetTarget(el)
	if !isSVG(el, "view") {
		return
	}
	var owner *dom.Node
	for p, i := el.Parent, 0; p != nil && i < MaxDepth; p, i = p.Parent, i+1 {
		if isSVG(p, "svg") {
			owner = p
			break
		}
	}
	if owner == nil {
		return
	}
	if vb, ok := el.GetAttribute("viewBox"); ok {
		if _, st := parseViewBox(vb); st == vbValid {
			owner.SetAttribute("viewBox", vb)
		}
	}
	par, _ := el.GetAttribute("preserveAspectRatio")
	if a := ParseAspect(par); a == defaultAspect {
		owner.RemoveAttribute("preserveAspectRatio")
	} else {
		owner.SetAttribute("preserveAspectRatio", par)
	}
}

// parseSVGView parses svgView(<spec>;...) into a viewBox and a
// preserveAspectRatio attribute value ("" when absent). An unknown or
// malformed item makes the whole fragment invalid; transform(...) and
// zoomAndPan(...) are accepted and ignored.
func parseSVGView(s string) (viewBox, par string, ok bool) {
	if !strings.HasPrefix(s, "svgView(") || !strings.HasSuffix(s, ")") {
		return "", "", false
	}
	body := s[len("svgView(") : len(s)-1]
	for item := range strings.SplitSeq(body, ";") {
		item = strings.TrimSpace(item)
		if item == "" {
			continue
		}
		open := strings.IndexByte(item, '(')
		if open < 0 || !strings.HasSuffix(item, ")") {
			return "", "", false
		}
		name, arg := item[:open], item[open+1:len(item)-1]
		switch name {
		case "viewBox":
			f := strings.FieldsFunc(arg, func(r rune) bool { return r == ',' || r == ' ' || r == '\t' || r == '\n' || r == '\r' })
			if len(f) != 4 {
				return "", "", false
			}
			for _, x := range f {
				if _, err := strconv.ParseFloat(x, 64); err != nil {
					return "", "", false
				}
			}
			vb := strings.Join(f, " ")
			if _, st := parseViewBox(vb); st != vbValid {
				return "", "", false
			}
			viewBox = vb
		case "preserveAspectRatio":
			f := strings.Fields(strings.ReplaceAll(arg, ",", " "))
			arg = strings.Join(f, " ")
			if len(f) == 0 || ParseAspect(arg) == defaultAspect && f[0] != "xMidYMid" && f[0] != "defer" {
				return "", "", false
			}
			par = arg
		case "transform", "zoomAndPan", "viewTarget":
		default:
			return "", "", false
		}
	}
	return viewBox, par, true
}
