package dom

import (
	"strings"
	"unicode/utf16"
	"unicode/utf8"
)

// utf16Len returns the length of s in UTF-16 code units.
func utf16Len(s string) int {
	n := 0
	for i := 0; i < len(s); {
		c := s[i]
		if c < utf8.RuneSelf {
			n++
			i++
			continue
		}
		r, sz := utf8.DecodeRuneInString(s[i:])
		i += sz
		if r >= 0x10000 {
			n += 2
		} else {
			n++
		}
	}
	return n
}

// UTF16Len returns the length of s in UTF-16 code units (JS string length).
func UTF16Len(s string) int { return utf16Len(s) }

// utf16ByteOffset converts a UTF-16 offset into a byte offset in s. If the
// offset falls in the middle of a surrogate pair, it is rounded to the end of
// the pair. Offsets past the end return len(s).
func utf16ByteOffset(s string, off int) int {
	if off <= 0 {
		return 0
	}
	u := 0
	for i := 0; i < len(s); {
		if u >= off {
			return i
		}
		c := s[i]
		if c < utf8.RuneSelf {
			u++
			i++
			continue
		}
		r, sz := utf8.DecodeRuneInString(s[i:])
		i += sz
		if r >= 0x10000 {
			u += 2
		} else {
			u++
		}
	}
	return len(s)
}

// UTF16Substring returns the substring of s from UTF-16 offset start with count units.
func UTF16Substring(s string, start, count int) string {
	b := utf16ByteOffset(s, start)
	e := utf16ByteOffset(s, start+count)
	if e < b {
		e = b
	}
	return s[b:e]
}

// UTF16Units converts s to UTF-16 code units.
func UTF16Units(s string) []uint16 { return utf16.Encode([]rune(s)) }

// SubstringData implements CharacterData.substringData (UTF-16 offsets).
func (n *Node) SubstringData(offset, count int) (string, error) {
	length := n.Length()
	if offset < 0 || offset > length {
		return "", newErr("IndexSizeError", "offset out of range")
	}
	if count < 0 || offset+count > length {
		count = length - offset
	}
	return UTF16Substring(n.Data, offset, count), nil
}

// AppendData implements CharacterData.appendData.
func (n *Node) AppendData(s string) { n.ReplaceData(n.Length(), 0, s) }

// InsertData implements CharacterData.insertData.
func (n *Node) InsertData(offset int, s string) error { return n.ReplaceData(offset, 0, s) }

// DeleteData implements CharacterData.deleteData.
func (n *Node) DeleteData(offset, count int) error { return n.ReplaceData(offset, count, "") }

// SetData implements the CharacterData.data setter.
func (n *Node) SetData(s string) { n.ReplaceData(0, n.Length(), s) }

// ReplaceData implements "replace data" (UTF-16 offsets).
func (n *Node) ReplaceData(offset, count int, data string) error {
	if !n.IsCharacterData() {
		return nil
	}
	length := n.Length()
	if offset < 0 || offset > length {
		return newErr("IndexSizeError", "offset out of range")
	}
	if count < 0 || offset+count > length {
		count = length - offset
	}
	doc := n.OwnerDocument
	old := n.Data
	b := utf16ByteOffset(old, offset)
	e := utf16ByteOffset(old, offset+count)
	if b == len(old) {
		n.Data = old + data
	} else {
		n.Data = old[:b] + data + old[e:]
	}
	if len(data) > e-b {
		doc.charge(0, int64(len(data)-(e-b))) // budget.go
	}
	if len(doc.ranges) > 0 {
		doc.rangesReplaceData(n, offset, count, utf16Len(data))
	}
	doc.bump()
	// delivered after the change so synchronous observers see the new data
	doc.queueCharData(n, old)
	return nil
}

// AppendDataFast appends to a Text node's data without range adjustment;
// used by the HTML parser when coalescing text. A characterData record is
// still delivered if observers exist.
func (n *Node) AppendDataFast(s string) {
	doc := n.OwnerDocument
	if len(doc.observers) > 0 || len(doc.ranges) > 0 {
		n.ReplaceData(n.Length(), 0, s)
		return
	}
	n.Data += s
	doc.charge(0, int64(len(s))) // budget.go
	doc.bump()
}

// SetDataFast replaces the data of a character data node (used by the HTML
// parser when flushing buffered text). Live ranges are adjusted and a
// characterData record is delivered as for SetData.
func (n *Node) SetDataFast(s string) {
	doc := n.OwnerDocument
	if len(doc.observers) > 0 || len(doc.ranges) > 0 {
		n.ReplaceData(0, n.Length(), s)
		return
	}
	if len(s) > len(n.Data) {
		doc.charge(0, int64(len(s)-len(n.Data))) // budget.go
	}
	n.Data = s
	doc.bump()
}

// SplitText implements Text.splitText (UTF-16 offset).
func (n *Node) SplitText(offset int) (*Node, error) {
	length := n.Length()
	if offset < 0 || offset > length {
		return nil, newErr("IndexSizeError", "offset out of range")
	}
	count := length - offset
	newData := UTF16Substring(n.Data, offset, count)
	doc := n.OwnerDocument
	nn := doc.newNode(n.Type)
	nn.Data = newData
	parent := n.Parent
	if parent != nil {
		parent.insert(nn, n.NextSibling, false)
		if len(doc.ranges) > 0 {
			doc.rangesSplit(n, nn, offset, parent, n.Index())
		}
	}
	n.ReplaceData(offset, count, "")
	return nn, nil
}

// WholeText implements Text.wholeText.
func (n *Node) WholeText() string {
	start := n
	for start.PrevSibling != nil && start.PrevSibling.IsText() {
		start = start.PrevSibling
	}
	var sb strings.Builder
	for x := start; x != nil && x.IsText(); x = x.NextSibling {
		sb.WriteString(x.Data)
	}
	return sb.String()
}
