package profile

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"html"
	"io"
	"strconv"
	"strings"
	"time"
)

// Netscape bookmark file format (the HTML file Chrome, Firefox, Safari and
// Edge import and export):
//
//	<!DOCTYPE NETSCAPE-Bookmark-file-1>
//	<DL><p>
//	    <DT><H3 ADD_DATE="..." PERSONAL_TOOLBAR_FOLDER="true">Bookmarks bar</H3>
//	    <DL><p>
//	        <DT><A HREF="https://..." ADD_DATE="...">Title</A>
//	    </DL><p>
//	</DL><p>
//
// The importer is a small bounded scanner, not an HTML parser: an <H3>
// names a folder whose contents are the next <DL>, an <A HREF> is a
// bookmark, </DL> closes the current folder; everything else is ignored.
// Import files are untrusted: the input size, folder depth, item count
// and string lengths are bounded, and only http, https and file URLs are
// imported.

// MaxImportBytes bounds a bookmark file read by ImportHTML.
const MaxImportBytes = 32 << 20

const (
	// maxImportTag bounds a tag; a longer one is skipped. Browser exports
	// embed favicons as ICON="data:..." attributes of tens of KiB.
	maxImportTag   = 1 << 20
	maxImportStack = 4*MaxBookmarkDepth + 8
)

// ErrImportTooLarge is returned for bookmark files over MaxImportBytes.
var ErrImportTooLarge = errors.New("profile: bookmark file too large")

// ImportStats reports what ImportHTML did.
type ImportStats struct {
	Bookmarks int   // bookmarks added
	Folders   int   // folders added
	Skipped   int   // entries skipped (unsupported URL scheme, limits)
	Folder    int64 // folder the bookmarks were imported into (0: the roots)
}

type importNode struct {
	title   string
	url     string
	added   time.Time
	folder  bool
	toolbar bool
	depth   int // folder depth (the file's root: 0)
	kids    []*importNode
}

// parseNetscape parses a bookmark file into a tree (root is a folder).
func parseNetscape(data []byte, maxItems int) (*importNode, int) {
	root := &importNode{folder: true}
	stack := []*importNode{root}
	var pending *importNode // folder named by the last <H3>, waiting for its <DL>
	var capture *importNode // <H3> or <A> whose text is being read
	var text strings.Builder
	items, skipped, extra := 0, 0, 0
	cur := func() *importNode { return stack[len(stack)-1] }
	add := func(n *importNode) bool {
		if items >= maxItems {
			skipped++
			return false
		}
		items++
		p := cur()
		p.kids = append(p.kids, n)
		return true
	}
	finish := func() {
		if capture == nil {
			return
		}
		capture.title = truncTitle(strings.Join(strings.Fields(html.UnescapeString(text.String())), " "))
		text.Reset()
		n := capture
		capture = nil
		if n.folder {
			n.depth = cur().depth + 1
			if n.depth >= MaxBookmarkDepth {
				return // too deep: its contents go to the current folder
			}
			if add(n) {
				pending = n
			}
			return
		}
		if !importableURL(n.url) {
			skipped++
			return
		}
		add(n)
	}
	i := 0
	tagScanBudget := max(2*len(data), maxImportTag)
	for i < len(data) {
		lt := bytes.IndexByte(data[i:], '<')
		if lt < 0 {
			lt = len(data) - i
		}
		if capture != nil && text.Len() < 4*maxBookmarkTitle {
			text.Write(data[i : i+min(lt, 4*maxBookmarkTitle-text.Len())])
		}
		i += lt
		if i >= len(data) {
			break
		}
		// a tag at data[i]
		if bytes.HasPrefix(data[i:], []byte("<!--")) {
			e := bytes.Index(data[i+4:], []byte("-->"))
			if e < 0 {
				break
			}
			i += 4 + e + 3
			continue
		}
		gt, scanned, openQuote := tagEnd(data[i:])
		tagScanBudget -= scanned
		if gt < 0 {
			if scanned >= maxImportTag || tagScanBudget <= 0 {
				// overlong tag or exhausted scan budget: skip all of it
				// (scanning again from the next '<' inside would make
				// hostile files quadratic)
				if name, _ := splitTag(data[i+1 : i+min(len(data)-i, 64)]); name == "a" {
					skipped++
				}
				i += scanned
				continue
			}
			if !openQuote && i+scanned >= len(data) {
				// reached EOF without finding any unquoted '>': no more tags
				break
			}
			// unterminated tag: skip the '<'
			i++
			continue
		}
		tag := data[i+1 : i+gt]
		i += gt + 1
		name, attrs := splitTag(tag)
		switch name {
		case "dl":
			finish()
			switch {
			case len(stack) >= maxImportStack:
				extra++ // hostile nesting: stop descending
			case pending != nil:
				stack = append(stack, pending)
			default:
				// the file's outer <DL>, or a <DL> without its <H3>: its
				// items go to the current folder
				stack = append(stack, cur())
			}
			pending = nil
		case "/dl":
			finish()
			pending = nil
			if extra > 0 {
				extra--
			} else if len(stack) > 1 {
				stack = stack[:len(stack)-1]
			}
		case "h3":
			finish()
			pending = nil
			n := &importNode{folder: true, added: unixAttr(attrs["add_date"])}
			n.toolbar = strings.EqualFold(attrs["personal_toolbar_folder"], "true")
			capture = n
		case "a":
			finish()
			pending = nil
			capture = &importNode{url: strings.TrimSpace(html.UnescapeString(attrs["href"])), added: unixAttr(attrs["add_date"])}
		case "/h3", "/a", "dt", "dd", "hr", "/dt":
			finish()
		}
	}
	finish()
	return root, skipped
}

