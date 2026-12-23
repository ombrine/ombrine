package axtree

import (
	"strconv"
	"strings"

	"browser/a11y"
	"browser/css"
	"browser/dom"
)

// tableOf returns the <table> of a table part (row group, row, cell).
func (b *builder) tableOf(n *dom.Node) *dom.Node {
	for p, i := n.Parent, 0; p != nil && i < 4; p, i = p.Parent, i+1 {
		if p.IsHTMLElement("table") {
			return p
		}
		if !p.IsHTMLElement("tbody") && !p.IsHTMLElement("thead") && !p.IsHTMLElement("tfoot") && !p.IsHTMLElement("tr") {
			return nil
		}
	}
	return nil
}

// tableRows returns the rows of a table (direct and in row groups).
func tableRows(t *dom.Node, limit int) []*dom.Node {
	var rows []*dom.Node
	for c := t.FirstChild; c != nil && len(rows) < limit; c = c.NextSibling {
		switch {
		case c.IsHTMLElement("tr"):
			rows = append(rows, c)
		case c.IsHTMLElement("thead"), c.IsHTMLElement("tbody"), c.IsHTMLElement("tfoot"):
			for r := c.FirstChild; r != nil && len(rows) < limit; r = r.NextSibling {
				if r.IsHTMLElement("tr") {
					rows = append(rows, r)
				}
			}
		}
	}
	return rows
}

func rowCells(r *dom.Node) []*dom.Node {
	var cells []*dom.Node
	for c := r.FirstChild; c != nil && len(cells) < 10000; c = c.NextSibling {
		if c.IsHTMLElement("td") || c.IsHTMLElement("th") {
			cells = append(cells, c)
		}
	}
	return cells
}

// isDataTable is a simplified form of Chromium's layout-table heuristic:
// tables with explicit table semantics, captions, header cells, column
// groups, row groups other than tbody, or many rows are data tables.
func (b *builder) isDataTable(t *dom.Node) bool {
	if v, ok := b.dataTable[t]; ok {
		return v
	}
	v := b.computeDataTable(t)
	if b.dataTable != nil {
		b.dataTable[t] = v
	}
	return v
}

func (b *builder) computeDataTable(t *dom.Node) bool {
	if r, ok := explicitRole(t); ok {
		switch r {
		case a11y.RoleTable, a11y.RoleGrid, a11y.RoleTreeGrid:
			return true
		}
	}
	if t.IsContentEditable() {
		return true
	}
	if strings.TrimSpace(t.GetAttr("summary")) != "" || hasAuthorName(t) {
		return true
	}
	for c := t.FirstChild; c != nil; c = c.NextSibling {
		if c.IsHTMLElement("caption") || c.IsHTMLElement("thead") || c.IsHTMLElement("tfoot") ||
			c.IsHTMLElement("colgroup") || c.IsHTMLElement("col") {
			return true
		}
	}
	rows := tableRows(t, 4096)
	if len(rows) >= 20 {
		return true
	}
	maxCols := 0
	for _, r := range rows {
		cells := rowCells(r)
		if len(cells) > maxCols {
			maxCols = len(cells)
		}
		for _, c := range cells {
			if c.LocalName == "th" || c.HasAttribute("headers") || c.HasAttribute("scope") || c.HasAttribute("abbr") {
				return true
			}
			if r, ok := explicitRole(c); ok && (r == a11y.RoleColumnHeader || r == a11y.RoleRowHeader ||
				r == a11y.RoleCell || r == a11y.RoleGridCell) {
				return true
			}
		}
	}
	// Chromium's remaining signs: cells with borders or with a background
	// different from the table's, counted over the rendered cells
	d := b.docFor(t)
	tcs := b.style(d, t)
	valid, bordered, bg := 0, 0, 0
	for _, r := range rows {
		for _, c := range rowCells(r) {
			cs := b.style(d, c)
			if cs == nil || cs.Display.IsNone() {
				continue
			}
			if d != nil && d.Layout != nil {
				if bb, ok := d.Layout.BorderBox(c); !ok || bb.W() < 1 || bb.H() < 1 {
					continue
				}
			}
			valid++
			if cs.BorderTopWidth > 0 && cs.BorderBottomWidth > 0 && cs.BorderTopStyle != css.BorderStyleNone &&
				cs.BorderBottomStyle != css.BorderStyleNone {
				bordered++
			}
			if cs.BackgroundColor.A != 0 && (tcs == nil || cs.BackgroundColor != tcs.BackgroundColor) {
				bg++
			}
			if bordered >= 10 || bg >= 10 {
				return true
			}
		}
	}
	if valid <= 1 {
		return false
	}
	if v, ok := t.GetAttribute("border"); ok {
		if x, err := strconv.Atoi(strings.TrimSpace(v)); err != nil || x > 0 {
			return true
		}
	}
	need := valid / 2
	return bordered >= need || bg >= need
}

