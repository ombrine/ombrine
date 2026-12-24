package js

import "sync/atomic"

// Symbol is a JavaScript symbol.
type Symbol struct {
	desc       *jsString // nil means undefined description
	registered bool      // created by Symbol.for
	id         uint32    // hashes the symbol as a property key (object.go keyHash)
}

var symbolIDs atomic.Uint32

// nextSymbolID returns the id of a new symbol. Ids only spread symbols
// in the hash tables of shapes: a repeated id (after 2^32 symbols, or a
// zero Symbol) is harmless.
func nextSymbolID() uint32 { return symbolIDs.Add(1) }

func wellKnownSymbol(desc string) *Symbol {
	return &Symbol{desc: newFlatString(desc), id: nextSymbolID()}
}

// Description returns the symbol's description ("" if undefined).
func (s *Symbol) Description() string {
	if s == nil || s.desc == nil {
		return ""
	}
	return s.desc.GoString()
}

func (s *Symbol) String() string { return "Symbol(" + s.Description() + ")" }

func (s *Symbol) descriptiveString() *jsString {
	b := newStringBuilder()
	b.appendASCII("Symbol(")
	if s.desc != nil {
		b.appendStr(s.desc)
	}
	b.appendASCII(")")
	return b.String()
}

// Well-known symbols are shared by all runtimes (they are immutable).
var (
	SymIterator           = wellKnownSymbol("Symbol.iterator")
	SymAsyncIterator      = wellKnownSymbol("Symbol.asyncIterator")
	SymHasInstance        = wellKnownSymbol("Symbol.hasInstance")
	SymToPrimitive        = wellKnownSymbol("Symbol.toPrimitive")
	SymToStringTag        = wellKnownSymbol("Symbol.toStringTag")
	SymSpecies            = wellKnownSymbol("Symbol.species")
	SymIsConcatSpreadable = wellKnownSymbol("Symbol.isConcatSpreadable")
	SymUnscopables        = wellKnownSymbol("Symbol.unscopables")
	SymMatch              = wellKnownSymbol("Symbol.match")
	SymMatchAll           = wellKnownSymbol("Symbol.matchAll")
	SymReplace            = wellKnownSymbol("Symbol.replace")
	SymSearch             = wellKnownSymbol("Symbol.search")
	SymSplit              = wellKnownSymbol("Symbol.split")
)

var wellKnownSymbols = []struct {
	name string
	sym  *Symbol
}{
	{"iterator", SymIterator}, {"asyncIterator", SymAsyncIterator}, {"hasInstance", SymHasInstance},
	{"toPrimitive", SymToPrimitive}, {"toStringTag", SymToStringTag}, {"species", SymSpecies},
	{"isConcatSpreadable", SymIsConcatSpreadable}, {"unscopables", SymUnscopables},
	{"match", SymMatch}, {"matchAll", SymMatchAll}, {"replace", SymReplace}, {"search", SymSearch},
	{"split", SymSplit},
}
