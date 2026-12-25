// Package backup exports a user profile to one passphrase-encrypted file
// and imports such a file again, merged with or replacing the profile's
// data: a way to move a profile to another machine or keep a copy,
// without any sync service.
//
// A backup holds the bookmarks, optionally the history, the password
// store (logins, never-save sites, addresses; profile/vault), the
// settings with the per-site settings (remembered JavaScript choices,
// zoom, pop-ups, content blocking) and the feature sections of
// prefs.json, and the content blocker's "My filters" and per-site user
// styles. Filter list choices are part of the settings. Cookies, site
// storage, the cache and open tabs are not exported.
//
// # File format (version 1)
//
// All integers are big-endian.
//
//	offset size
//	0      8    magic "BGPROF\r\n" (the CR LF catches text-mode transfers)
//	8      2    format version: 1
//	10     1    key derivation: 1 = PBKDF2-HMAC-SHA256
//	11     1    cipher: 1 = AES-256-GCM
//	12     4    PBKDF2 iterations (MinIterations..MaxIterations)
//	16     16   salt (random)
//	32     12   GCM nonce (random)
//	44     1    compression: 1 = DEFLATE (RFC 1951)
//	45     3    reserved, zero
//	48     ...  ciphertext and 16-byte GCM tag
//
// The key is PBKDF2-HMAC-SHA256(NFC(passphrase), salt, iterations, 32
// bytes) and the 48-byte header is the GCM additional data, so every
// header field is authenticated. The plaintext is the DEFLATE-compressed
// JSON document Contents. A wrong passphrase and a modified file cannot
// be told apart: both fail authentication (ErrPassphrase).
//
// Files are untrusted on import: the file and the decompressed document
// are size-capped (MaxFileBytes, MaxPlainBytes), the iteration count is
// bounded, the JSON is parsed strictly (no unknown fields, one value,
// per-section count caps) and every section then goes through the
// owning store's own validation, as if read back from the profile.
package backup

import (
	"bytes"
	"compress/flate"
	"crypto/aes"
	"crypto/cipher"
	"crypto/pbkdf2"
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"encoding/json"
	"errors"
	"io"
	"strings"
	"time"
	"unicode/utf8"

	"browser/internal/brand"
	"browser/profile"
	"browser/profile/vault"

	"golang.org/x/text/unicode/norm"
)

// Format constants.
const (
	Magic         = "BGPROF\r\n"
	FormatVersion = 1
	HeaderSize    = 48
	// Extension is the file name extension of backups.
	Extension = ".bgprofile"

	kdfPBKDF2SHA256 = 1
	cipherAES256GCM = 1
	compressDeflate = 1

	// DefaultIterations is the PBKDF2 iteration count of new backups
	// (twice OWASP's 2023 recommendation: the file may be stored where
	// others can read it).
	DefaultIterations = 1200000
	MinIterations     = 100000
	MaxIterations     = 10000000

	// MinPassphraseLen is the shortest passphrase accepted for export
	// (in characters).
	MinPassphraseLen = 8
	maxPassphraseLen = 1024

	// MaxFileBytes bounds a backup file; MaxPlainBytes its decompressed
	// document.
	MaxFileBytes  = 48 << 20
	MaxPlainBytes = 96 << 20

	contentsFormat = brand.ID + "-profile"
	// legacyContentsFormat is the format name of backups made before the
	// rename (still imported).
	legacyContentsFormat = brand.LegacyName + "-profile"
)

// Errors.
var (
	ErrNotBackup      = errors.New("backup: not a browser profile backup")
	ErrVersion        = errors.New("backup: the backup was made by a newer browser version")
	ErrPassphrase     = errors.New("backup: wrong passphrase, or the file was damaged or modified")
	ErrTooLarge       = errors.New("backup: the backup is too large")
	ErrCorrupt        = errors.New("backup: the backup's contents are invalid")
	ErrWeakPassphrase = errors.New("backup: the passphrase is too short")
	ErrMismatch       = errors.New("backup: the passphrases do not match")
	ErrVaultLocked    = errors.New("backup: the password store is locked")
)

