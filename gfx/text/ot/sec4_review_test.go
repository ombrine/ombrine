package ot

import (
	"encoding/binary"
	"runtime"
	"strings"
	"testing"
	"time"
)

// FONT-8 [High]: contextApply 4096-rule loop must spend buffer ops budget.
func TestSec4ContextApplyRulesSpendBudget(t *testing.T) {
	// Format 1 ContextSubst: cov=[1], ruleSetCount=1 -> 4000 rules all pointing to a 4-byte failing rule (gc=0, lc=0).
	const nRules = 4000
	covOff := 8
	rsOff := covOff + 6
	ruleOff := rsOff + 2 + 2*nRules
	st := make([]byte, ruleOff+4)
	put16 := func(off int, v uint16) { binary.BigEndian.PutUint16(st[off:], v) }
	put16(0, 1) // format 1
	put16(2, uint16(covOff))
	put16(4, 1) // ruleSetCount
	put16(6, uint16(rsOff))
	// Coverage format 1: 1 glyph (gid=1)
	put16(covOff, 1)
	put16(covOff+2, 1)
	put16(covOff+4, 1)
	// RuleSet: nRules offsets pointing to ruleOff
	put16(rsOff, nRules)
	rel := uint16(ruleOff - rsOff)
	for i := 0; i < nRules; i++ {
		put16(rsOff+2+2*i, rel)
	}
	// Failing rule: gc=0, lc=0 (already zeros)

	buf := &Buffer{}
	buf.AddRune('A', 0)
	buf.Info[0].Glyph = 1
	buf.maxOps = 500
	ctx := &applyCtx{buf: buf}
	_ = ctx.contextApply(st)
	t.Logf("contextApply (4000 failing rules): ops=%d maxOps=%d failed=%v", buf.ops, buf.maxOps, buf.failed)
	if !buf.failed && buf.ops < 500 {
		t.Errorf("contextApply scanned 4000 rules while charging only %d ops", buf.ops)
	}
}

// FONT-10 [High]: LangSys repeating the same feature index must deduplicate lookups.
func TestSec4FeatureLookupsDedup(t *testing.T) {
	// FeatureList with 1 feature 'liga' listing 2000 lookups.
	const nLookups = 2000
	const nRefs = 500
	fl := make([]byte, 2+6+4+2*nLookups)
	binary.BigEndian.PutUint16(fl[0:], 1)
	copy(fl[2:6], "liga")
	binary.BigEndian.PutUint16(fl[6:], 8) // feature table at offset 8
	binary.BigEndian.PutUint16(fl[10:], nLookups)
	for i := 0; i < nLookups; i++ {
		binary.BigEndian.PutUint16(fl[12+2*i:], uint16(i))
	}
	// LangSys referencing feature index 0 nRefs times.
	ls := make([]byte, 6+2*nRefs)
	binary.BigEndian.PutUint16(ls[2:], 0xFFFF) // reqFeatureIndex = none
	binary.BigEndian.PutUint16(ls[4:], nRefs)  // all feature indices = 0

	lt := &layoutTable{features: fl}
	var m1, m2 runtime.MemStats
	runtime.GC()
	runtime.ReadMemStats(&m1)
	out, ok := lt.featureLookups(ls, MakeTag("liga"), nil)
	runtime.ReadMemStats(&m2)
	if !ok {
		t.Fatal("featureLookups returned ok=false")
	}
	allocMiB := (m2.TotalAlloc - m1.TotalAlloc) >> 20
	t.Logf("featureLookups returned %d lookups, allocated %d MiB for 500 duplicate feature refs", len(out), allocMiB)
	if allocMiB > 4 {
		t.Errorf("featureLookups allocated %d MiB (> 4 MiB) before deduplicating feature indices", allocMiB)
	}
}

type extIdentity struct{ identity }

func (extIdentity) Extents(g uint16) (float64, float64, float64, float64, bool) {
	return 0, 0, 500, 700, true
}

// FONT-11 [High] & FONT-16 [Medium]: long Indic syllable & Zalgo combining marks must shape in linear time.
func TestSec4SyllableAndMarkLinearTime(t *testing.T) {
	f := &Font{}
	// 1. Long Devanagari syllable: Ka + 16,000 alternating post/pre matras
	s1 := "क" + strings.Repeat("ाि", 8000)
	start := time.Now()
	b1 := &Buffer{}
	for i, r := range s1 {
		b1.AddRune(r, i)
	}
	_ = f.Shape(identity{}, b1, Params{Script: Script("Deva")})
	d1 := time.Since(start)
	t.Logf("Devanagari 16001-rune syllable shaped in %v", d1)
	if d1 > 500*time.Millisecond {
		t.Errorf("Devanagari syllable reordering took %v (O(N^2))", d1)
	}

	// 2. 30,000 combining marks on one base (fallbackMarkPosition)
	s2 := "a" + strings.Repeat("\u0301", 30000)
	start = time.Now()
	b2 := &Buffer{}
	for i, r := range s2 {
		b2.AddRune(r, i)
	}
	_ = f.Shape(extIdentity{}, b2, Params{})
	d2 := time.Since(start)
	t.Logf("30k combining marks shaped in %v", d2)
	if d2 > 500*time.Millisecond {
		t.Errorf("fallbackMarkPosition took %v (O(N^2))", d2)
	}
}
