package idb

import (
	"encoding/json"
	"strings"
	"unicode"
	"unicode/utf8"
)

// KeyPath is an IndexedDB key path: none, a string (possibly empty or
// dotted) or an array of strings.
type KeyPath struct {
	Kind  KeyPathKind `json:"k"`
	Paths []string    `json:"p,omitempty"` // one entry for a string key path
}

// KeyPathKind distinguishes the key path forms.
type KeyPathKind uint8

// Key path kinds.
const (
	KeyPathNone KeyPathKind = iota
	KeyPathString
	KeyPathArray
)

// StringPath and ArrayPath build key paths.
func StringPath(s string) KeyPath { return KeyPath{Kind: KeyPathString, Paths: []string{s}} }
func ArrayPath(ps []string) KeyPath {
	return KeyPath{Kind: KeyPathArray, Paths: append([]string{}, ps...)}
}
func (kp KeyPath) IsNone() bool   { return kp.Kind == KeyPathNone }
func (kp KeyPath) IsArray() bool  { return kp.Kind == KeyPathArray }
func (kp KeyPath) String() string { return strings.Join(kp.Paths, ",") }
func (kp KeyPath) Equal(o KeyPath) bool {
	return kp.Kind == o.Kind && kp.String() == o.String() && len(kp.Paths) == len(o.Paths)
}

// ValidKeyPathString reports whether s is a valid key path string: the
// empty string, or identifiers (ECMAScript IdentifierName) joined by '.'.
func ValidKeyPathString(s string) bool {
	if s == "" {
		return true
	}
	for _, part := range strings.Split(s, ".") {
		if !validIdentifierName(part) {
			return false
		}
	}
	return true
}

// Valid reports whether kp is a valid key path (an array must be
// non-empty and hold valid strings).
func (kp KeyPath) Valid() bool {
	switch kp.Kind {
	case KeyPathNone:
		return true
	case KeyPathString:
		return len(kp.Paths) == 1 && ValidKeyPathString(kp.Paths[0])
	case KeyPathArray:
		if len(kp.Paths) == 0 {
			return false
		}
		for _, p := range kp.Paths {
			if !ValidKeyPathString(p) {
				return false
			}
		}
		return true
	}
	return false
}

func validIdentifierName(s string) bool {
	if s == "" || !utf8.ValidString(s) {
		return false
	}
	for i, r := range s {
		if i == 0 {
			if !(r == '$' || r == '_' || unicode.In(r, unicode.Lu, unicode.Ll, unicode.Lt, unicode.Lm, unicode.Lo, unicode.Nl) ||
				unicode.Is(unicode.Other_ID_Start, r)) {
				return false
			}
			continue
		}
		if !(r == '$' || r == '_' || r == 0x200C || r == 0x200D ||
			unicode.In(r, unicode.Lu, unicode.Ll, unicode.Lt, unicode.Lm, unicode.Lo, unicode.Nl, unicode.Mn, unicode.Mc, unicode.Nd, unicode.Pc) ||
			unicode.Is(unicode.Other_ID_Start, r) || unicode.Is(unicode.Other_ID_Continue, r)) {
			return false
		}
	}
	return true
}

// IndexMeta describes an index.
type IndexMeta struct {
	ID         int64   `json:"id"`
	Name       string  `json:"name"`
	KeyPath    KeyPath `json:"kp"`
	Unique     bool    `json:"unique,omitempty"`
	MultiEntry bool    `json:"multi,omitempty"`
}

// StoreMeta describes an object store.
type StoreMeta struct {
	ID            int64        `json:"id"`
	Name          string       `json:"name"`
	KeyPath       KeyPath      `json:"kp"`
	AutoIncrement bool         `json:"autoInc,omitempty"`
	Indexes       []*IndexMeta `json:"indexes,omitempty"`
}

// Index returns the named index (nil if none).
func (s *StoreMeta) Index(name string) *IndexMeta {
	for _, ix := range s.Indexes {
		if ix.Name == name {
			return ix
		}
	}
	return nil
}