// Contents is the decrypted document of a backup (JSON). A section that
// was not exported is absent. Each section uses its store's on-disk
// format: profile.Bookmark (bookmarks.json format 2), profile.Visit,
// vault.Data, and the prefs.json document.
type Contents struct {
	Format    string             `json:"format"` // "ombrine-profile" (or "browser-go-profile")
	Version   int                `json:"version"`
	Created   time.Time          `json:"created"`
	Bookmarks []profile.Bookmark `json:"bookmarks,omitempty"`
	History   []profile.Visit    `json:"history,omitempty"`
	Passwords *vault.Data        `json:"passwords,omitempty"`
	Settings  json.RawMessage    `json:"settings,omitempty"`
	Filters   *Filters           `json:"filters,omitempty"`
	// Containers: definitions and site assignments (containers.go).
	Containers *Containers `json:"containers,omitempty"`
}

// Filters are the content blocker's user data.
type Filters struct {
	// MyFilters is the text of the user's own rules.
	MyFilters string `json:"myFilters"`
	// UserStyles maps a site to its user style sheet.
	UserStyles map[string]string `json:"userStyles,omitempty"`
}

// Section caps on import (beyond them the file is rejected).
const (
	maxBookmarkItems = profile.MaxBookmarks + 2
	maxVisits        = profile.MaxHistoryVisits
	maxLogins        = vault.MaxLogins
	maxNever         = vault.MaxNever
	maxAddresses     = vault.MaxAddresses
	maxFilterBytes   = 1 << 20
	maxUserStyles    = 5000
	maxStylesBytes   = 4 << 20
)

// FilterStore is the content blocker's user data (contentblock.Service).
type FilterStore interface {
	UserRules() string
	SetUserRules(text string) error
}

// StyleStore optionally adds per-site user styles to a FilterStore.
type StyleStore interface {
	UserStyles() map[string]string
	ImportUserStyles(styles map[string]string, replace bool) (int, error)
}

// Sources are the stores a backup is made from or applied to. Nil stores
// are skipped.
type Sources struct {
	Profile *profile.Profile
	Vault   *vault.Vault
	Filters FilterStore
}

// Selection chooses sections.
type Selection struct {
	Bookmarks bool
	History   bool
	Passwords bool
	Settings  bool // settings, site settings, feature sections
	Filters   bool // My filters and user styles
	// Containers: container definitions and site assignments
	Containers bool
}

// All selects every section.
func All() Selection {
	return Selection{Bookmarks: true, History: true, Passwords: true, Settings: true, Filters: true, Containers: true}
}

// Summary counts what a backup holds (or what an export wrote).
type Summary struct {
	Created time.Time
	Has     Selection

	Bookmarks, Folders               int
	Visits                           int
	Logins, NeverSave, Addresses     int
	Passkeys                         int
	Sites, JavaScriptSites, Sections int
	BlockLists                       int
	FilterLines, UserStyles          int
	Containers, ContainerSites       int
}

// Mode is how a backup is applied.
type Mode int

const (
	// Merge adds the backup's data to the profile: bookmarks, history,
	// passwords, filters and styles are added (existing entries kept, a
	// newer password wins); the backup's settings replace the current
	// ones, and its site settings and feature sections those of the
	// same site or section.
	Merge Mode = iota
	// Replace makes each selected section the backup's.
	Replace
)

// Result reports what Apply did.
type Result struct {
	Bookmarks profile.BookmarkImport
	Visits    int
	Passwords vault.BackupResult
	Settings  bool
	Filters   bool
	Styles    int
	// Containers created and sites assigned to one
	Containers, ContainerSites int
	// Errors holds one message per section that failed; the other
	// sections were still applied.
	Errors []string
}

// CheckPassphrase reports whether pass may protect a new backup (and
// confirm repeats it).
func CheckPassphrase(pass, confirm string) error {
	if pass != confirm {
		return ErrMismatch
	}
	if utf8.RuneCountInString(strings.TrimSpace(pass)) < MinPassphraseLen {
		return ErrWeakPassphrase
	}
	if len(pass) > maxPassphraseLen || !utf8.ValidString(pass) {
		return ErrWeakPassphrase
	}
	return nil
}