// tagEnd returns the index of the '>' closing the tag starting at s[0]
// ('<'), honouring quoted attribute values; -1 if none within
// maxImportTag bytes. scanned is how far it looked; openQuote reports
// whether scanning ended inside a quoted attribute value.
func tagEnd(s []byte) (end, scanned int, openQuote bool) {
	var q byte
	j := 1
	for ; j < len(s) && j < maxImportTag; j++ {
		c := s[j]
		switch {
		case q != 0:
			if c == q {
				q = 0
			}
		case c == '"' || c == '\'':
			q = c
		case c == '>':
			return j, j, false
		case c == '<' && j == 1:
			return -1, j, false
		}
	}
	return -1, j, q != 0
}

// splitTag returns the lower-case tag name ("/dl" for end tags) and the
// attributes (lower-case names) of a tag's inside.
func splitTag(tag []byte) (string, map[string]string) {
	j := 0
	if j < len(tag) && tag[j] == '/' {
		j++
	}
	for j < len(tag) && tag[j] != ' ' && tag[j] != '\t' && tag[j] != '\n' && tag[j] != '\r' && tag[j] != '/' {
		j++
	}
	name := strings.ToLower(string(tag[:j]))
	if name != "a" && name != "h3" {
		return name, nil
	}
	attrs := map[string]string{}
	s := tag[j:]
	for len(s) > 0 && len(attrs) < 32 {
		s = bytes.TrimLeft(s, " \t\r\n/")
		k := 0
		for k < len(s) && s[k] != '=' && s[k] != ' ' && s[k] != '\t' && s[k] != '\n' && s[k] != '\r' {
			k++
		}
		if k == 0 {
			break
		}
		key := strings.ToLower(string(s[:k]))
		s = bytes.TrimLeft(s[k:], " \t\r\n")
		val := ""
		if len(s) > 0 && s[0] == '=' {
			s = bytes.TrimLeft(s[1:], " \t\r\n")
			if len(s) > 0 && (s[0] == '"' || s[0] == '\'') {
				q := s[0]
				e := bytes.IndexByte(s[1:], q)
				if e < 0 {
					e = len(s) - 1
				}
				val = string(s[1 : 1+e])
				s = s[min(len(s), 2+e):]
			} else {
				e := 0
				for e < len(s) && s[e] != ' ' && s[e] != '\t' && s[e] != '\n' && s[e] != '\r' {
					e++
				}
				val = string(s[:e])
				s = s[e:]
			}
		}
		if _, dup := attrs[key]; !dup {
			attrs[key] = val
		}
	}
	return name, attrs
}

func unixAttr(s string) time.Time {
	n, err := strconv.ParseInt(strings.TrimSpace(s), 10, 64)
	if err != nil || n <= 0 {
		return time.Time{}
	}
	if n > 1e14 { // microseconds (some exporters)
		n /= 1e6
	} else if n > 1e11 { // milliseconds
		n /= 1e3
	}
	if n > 1<<40 {
		return time.Time{}
	}
	return time.Unix(n, 0)
}

// importableURL reports whether an imported bookmark URL is kept.
func importableURL(u string) bool {
	if !validBookmarkURL(u) || strings.ContainsAny(u, "\x00\r\n") {
		return false
	}
	l := strings.ToLower(u)
	return strings.HasPrefix(l, "http://") || strings.HasPrefix(l, "https://") || strings.HasPrefix(l, "file:")
}