// IndexByID returns the index with the given id (nil if none).
func (s *StoreMeta) IndexByID(id int64) *IndexMeta {
	for _, ix := range s.Indexes {
		if ix.ID == id {
			return ix
		}
	}
	return nil
}

// Schema is a database's metadata.
type Schema struct {
	Name        string       `json:"name"`
	Version     uint64       `json:"version"`
	NextStoreID int64        `json:"nextStore"`
	NextIndexID int64        `json:"nextIndex"`
	Stores      []*StoreMeta `json:"stores,omitempty"`
}

// Store returns the named object store (nil if none).
func (s *Schema) Store(name string) *StoreMeta {
	for _, st := range s.Stores {
		if st.Name == name {
			return st
		}
	}
	return nil
}

// StoreByID returns the object store with the given id (nil if none).
func (s *Schema) StoreByID(id int64) *StoreMeta {
	for _, st := range s.Stores {
		if st.ID == id {
			return st
		}
	}
	return nil
}

// clone returns a deep copy.
func (s *Schema) clone() *Schema {
	c := *s
	c.Stores = make([]*StoreMeta, len(s.Stores))
	for i, st := range s.Stores {
		sc := *st
		sc.KeyPath.Paths = append([]string(nil), st.KeyPath.Paths...)
		sc.Indexes = make([]*IndexMeta, len(st.Indexes))
		for j, ix := range st.Indexes {
			ic := *ix
			ic.KeyPath.Paths = append([]string(nil), ix.KeyPath.Paths...)
			sc.Indexes[j] = &ic
		}
		c.Stores[i] = &sc
	}
	return &c
}

// Clone returns a deep copy.
func (s *Schema) Clone() *Schema { return s.clone() }

// The schema mutators below validate and apply one metadata change. The
// backend's versionchange transactions use them on the database schema;
// bindings use them on their own copy to reflect a change immediately
// while the backend applies it in request order (the same sequence of
// changes allocates the same ids).

// AddStore adds an object store.
func (s *Schema) AddStore(name string, kp KeyPath, autoIncrement bool) (*StoreMeta, *Error) {
	if s.Store(name) != nil {
		return nil, errorf("ConstraintError", "An object store with the specified name already exists.")
	}
	if len(s.Stores) >= maxSchemaStores {
		return nil, errorf("QuotaExceededError", "Too many object stores.")
	}
	st := &StoreMeta{ID: s.NextStoreID, Name: name, KeyPath: kp, AutoIncrement: autoIncrement}
	s.NextStoreID++
	s.Stores = append(s.Stores, st)
	return st, nil
}

// RemoveStore removes an object store.
func (s *Schema) RemoveStore(id int64) (*StoreMeta, *Error) {
	for i, st := range s.Stores {
		if st.ID == id {
			s.Stores = append(s.Stores[:i:i], s.Stores[i+1:]...)
			return st, nil
		}
	}
	return nil, errorf("NotFoundError", "The specified object store was not found.")
}

// RenameStore renames an object store.
func (s *Schema) RenameStore(id int64, name string) *Error {
	st := s.StoreByID(id)
	if st == nil {
		return errorf("InvalidStateError", "The object store has been deleted.")
	}
	if st.Name == name {
		return nil
	}
	if s.Store(name) != nil {
		return errorf("ConstraintError", "An object store with the specified name already exists.")
	}
	st.Name = name
	return nil
}

// AddIndex adds an index (without entries).
func (s *Schema) AddIndex(storeID int64, name string, kp KeyPath, unique, multiEntry bool) (*StoreMeta, *IndexMeta, *Error) {
	st := s.StoreByID(storeID)
	if st == nil {
		return nil, nil, errorf("InvalidStateError", "The object store has been deleted.")
	}
	if st.Index(name) != nil {
		return nil, nil, errorf("ConstraintError", "An index with the specified name already exists.")
	}
	totalIndexes := 0
	for _, x := range s.Stores {
		totalIndexes += len(x.Indexes)
	}
	if totalIndexes >= maxSchemaStores {
		return nil, nil, errorf("QuotaExceededError", "Too many indexes.")
	}
	ix := &IndexMeta{ID: s.NextIndexID, Name: name, KeyPath: kp, Unique: unique, MultiEntry: multiEntry}
	s.NextIndexID++
	st.Indexes = append(st.Indexes, ix)
	return st, ix, nil
}