// Collect gathers the selected sections from src. Passwords need an open
// vault (ErrVaultLocked otherwise).
func Collect(src Sources, sel Selection) (*Contents, error) {
	c := &Contents{Format: contentsFormat, Version: FormatVersion, Created: time.Now().UTC().Truncate(time.Second)}
	if p := src.Profile; p != nil {
		if sel.Bookmarks && p.Bookmarks() != nil {
			c.Bookmarks = p.Bookmarks().All()
		}
		if sel.History && p.History() != nil {
			c.History = p.History().Visits()
			if c.History == nil {
				c.History = []profile.Visit{}
			}
		}
		if sel.Settings && p.Prefs() != nil {
			c.Settings = p.Prefs().PrefsDocument()
		}
		if cs := p.Containers(); sel.Containers && cs != nil {
			c.Containers = collectContainers(cs)
		}
	}
	if sel.Passwords && src.Vault != nil {
		d, err := src.Vault.Export()
		if err != nil {
			return nil, ErrVaultLocked
		}
		c.Passwords = &d
	}
	if sel.Filters && src.Filters != nil {
		f := &Filters{MyFilters: src.Filters.UserRules()}
		if ss, ok := src.Filters.(StyleStore); ok {
			f.UserStyles = ss.UserStyles()
		}
		c.Filters = f
	}
	return c, nil
}

// Export writes the selected sections of src to w as a backup encrypted
// with passphrase (iterations <= 0: DefaultIterations).
func Export(w io.Writer, src Sources, sel Selection, passphrase string, iterations int) (Summary, error) {
	c, err := Collect(src, sel)
	if err != nil {
		return Summary{}, err
	}
	data, err := Seal(c, passphrase, iterations)
	if err != nil {
		return Summary{}, err
	}
	if _, err := w.Write(data); err != nil {
		return Summary{}, err
	}
	return c.Summary(), nil
}

func deriveKey(passphrase string, salt []byte, iter int) ([]byte, error) {
	return pbkdf2.Key(sha256.New, norm.NFC.String(passphrase), salt, iter, 32)
}

func newGCM(key []byte) (cipher.AEAD, error) {
	b, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	return cipher.NewGCM(b)
}

func zero(b []byte) {
	for i := range b {
		b[i] = 0
	}
}

// Seal encodes, compresses and encrypts c (iterations <= 0:
// DefaultIterations).
func Seal(c *Contents, passphrase string, iterations int) ([]byte, error) {
	if iterations <= 0 {
		iterations = DefaultIterations
	}
	if iterations < MinIterations || iterations > MaxIterations {
		return nil, errors.New("backup: iteration count out of range")
	}
	if passphrase == "" || len(passphrase) > maxPassphraseLen {
		return nil, ErrWeakPassphrase
	}
	plain, err := json.Marshal(c)
	if err != nil {
		return nil, err
	}
	defer zero(plain)
	if len(plain) > MaxPlainBytes {
		return nil, ErrTooLarge
	}
	var z bytes.Buffer
	fw, _ := flate.NewWriter(&z, flate.BestCompression)
	if _, err := fw.Write(plain); err != nil {
		return nil, err
	}
	if err := fw.Close(); err != nil {
		return nil, err
	}
	defer zero(z.Bytes())
	if z.Len() > MaxFileBytes-HeaderSize-16 {
		return nil, ErrTooLarge
	}
	hdr := make([]byte, HeaderSize)
	copy(hdr, Magic)
	binary.BigEndian.PutUint16(hdr[8:], FormatVersion)
	hdr[10] = kdfPBKDF2SHA256
	hdr[11] = cipherAES256GCM
	binary.BigEndian.PutUint32(hdr[12:], uint32(iterations))
	if _, err := rand.Read(hdr[16:44]); err != nil {
		return nil, err
	}
	hdr[44] = compressDeflate
	key, err := deriveKey(passphrase, hdr[16:32], iterations)
	if err != nil {
		return nil, err
	}
	defer zero(key)
	g, err := newGCM(key)
	if err != nil {
		return nil, err
	}
	out := make([]byte, HeaderSize, HeaderSize+z.Len()+g.Overhead())
	copy(out, hdr)
	out = g.Seal(out, hdr[32:44], z.Bytes(), hdr)
	return out, nil
}

// header is a parsed file header.
type header struct {
	iter  int
	salt  []byte
	nonce []byte
}