// ImportHTML imports a Netscape bookmark file (at most MaxImportBytes
// are read). Into an empty profile the toolbar folder's contents go to
// the bookmarks bar and everything else to "Other bookmarks"; otherwise
// the whole file goes into a new folder "Imported" in "Other bookmarks".
// The bookmarks are saved once at the end.
func (b *Bookmarks) ImportHTML(r io.Reader) (ImportStats, error) {
	data, err := io.ReadAll(io.LimitReader(r, MaxImportBytes+1))
	if err != nil {
		return ImportStats{}, err
	}
	if len(data) > MaxImportBytes {
		return ImportStats{}, ErrImportTooLarge
	}
	b.mu.Lock()
	b.initLocked()
	room := MaxBookmarks - (len(b.items) - 2)
	b.mu.Unlock()
	if room <= 0 {
		return ImportStats{}, ErrTooManyBookmarks
	}
	root, skipped := parseNetscape(data, room)
	b.mu.Lock()
	defer b.mu.Unlock()
	b.initLocked()
	if len(b.items)-2 >= MaxBookmarks {
		return ImportStats{}, ErrTooManyBookmarks
	}
	st := ImportStats{Skipped: skipped}
	empty := len(b.items) == 2
	if !empty {
		f := Bookmark{ID: b.newIDLocked(), Title: "Imported", Added: time.Now(), Parent: OtherFolderID, Folder: true}
		b.items = append(b.items, f)
		st.Folders++
		st.Folder = f.ID
	}
	var put func(n *importNode, parent int64, depth int)
	put = func(n *importNode, parent int64, depth int) {
		for _, k := range n.kids {
			if len(b.items)-2 >= MaxBookmarks {
				st.Skipped++
				continue
			}
			p := parent
			if k.folder && k.toolbar && empty && depth == 0 {
				put(k, BarFolderID, 1)
				continue
			}
			added := k.added
			if added.IsZero() {
				added = time.Now()
			}
			if !k.folder {
				b.items = append(b.items, Bookmark{ID: b.newIDLocked(), URL: k.url, Title: k.title, Added: added, Parent: p})
				st.Bookmarks++
				continue
			}
			if depth+1 > MaxBookmarkDepth-1 {
				put(k, p, depth) // too deep: flatten into the parent
				continue
			}
			title := k.title
			if title == "" {
				title = "Folder"
			}
			f := Bookmark{ID: b.newIDLocked(), Title: title, Added: added, Parent: p, Folder: true}
			b.items = append(b.items, f)
			st.Folders++
			put(k, f.ID, depth+1)
		}
	}
	top := OtherFolderID
	if !empty {
		top = st.Folder
	}
	put(root, top, 0)
	if st.Bookmarks == 0 && st.Folders <= 1 && !empty {
		// nothing imported: drop the empty "Imported" folder
		b.items = b.items[:len(b.items)-1]
		st.Folders, st.Folder = 0, 0
		b.reindexLocked()
		return st, nil
	}
	return st, b.changedLocked()
}

// ExportHTML writes all bookmarks as a Netscape bookmark file: the
// bookmarks bar as the toolbar folder, then the contents of "Other
// bookmarks" at the top level (as Chrome does).
func (b *Bookmarks) ExportHTML(w io.Writer) error {
	items := b.All()
	kids := map[int64][]Bookmark{}
	for _, x := range items {
		if x.Parent != 0 {
			kids[x.Parent] = append(kids[x.Parent], x)
		}
	}
	bw := bufio.NewWriter(w)
	bw.WriteString("<!DOCTYPE NETSCAPE-Bookmark-file-1>\n<!-- This is an automatically generated file.\n     It will be read and overwritten.\n     DO NOT EDIT! -->\n" +
		"<META HTTP-EQUIV=\"Content-Type\" CONTENT=\"text/html; charset=UTF-8\">\n<TITLE>Bookmarks</TITLE>\n<H1>Bookmarks</H1>\n<DL><p>\n")
	date := func(t time.Time) string {
		if t.IsZero() || t.Unix() <= 0 {
			return ""
		}
		return fmt.Sprintf(" ADD_DATE=\"%d\"", t.Unix())
	}
	var write func(list []Bookmark, depth int)
	write = func(list []Bookmark, depth int) {
		ind := strings.Repeat("    ", depth)
		for _, x := range list {
			if x.Folder {
				extra := ""
				if x.ID == BarFolderID {
					extra = ` PERSONAL_TOOLBAR_FOLDER="true"`
				}
				fmt.Fprintf(bw, "%s<DT><H3%s%s>%s</H3>\n%s<DL><p>\n", ind, date(x.Added), extra, html.EscapeString(x.Title), ind)
				if depth <= MaxBookmarkDepth+1 {
					write(kids[x.ID], depth+1)
				}
				fmt.Fprintf(bw, "%s</DL><p>\n", ind)
				continue
			}
			fmt.Fprintf(bw, "%s<DT><A HREF=\"%s\"%s>%s</A>\n", ind, html.EscapeString(x.URL), date(x.Added), html.EscapeString(x.Title))
		}
	}
	if bar, ok := b.Get(BarFolderID); ok {
		write([]Bookmark{bar}, 1)
	}
	write(kids[OtherFolderID], 1)
	bw.WriteString("</DL><p>\n")
	return bw.Flush()
}