// docFor returns the document (with its style and layout) of n.
func (b *builder) docFor(n *dom.Node) *Doc {
	if n == nil || n.OwnerDocument == nil {
		return nil
	}
	if e := b.t.byNode[&n.OwnerDocument.Node]; e != nil && e.doc != nil {
		return e.doc
	}
	for _, d := range b.docsSeen {
		if d.Doc == n.OwnerDocument {
			return d
		}
	}
	return nil
}

// headerRole decides between columnheader and rowheader for a <th>.
func (b *builder) headerRole(th *dom.Node) a11y.Role {
	switch strings.ToLower(strings.TrimSpace(th.GetAttr("scope"))) {
	case "row", "rowgroup":
		return a11y.RoleRowHeader
	case "col", "colgroup":
		return a11y.RoleColumnHeader
	}
	row := th.Parent
	if row == nil {
		return a11y.RoleColumnHeader
	}
	if g := row.Parent; g != nil && g.IsHTMLElement("thead") {
		return a11y.RoleColumnHeader
	}
	cells := rowCells(row)
	if len(cells) > 1 && cells[0] == th {
		for _, c := range cells[1:] {
			if c.LocalName == "td" {
				return a11y.RoleRowHeader
			}
		}
	}
	return a11y.RoleColumnHeader
}

// cellPosition returns the 0-based row and column index of a cell and its
// spans (rowspans of earlier rows are not tracked).
func cellPosition(cell *dom.Node, table *dom.Node) (row, col, rowSpan, colSpan int32) {
	row, col, rowSpan, colSpan = -1, -1, 1, 1
	if v, ok := atoi32(cell.GetAttr("rowspan")); ok && v > 1 && v < 65534 {
		rowSpan = v
	}
	if v, ok := atoi32(cell.GetAttr("colspan")); ok && v > 1 && v < 1000 {
		colSpan = v
	}
	tr := cell.Parent
	if tr == nil || table == nil {
		return
	}
	for i, r := range tableRows(table, 65535) {
		if r == tr {
			row = int32(i)
			break
		}
	}
	c := int32(0)
	for _, x := range rowCells(tr) {
		if x == cell {
			col = c
			break
		}
		s := int32(1)
		if v, ok := atoi32(x.GetAttr("colspan")); ok && v > 1 && v < 1000 {
			s = v
		}
		c += s
	}
	return
}

// tableSize returns the number of rows and columns of a table.
func tableSize(t *dom.Node) (rows, cols int32) {
	rs := tableRows(t, 65535)
	for _, r := range rs {
		c := int32(0)
		for _, x := range rowCells(r) {
			s := int32(1)
			if v, ok := atoi32(x.GetAttr("colspan")); ok && v > 1 && v < 1000 {
				s = v
			}
			c += s
		}
		if c > cols {
			cols = c
		}
	}
	return int32(len(rs)), cols
}
