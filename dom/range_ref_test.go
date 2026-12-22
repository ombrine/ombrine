package dom

import "strings"

// Reference implementations: the contains()-based Range algorithms as they
// were before the O(depth + size) rewrite (range.go), used by
// TestRangeRewriteMatchesReference.

func (r *Range) refString() string {
	if r.startNode == r.endNode && r.startNode.IsText() {
		return UTF16Substring(r.startNode.Data, r.startOffset, r.endOffset-r.startOffset)
	}
	var sb strings.Builder
	if r.startNode.IsText() {
		sb.WriteString(UTF16Substring(r.startNode.Data, r.startOffset, r.startNode.Length()-r.startOffset))
	}
	root := r.root()
	for x := root; x != nil; x = x.NextInTree(root) {
		if x.IsText() && r.contains(x) {
			sb.WriteString(x.Data)
		}
	}
	if r.endNode.IsText() {
		sb.WriteString(UTF16Substring(r.endNode.Data, 0, r.endOffset))
	}
	return sb.String()
}

func (r *Range) refDeleteContents() error {
	if r.Collapsed() {
		return nil
	}
	sn, so, en, eo := r.startNode, r.startOffset, r.endNode, r.endOffset
	if sn == en && isCharData(sn) {
		return sn.ReplaceData(so, eo-so, "")
	}
	var toRemove []*Node
	root := r.root()
	for x := root; x != nil; {
		if r.contains(x) {
			toRemove = append(toRemove, x)
			x = x.NextSkippingChildren(root)
			continue
		}
		x = x.NextInTree(root)
	}
	var newNode *Node
	var newOffset int
	if sn.IsInclusiveAncestorOf(en) {
		newNode, newOffset = sn, so
	} else {
		ref := sn
		for ref.Parent != nil && !ref.Parent.IsInclusiveAncestorOf(en) {
			ref = ref.Parent
		}
		newNode, newOffset = ref.Parent, ref.Index()+1
	}
	if isCharData(sn) {
		sn.ReplaceData(so, sn.Length()-so, "")
	}
	for _, x := range toRemove {
		x.Remove()
	}
	if isCharData(en) {
		en.ReplaceData(0, eo, "")
	}
	r.startNode, r.startOffset = newNode, newOffset
	r.endNode, r.endOffset = newNode, newOffset
	return nil
}

func (r *Range) refExtractOrClone(extract bool, depth int) (*Node, error) {
	doc := r.startNode.OwnerDocument
	frag := doc.CreateDocumentFragment()
	if r.Collapsed() {
		return frag, nil
	}
	if depth > 4096 {
		return frag, nil
	}
	sn, so, en, eo := r.startNode, r.startOffset, r.endNode, r.endOffset
	if sn == en && isCharData(sn) {
		c := sn.Clone(false)
		c.Data = UTF16Substring(sn.Data, so, eo-so)
		frag.AppendChild(c)
		if extract {
			sn.ReplaceData(so, eo-so, "")
		}
		return frag, nil
	}
	common := sn
	for !common.IsInclusiveAncestorOf(en) {
		common = common.Parent
	}
	var firstPC, lastPC *Node
	if !sn.IsInclusiveAncestorOf(en) {
		for c := common.FirstChild; c != nil; c = c.NextSibling {
			if r.partiallyContains(c) {
				firstPC = c
				break
			}
		}
	}
	if !en.IsInclusiveAncestorOf(sn) {
		for c := common.LastChild; c != nil; c = c.PrevSibling {
			if r.partiallyContains(c) {
				lastPC = c
				break
			}
		}
	}
	var contained []*Node
	for c := common.FirstChild; c != nil; c = c.NextSibling {
		if r.contains(c) {
			if c.Type == DocumentTypeNode {
				return nil, newErr("HierarchyRequestError", "range contains a doctype")
			}
			contained = append(contained, c)
		}
	}
	var newNode *Node
	var newOffset int
	if extract {
		if sn.IsInclusiveAncestorOf(en) {
			newNode, newOffset = sn, so
		} else {
			ref := sn
			for ref.Parent != nil && !ref.Parent.IsInclusiveAncestorOf(en) {
				ref = ref.Parent
			}
			newNode, newOffset = ref.Parent, ref.Index()+1
		}
	}
	if firstPC != nil && isCharData(firstPC) {
		c := sn.Clone(false)
		c.Data = UTF16Substring(sn.Data, so, sn.Length()-so)
		frag.AppendChild(c)
		if extract {
			sn.ReplaceData(so, sn.Length()-so, "")
		}
	} else if firstPC != nil {
		c := firstPC.Clone(false)
		frag.AppendChild(c)
		sub := &Range{doc: doc, startNode: sn, startOffset: so, endNode: firstPC, endOffset: firstPC.Length()}
		sf, err := sub.refExtractOrClone(extract, depth+1)
		if err != nil {
			return nil, err
		}
		c.AppendChild(sf)
	}
	for _, c := range contained {
		if extract {
			frag.AppendChild(c)
		} else {
			frag.AppendChild(c.Clone(true))
		}
	}
	if lastPC != nil && isCharData(lastPC) {
		c := en.Clone(false)
		c.Data = UTF16Substring(en.Data, 0, eo)
		frag.AppendChild(c)
		if extract {
			en.ReplaceData(0, eo, "")
		}
	} else if lastPC != nil {
		c := lastPC.Clone(false)
		frag.AppendChild(c)
		sub := &Range{doc: doc, startNode: lastPC, startOffset: 0, endNode: en, endOffset: eo}
		sf, err := sub.refExtractOrClone(extract, depth+1)
		if err != nil {
			return nil, err
		}
		c.AppendChild(sf)
	}
	if extract {
		r.startNode, r.startOffset = newNode, newOffset
		r.endNode, r.endOffset = newNode, newOffset
	}
	return frag, nil
}