// parseHeader checks the fixed header strictly.
func parseHeader(data []byte) (header, error) {
	if len(data) < len(Magic) || string(data[:len(Magic)]) != Magic {
		return header{}, ErrNotBackup
	}
	if len(data) < HeaderSize+16 {
		return header{}, ErrCorrupt
	}
	if v := binary.BigEndian.Uint16(data[8:]); v != FormatVersion {
		if v > FormatVersion {
			return header{}, ErrVersion
		}
		return header{}, ErrCorrupt
	}
	if data[10] != kdfPBKDF2SHA256 || data[11] != cipherAES256GCM || data[44] != compressDeflate {
		return header{}, ErrVersion
	}
	if data[45] != 0 || data[46] != 0 || data[47] != 0 {
		return header{}, ErrCorrupt
	}
	iter := binary.BigEndian.Uint32(data[12:])
	if iter < MinIterations || iter > MaxIterations {
		return header{}, ErrCorrupt
	}
	return header{iter: int(iter), salt: data[16:32], nonce: data[32:44]}, nil
}

// Backup is an opened (decrypted and validated) backup.
type Backup struct {
	c *Contents
}

// ReadFile reads at most MaxFileBytes from r.
func readAll(r io.Reader) ([]byte, error) {
	data, err := io.ReadAll(io.LimitReader(r, MaxFileBytes+1))
	if err != nil {
		return nil, err
	}
	if len(data) > MaxFileBytes {
		return nil, ErrTooLarge
	}
	return data, nil
}

// Open reads, decrypts and validates a backup.
func Open(r io.Reader, passphrase string) (*Backup, error) {
	data, err := readAll(r)
	if err != nil {
		return nil, err
	}
	return OpenBytes(data, passphrase)
}

// OpenBytes is Open for a backup in memory.
func OpenBytes(data []byte, passphrase string) (*Backup, error) {
	if len(data) > MaxFileBytes {
		return nil, ErrTooLarge
	}
	h, err := parseHeader(data)
	if err != nil {
		return nil, err
	}
	if len(passphrase) > maxPassphraseLen {
		return nil, ErrPassphrase
	}
	key, err := deriveKey(passphrase, h.salt, h.iter)
	if err != nil {
		return nil, err
	}
	defer zero(key)
	g, err := newGCM(key)
	if err != nil {
		return nil, err
	}
	z, err := g.Open(nil, h.nonce, data[HeaderSize:], data[:HeaderSize])
	if err != nil {
		return nil, ErrPassphrase
	}
	defer zero(z)
	return decode(z)
}

// decode decompresses and parses the authenticated plaintext.
func decode(z []byte) (*Backup, error) {
	fr := flate.NewReader(bytes.NewReader(z))
	defer fr.Close()
	plain, err := io.ReadAll(io.LimitReader(fr, MaxPlainBytes+1))
	if err != nil {
		return nil, ErrCorrupt
	}
	defer zero(plain)
	if len(plain) > MaxPlainBytes {
		return nil, ErrTooLarge
	}
	c, err := parseContents(plain)
	if err != nil {
		return nil, err
	}
	return &Backup{c: c}, nil
}

// elemCount accumulates top-level element counts of a JSON array without
// allocating elements (summing across duplicate keys so repeated sections
// cannot amplify allocations in json.Decoder.Decode).
type elemCount int

func (c *elemCount) UnmarshalJSON(b []byte) error {
	*c += elemCount(countJSONItems(b, '[', ']'))
	return nil
}

// objCount accumulates top-level key-value counts of a JSON object without
// allocating entries.
type objCount int

func (c *objCount) UnmarshalJSON(b []byte) error {
	*c += objCount(countJSONItems(b, '{', '}'))
	return nil
}

func countJSONItems(b []byte, open, close byte) int {
	i := 0
	for i < len(b) && (b[i] == ' ' || b[i] == '\t' || b[i] == '\n' || b[i] == '\r') {
		i++
	}
	if i >= len(b) || b[i] != open {
		return 0
	}
	depth, n, any, inStr := 0, 0, false, false
	for ; i < len(b); i++ {
		c := b[i]
		if inStr {
			switch c {
			case '\\':
				i++
			case '"':
				inStr = false
			}
			continue
		}
		switch c {
		case '"':
			inStr = true
			any = any || depth == 1
		case '[', '{':
			depth++
			any = any || depth == 2
		case ']', '}':
			depth--
			if depth == 0 {
				if c == close && any {
					return n + 1
				}
				return 0
			}
		case ',':
			if depth == 1 {
				n++
			}
		case ' ', '\t', '\n', '\r':
		default:
			any = any || depth == 1
		}
	}
	return 0
}

