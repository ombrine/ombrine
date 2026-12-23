package vault

import (
	"bytes"
	"encoding/csv"
	"errors"
	"fmt"
	"io"
	"strings"
	"unicode/utf8"
)

// CSV import and export in Chrome's format:
//
//	name,url,username,password,note
//
// Import also accepts Firefox's and other managers' column names (origin,
// login_uri, login, login_username, login_password, ...). Input is
// untrusted: it is bounded (MaxCSVBytes, MaxCSVRows), never panics, and
// only http(s) URLs are imported.

// Import limits.
const (
	MaxCSVBytes     = 8 << 20
	MaxCSVRows      = MaxLogins
	maxImportErrors = 100
)

// ImportRowError describes a skipped CSV row.
type ImportRowError struct {
	Row    int // 1-based line of the record (header = 1)
	Reason string
}

// ImportResult summarizes an import.
type ImportResult struct {
	Added     int
	Updated   int // replaced passwords (replace mode)
	Unchanged int // identical login already saved
	Conflicts int // same site and username, different password, kept
	Skipped   int // invalid rows
	Errors    []ImportRowError
}

// ErrCSVHeader is returned when the CSV has no usable header row.
var ErrCSVHeader = errors.New("vault: the file has no url/username/password header (Chrome CSV format expected)")

var csvColumns = map[string]string{
	"url": "url", "origin": "url", "login_uri": "url", "website": "url", "web site": "url",
	"hostname": "url", "uri": "url", "login url": "url",
	"username": "username", "login": "username", "login_username": "username", "user": "username",
	"user name": "username", "email": "username", "login name": "username",
	"password": "password", "login_password": "password", "pass": "password",
	"name": "name", "title": "name",
	"note": "note", "notes": "note", "comment": "note", "comments": "note", "extra": "note",
}

// ParseCSV parses a password CSV into logins (IDs and times unset). Rows
// that cannot be imported are reported in errs (at most 100) and
// counted in skipped.
func ParseCSV(data []byte) (logins []Login, skipped int, errs []ImportRowError, err error) {
	if len(data) > MaxCSVBytes {
		return nil, 0, nil, fmt.Errorf("vault: the file is larger than %d MiB", MaxCSVBytes>>20)
	}
	data = bytes.TrimPrefix(data, []byte("\xef\xbb\xbf"))
	if !utf8.Valid(data) {
		data = bytes.ToValidUTF8(data, []byte("\uFFFD"))
	}
	r := csv.NewReader(bytes.NewReader(data))
	r.FieldsPerRecord = -1
	r.LazyQuotes = true
	r.ReuseRecord = true
	addErr := func(row int, reason string) {
		skipped++
		if len(errs) < maxImportErrors {
			errs = append(errs, ImportRowError{row, reason})
		}
	}
	hdr, err := r.Read()
	if err != nil {
		if err == io.EOF {
			return nil, 0, nil, ErrCSVHeader
		}
		return nil, 0, nil, fmt.Errorf("vault: %v", err)
	}
	col := map[string]int{}
	for i, h := range hdr {
		key := strings.ToLower(strings.TrimSpace(h))
		if c, ok := csvColumns[key]; ok {
			if _, dup := col[c]; !dup {
				col[c] = i
			}
		}
	}
	if _, ok := col["url"]; !ok {
		return nil, 0, nil, ErrCSVHeader
	}
	if _, ok := col["password"]; !ok {
		return nil, 0, nil, ErrCSVHeader
	}
	get := func(rec []string, c string) string {
		i, ok := col[c]
		if !ok || i >= len(rec) {
			return ""
		}
		return rec[i]
	}
	rows := 0
	for {
		rec, rerr := r.Read()
		if rerr == io.EOF {
			break
		}
		rows++
		if rerr != nil {
			var pe *csv.ParseError
			if !errors.As(rerr, &pe) || rows > MaxCSVRows {
				break
			}
			addErr(pe.StartLine, "malformed row")
			continue
		}
		line, _ := r.FieldPos(0)
		if rows > MaxCSVRows {
			addErr(line, fmt.Sprintf("more than %d rows; the rest was not imported", MaxCSVRows))
			break
		}
		if len(rec) == 1 && strings.TrimSpace(rec[0]) == "" {
			rows--
			continue // blank line
		}
		rawURL := strings.TrimSpace(get(rec, "url"))
		user := get(rec, "username")
		pw := get(rec, "password")
		note := get(rec, "note")
		o, ok := NormalizeOrigin(rawURL)
		switch {
		case rawURL == "":
			addErr(line, "missing URL")
			continue
		case !ok:
			addErr(line, "not an http(s) URL")
			continue
		case pw == "":
			addErr(line, "missing password")
			continue
		case len(pw) > MaxPasswordLen:
			addErr(line, "password too long")
			continue
		case len(user) > MaxUsernameLen:
			addErr(line, "username too long")
			continue
		}
		logins = append(logins, Login{Origin: o, Username: user, Password: pw, Note: truncate(note, MaxNoteLen)})
	}
	return logins, skipped, errs, nil
}

// ImportCSV imports a password CSV. Existing logins (same site and
// username) keep their password unless replace is set; identical rows
// are not duplicated.
func (v *Vault) ImportCSV(data []byte, replace bool) (ImportResult, error) {
	var res ImportResult
	logins, skipped, errs, err := ParseCSV(data)
	if err != nil {
		return res, err
	}
	res.Skipped, res.Errors = skipped, errs
	now := v.now()
	err = v.mutate(func(p *payload) error {
		idx := make(map[[2]string]int, len(p.Logins))
		for i, l := range p.Logins {
			idx[[2]string{l.Origin, l.Username}] = i
		}
		for _, l := range logins {
			k := [2]string{l.Origin, l.Username}
			if i, ok := idx[k]; ok {
				ex := &p.Logins[i]
				switch {
				case ex.Password == l.Password:
					res.Unchanged++
				case replace:
					ex.Password, ex.Changed, ex.Generated = l.Password, now, false
					if l.Note != "" {
						ex.Note = l.Note
					}
					res.Updated++
				default:
					res.Conflicts++
				}
				continue
			}
			if len(p.Logins) >= MaxLogins {
				res.Skipped++
				continue
			}
			l.ID, l.Created, l.Changed = newID(), now, now
			idx[k] = len(p.Logins)
			p.Logins = append(p.Logins, l)
			res.Added++
		}
		return nil
	})
	return res, err
}

// ExportCSV writes every login in Chrome's CSV format. The output holds
// every password in the clear.
func (v *Vault) ExportCSV(w io.Writer) (int, error) {
	st, err := v.State()
	if st != StateOpen {
		if err == nil {
			err = ErrLocked
		}
		return 0, err
	}
	cw := csv.NewWriter(w)
	if err := cw.Write([]string{"name", "url", "username", "password", "note"}); err != nil {
		return 0, err
	}
	n := 0
	for _, l := range v.Logins() {
		if err := cw.Write([]string{HostOf(l.Origin), l.Origin + "/", l.Username, l.Password, l.Note}); err != nil {
			return n, err
		}
		n++
	}
	cw.Flush()
	return n, cw.Error()
}
