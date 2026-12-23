package webvtt

import (
	"strings"
	"time"
	"unicode/utf8"
)

// NodeKind classifies cue text nodes.
type NodeKind int

const (
	NodeText NodeKind = iota
	NodeClass         // <c>
	NodeItalic        // <i>
	NodeBold          // <b>
	NodeUnderline     // <u>
	NodeRuby          // <ruby>
	NodeRubyText      // <rt>
	NodeVoice         // <v>
	NodeLang          // <lang>
	NodeTimestamp     // <00:00.000> (processing instruction "timestamp")
)

// Node is a WebVTT internal node object or leaf.
type Node struct {
	Kind       NodeKind
	Text       string        // NodeText
	Classes    []string      // applicable classes
	Annotation string        // <v> voice name, <lang> language
	Time       time.Duration // NodeTimestamp
	Children   []*Node
}

// Tag returns the HTML element name getCueAsHTML uses for the node
// ("span" for c/v/lang, i, b, u, ruby, rt).
func (n *Node) Tag() string {
	switch n.Kind {
	case NodeItalic:
		return "i"
	case NodeBold:
		return "b"
	case NodeUnderline:
		return "u"
	case NodeRuby:
		return "ruby"
	case NodeRubyText:
		return "rt"
	case NodeClass, NodeVoice, NodeLang:
		return "span"
	}
	return ""
}

// ParseCueText runs the WebVTT cue text parsing rules and returns the
// root's children.
func ParseCueText(s string) []*Node {
	if len(s) > MaxCueText {
		s = s[:MaxCueText]
	}
	root := &Node{Kind: NodeClass}
	stack := []*Node{root}
	count := 0
	cur := func() *Node { return stack[len(stack)-1] }
	add := func(n *Node) bool {
		if count >= MaxNodes {
			return false
		}
		count++
		p := cur()
		p.Children = append(p.Children, n)
		return true
	}
	i := 0
	var text strings.Builder
	flush := func() {
		if text.Len() > 0 {
			add(&Node{Kind: NodeText, Text: text.String()})
			text.Reset()
		}
	}
	for i < len(s) {
		c := s[i]
		switch c {
		case '&':
			r, n := charRef(s[i:])
			text.WriteString(r)
			i += n
		case '<':
			end := strings.IndexByte(s[i:], '>')
			var tag string
			if end < 0 {
				tag = s[i+1:]
				i = len(s)
			} else {
				tag = s[i+1 : i+end]
				i += end + 1
			}
			flush()
			if strings.HasPrefix(tag, "/") {
				name := tag[1:]
				if k := strings.IndexAny(name, " \t\n\f\r."); k >= 0 {
					name = name[:k]
				}
				kind, ok := tagKind(name)
				if !ok {
					break
				}
				if kind == NodeRuby && cur().Kind == NodeRubyText && len(stack) > 2 {
					stack = stack[:len(stack)-2]
					break
				}
				if len(stack) > 1 && cur().Kind == kind {
					stack = stack[:len(stack)-1]
				}
				break
			}
			if len(tag) > 0 && tag[0] >= '0' && tag[0] <= '9' {
				if t, ok := ParseTimestamp(strings.TrimSpace(tag)); ok {
					add(&Node{Kind: NodeTimestamp, Time: t})
				}
				break
			}
			// start tag: name[.class...][ annotation]
			nameCls, annot, _ := strings.Cut(tag, " ")
			if k := strings.IndexAny(nameCls, "\t\n\f"); k >= 0 {
				annot = nameCls[k+1:] + " " + annot
				nameCls = nameCls[:k]
			}
			parts := strings.Split(nameCls, ".")
			kind, ok := tagKind(parts[0])
			if !ok {
				break
			}
			if kind == NodeRubyText && cur().Kind != NodeRuby {
				break
			}
			n := &Node{Kind: kind}
			for _, cl := range parts[1:] {
				if cl != "" && len(n.Classes) < 32 {
					n.Classes = append(n.Classes, cl)
				}
			}
			if kind == NodeVoice || kind == NodeLang {
				n.Annotation = strings.Join(strings.Fields(annot), " ")
			}
			if !add(n) {
				return root.Children
			}
			if len(stack) < maxDepth {
				stack = append(stack, n)
			}
		default:
			_, sz := utf8.DecodeRuneInString(s[i:])
			text.WriteString(s[i : i+sz])
			i += sz
		}
	}
	flush()
	return root.Children
}

func tagKind(name string) (NodeKind, bool) {
	switch name {
	case "c":
		return NodeClass, true
	case "i":
		return NodeItalic, true
	case "b":
		return NodeBold, true
	case "u":
		return NodeUnderline, true
	case "ruby":
		return NodeRuby, true
	case "rt":
		return NodeRubyText, true
	case "v":
		return NodeVoice, true
	case "lang":
		return NodeLang, true
	}
	return 0, false
}

var namedRefs = map[string]string{
	"amp": "&", "lt": "<", "gt": ">", "lrm": "\u200e", "rlm": "\u200f", "nbsp": "\u00a0", "quot": "\"", "apos": "'",
}

// charRef decodes a character reference at the start of s ("&amp;").
func charRef(s string) (string, int) {
	end := strings.IndexByte(s, ';')
	if end < 2 || end > 12 {
		return "&", 1
	}
	name := s[1:end]
	if r, ok := namedRefs[name]; ok {
		return r, end + 1
	}
	if name[0] == '#' && len(name) > 1 {
		v := 0
		base := 10
		digits := name[1:]
		if digits[0] == 'x' || digits[0] == 'X' {
			base, digits = 16, digits[1:]
		}
		if digits == "" {
			return "&", 1
		}
		for _, ch := range digits {
			d := -1
			switch {
			case ch >= '0' && ch <= '9':
				d = int(ch - '0')
			case base == 16 && ch >= 'a' && ch <= 'f':
				d = int(ch-'a') + 10
			case base == 16 && ch >= 'A' && ch <= 'F':
				d = int(ch-'A') + 10
			}
			if d < 0 {
				return "&", 1
			}
			v = v*base + d
			if v > 0x10ffff {
				return "\ufffd", end + 1
			}
		}
		if v == 0 || v >= 0xd800 && v <= 0xdfff {
			return "\ufffd", end + 1
		}
		return string(rune(v)), end + 1
	}
	return "&", 1
}

// PlainText returns the text of a node tree (for rendering without
// styling and for tests), with ruby text dropped.
func PlainText(nodes []*Node) string {
	var b strings.Builder
	var walk func([]*Node, int)
	walk = func(ns []*Node, d int) {
		if d > maxDepth {
			return
		}
		for _, n := range ns {
			switch n.Kind {
			case NodeText:
				b.WriteString(n.Text)
			case NodeRubyText, NodeTimestamp:
			default:
				walk(n.Children, d+1)
			}
		}
	}
	walk(nodes, 0)
	return b.String()
}