// checkBackupCounts rejects oversized arrays/maps before json.Decoder allocates
// millions of Go structs (e.g. a 96 MiB DEFLATE-expanded addresses bomb).
// Section fields are non-pointer structs so a trailing duplicate `"passwords":null`
// (or `"filters":null` / `"containers":null`) cannot clear accumulated counts.
func checkBackupCounts(plain []byte) error {
	var c struct {
		Bookmarks elemCount `json:"bookmarks"`
		History   elemCount `json:"history"`
		Passwords struct {
			Logins    elemCount `json:"logins"`
			Never     elemCount `json:"never"`
			Addresses elemCount `json:"addresses"`
			Passkeys  elemCount `json:"passkeys"`
		} `json:"passwords"`
		Filters struct {
			UserStyles objCount `json:"userStyles"`
		} `json:"filters"`
		Containers struct {
			List  elemCount `json:"list"`
			Sites elemCount `json:"sites"`
		} `json:"containers"`
	}
	if err := json.Unmarshal(plain, &c); err != nil {
		return ErrCorrupt
	}
	if int(c.Bookmarks) > maxBookmarkItems || int(c.History) > maxVisits {
		return ErrTooLarge
	}
	if int(c.Passwords.Logins) > maxLogins || int(c.Passwords.Never) > maxNever || int(c.Passwords.Addresses) > maxAddresses || int(c.Passwords.Passkeys) > vault.MaxPasskeys {
		return ErrTooLarge
	}
	if int(c.Filters.UserStyles) > maxUserStyles {
		return ErrTooLarge
	}
	if int(c.Containers.List) > maxContainerDefs || int(c.Containers.Sites) > maxContainerSites {
		return ErrTooLarge
	}
	return nil
}

// parseContents parses the JSON document strictly and enforces the
// section caps.
func parseContents(plain []byte) (*Contents, error) {
	if len(plain) > MaxPlainBytes {
		return nil, ErrTooLarge
	}
	if err := checkBackupCounts(plain); err != nil {
		return nil, err
	}
	dec := json.NewDecoder(bytes.NewReader(plain))
	dec.DisallowUnknownFields()
	var c Contents
	if err := dec.Decode(&c); err != nil {
		return nil, ErrCorrupt
	}
	if _, err := dec.Token(); err != io.EOF {
		return nil, ErrCorrupt // trailing data
	}
	if c.Format != contentsFormat && c.Format != legacyContentsFormat {
		return nil, ErrCorrupt
	}
	if c.Version != FormatVersion {
		if c.Version > FormatVersion {
			return nil, ErrVersion
		}
		return nil, ErrCorrupt
	}
	if len(c.Bookmarks) > maxBookmarkItems || len(c.History) > maxVisits {
		return nil, ErrTooLarge
	}
	if p := c.Passwords; p != nil && (len(p.Logins) > maxLogins || len(p.Never) > maxNever || len(p.Addresses) > maxAddresses || len(p.Passkeys) > vault.MaxPasskeys) {
		return nil, ErrTooLarge
	}
	if len(c.Settings) > 0 {
		if len(c.Settings) > profile.MaxPrefsDocument {
			return nil, ErrTooLarge
		}
		if _, err := profile.ParsePrefsDocument(c.Settings); err != nil {
			return nil, ErrCorrupt
		}
	}
	if f := c.Filters; f != nil {
		if len(f.MyFilters) > maxFilterBytes || len(f.UserStyles) > maxUserStyles {
			return nil, ErrTooLarge
		}
		total := 0
		for k, v := range f.UserStyles {
			total += len(k) + len(v)
		}
		if total > maxStylesBytes {
			return nil, ErrTooLarge
		}
	}
	if c.Containers != nil {
		if err := c.Containers.valid(); err != nil {
			return nil, err
		}
	}
	return &c, nil
}

// Contents returns the backup's document (not a copy).
func (b *Backup) Contents() *Contents { return b.c }

// Summary counts what the backup holds.
func (b *Backup) Summary() Summary { return b.c.Summary() }