// RemoveIndex removes an index.
func (s *Schema) RemoveIndex(storeID, indexID int64) (*IndexMeta, *Error) {
	st := s.StoreByID(storeID)
	if st == nil {
		return nil, errorf("InvalidStateError", "The object store has been deleted.")
	}
	for i, ix := range st.Indexes {
		if ix.ID == indexID {
			st.Indexes = append(st.Indexes[:i:i], st.Indexes[i+1:]...)
			return ix, nil
		}
	}
	return nil, errorf("NotFoundError", "The specified index was not found.")
}

// RenameIndex renames an index.
func (s *Schema) RenameIndex(storeID, indexID int64, name string) *Error {
	st := s.StoreByID(storeID)
	if st == nil {
		return errorf("InvalidStateError", "The object store has been deleted.")
	}
	ix := st.IndexByID(indexID)
	if ix == nil {
		return errorf("InvalidStateError", "The index has been deleted.")
	}
	if ix.Name == name {
		return nil
	}
	if st.Index(name) != nil {
		return errorf("ConstraintError", "An index with the specified name already exists.")
	}
	ix.Name = name
	return nil
}

func (s *Schema) marshal() []byte {
	c := s.clone()
	c.mapNames(escName)
	b, _ := json.Marshal(c)
	return b
}

func (s *Schema) mapNames(f func(string) string) {
	s.Name = f(s.Name)
	for _, st := range s.Stores {
		st.Name = f(st.Name)
		for _, ix := range st.Indexes {
			ix.Name = f(ix.Name)
		}
	}
}

// maxSchemaStores bounds what is accepted from disk.
const maxSchemaStores = 100000

func unmarshalSchema(b []byte) (*Schema, bool) {
	var s Schema
	if json.Unmarshal(b, &s) != nil || len(s.Stores) > maxSchemaStores {
		return nil, false
	}
	if s.NextStoreID < 1 || s.NextIndexID < 1 {
		return nil, false
	}
	seenStoreIDs := make(map[int64]bool, len(s.Stores))
	seenStoreNames := make(map[string]bool, len(s.Stores))
	seenIndexIDs := map[int64]bool{}
	totalIndexes := 0
	for _, st := range s.Stores {
		if st == nil || st.ID <= 0 || st.ID >= s.NextStoreID || seenStoreIDs[st.ID] || seenStoreNames[st.Name] {
			return nil, false
		}
		if !st.KeyPath.Valid() || (st.AutoIncrement && st.KeyPath.IsArray()) || len(st.Indexes) > maxSchemaStores {
			return nil, false
		}
		seenStoreIDs[st.ID] = true
		seenStoreNames[st.Name] = true
		seenIxNames := make(map[string]bool, len(st.Indexes))
		for _, ix := range st.Indexes {
			totalIndexes++
			if totalIndexes > maxSchemaStores || ix == nil || ix.ID <= 0 || ix.ID >= s.NextIndexID || seenIndexIDs[ix.ID] || seenIxNames[ix.Name] {
				return nil, false
			}
			if !ix.KeyPath.Valid() || ix.KeyPath.IsNone() || (ix.MultiEntry && ix.KeyPath.IsArray()) {
				return nil, false
			}
			seenIndexIDs[ix.ID] = true
			seenIxNames[ix.Name] = true
		}
	}
	s.mapNames(unescName)
	return &s, true
}

// Error is an IndexedDB failure carrying a DOMException name
// (ConstraintError, DataError, VersionError, QuotaExceededError,
// AbortError, UnknownError, ...).
type Error struct {
	Name    string
	Message string
}

func (e *Error) Error() string { return e.Name + ": " + e.Message }

func errorf(name, msg string) *Error { return &Error{Name: name, Message: msg} }