// Summary counts what c holds.
func (c *Contents) Summary() Summary {
	s := Summary{Created: c.Created}
	if c.Bookmarks != nil {
		s.Has.Bookmarks = true
		s.Bookmarks, s.Folders = profile.CountBookmarks(c.Bookmarks)
	}
	if c.History != nil {
		s.Has.History = true
		s.Visits = len(c.History)
	}
	if p := c.Passwords; p != nil {
		s.Has.Passwords = true
		s.Logins, s.NeverSave, s.Addresses, s.Passkeys = len(p.Logins), len(p.Never), len(p.Addresses), len(p.Passkeys)
	}
	if len(c.Settings) > 0 {
		if info, err := profile.ParsePrefsDocument(c.Settings); err == nil {
			s.Has.Settings = true
			s.Sites, s.JavaScriptSites, s.Sections = info.Sites, info.JavaScript, info.Sections
			s.BlockLists = len(info.Prefs.BlockLists)
		}
	}
	if f := c.Filters; f != nil {
		s.Has.Filters = true
		for _, l := range strings.Split(f.MyFilters, "\n") {
			if l = strings.TrimSpace(l); l != "" && !strings.HasPrefix(l, "!") {
				s.FilterLines++
			}
		}
		s.UserStyles = len(f.UserStyles)
	}
	if k := c.Containers; k != nil {
		s.Has.Containers = true
		s.Containers, s.ContainerSites = len(k.List), len(k.Sites)
	}
	return s
}

// Apply writes the selected sections of the backup to dst. A section the
// backup lacks, or whose store is nil, is skipped; a failing section is
// reported in Result.Errors and the others are still applied. Passwords
// need an open vault.
func (b *Backup) Apply(dst Sources, sel Selection, mode Mode) Result {
	var res Result
	c := b.c
	replace := mode == Replace
	fail := func(what string, err error) {
		res.Errors = append(res.Errors, what+": "+err.Error())
	}
	if p := dst.Profile; p != nil {
		if sel.Bookmarks && c.Bookmarks != nil && p.Bookmarks() != nil {
			st, err := p.Bookmarks().ImportBookmarks(c.Bookmarks, replace)
			res.Bookmarks = st
			if err != nil {
				fail("Bookmarks", err)
			}
		}
		if sel.History && c.History != nil && p.History() != nil {
			res.Visits = p.History().ImportVisits(c.History, replace)
		}
		if sel.Settings && len(c.Settings) > 0 && p.Prefs() != nil {
			if err := p.Prefs().ImportPrefsDocument(c.Settings, replace); err != nil {
				fail("Settings", err)
			} else {
				res.Settings = true
			}
		}
		if cs := p.Containers(); sel.Containers && c.Containers != nil && cs != nil {
			var err error
			res.Containers, res.ContainerSites, err = applyContainers(cs, c.Containers, replace)
			if err != nil {
				fail("Containers", err)
			}
		}
	}
	if sel.Passwords && c.Passwords != nil && dst.Vault != nil {
		r, err := dst.Vault.Import(*c.Passwords, replace)
		res.Passwords = r
		if err != nil {
			fail("Passwords", err)
		}
	}
	if sel.Filters && c.Filters != nil && dst.Filters != nil {
		text := c.Filters.MyFilters
		if !replace {
			text = mergeLines(dst.Filters.UserRules(), text)
		}
		if err := dst.Filters.SetUserRules(text); err != nil {
			fail("My filters", err)
		} else {
			res.Filters = true
		}
		if ss, ok := dst.Filters.(StyleStore); ok && (c.Filters.UserStyles != nil || replace) {
			n, err := ss.ImportUserStyles(c.Filters.UserStyles, replace)
			res.Styles = n
			if err != nil {
				fail("User styles", err)
			}
		}
	}
	return res
}

// mergeLines appends the lines of add that cur lacks.
func mergeLines(cur, add string) string {
	have := map[string]bool{}
	for _, l := range strings.Split(cur, "\n") {
		have[strings.TrimSpace(l)] = true
	}
	var b strings.Builder
	b.WriteString(strings.TrimRight(cur, "\n"))
	for _, l := range strings.Split(add, "\n") {
		t := strings.TrimSpace(l)
		if t == "" || have[t] {
			continue
		}
		have[t] = true
		if b.Len() > 0 {
			b.WriteByte('\n')
		}
		b.WriteString(t)
	}
	return b.String()
}
