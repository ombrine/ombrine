package pdfread

import (
	"errors"
	"sync/atomic"
	"time"
)

// ErrBudget is returned (wrapped) when a resource budget is exhausted.
var ErrBudget = errors.New("pdf: resource budget exceeded")

// ErrInterrupted is returned when a Budget's Interrupt function or
// deadline stops work.
var ErrInterrupted = errors.New("pdf: interrupted")

// Budget bounds the work done on behalf of one task (rendering a page,
// extracting its text): content-stream operators, decoded bytes, image
// pixels, painted pixels and font loads. Charges are goroutine-safe. A
// nil *Budget charges nothing and cannot be interrupted: decoding then
// only stops at MaxStreamBytes per filter stage.
//
// Interrupt and Deadline are checked on every operator batch (64
// operators), every paint charge and every decode/pixel charge, so a task
// stops within about one paint operation of being cancelled (they used to
// be polled per 4096 operators only, which a short stream of expensive
// paints never reached: PDF-3 of security review 3).
type Budget struct {
	MaxOps     int64 // content operators (incl. forms, patterns, Type 3 glyphs); default 20M
	MaxDecoded int64 // decoded stream bytes; default 512 MiB
	MaxPixels  int64 // image pixels decoded; default 256M
	MaxFonts   int64 // font programs loaded; default 2000
	// MaxPaint bounds device pixels covered by fills, strokes and
	// shadings (bounding boxes clipped to the canvas; blended paints count
	// several times); default DefaultMaxPaint.
	MaxPaint int64
	// MaxGeometry bounds path geometry built from glyph outlines (points
	// plus verbs appended for text in fill, stroke and clip modes);
	// default DefaultMaxGeometry. Path operators are bounded by MaxOps.
	MaxGeometry int64
	// Interrupt, when set, is polled regularly; returning true stops the
	// task with ErrInterrupted (page scrolled away, tab closed).
	Interrupt func() bool
	// Deadline, when non-zero, stops the task with ErrInterrupted.
	Deadline time.Time

	ops, decoded, pixels, fonts, paint, geometry atomic.Int64
	stopped                                      atomic.Bool
}

// Defaults for a zero Budget field.
const (
	DefaultMaxOps     = 20_000_000
	DefaultMaxDecoded = 512 << 20
	DefaultMaxPixels  = 256 << 20
	DefaultMaxFonts   = 2000
	// DefaultMaxPaint is 256 full repaints of the largest page bitmap
	// the viewer renders (16 M pixels): far beyond real pages, which
	// paint each pixel a few times.
	DefaultMaxPaint = 256 * (16 << 20)
	// DefaultMaxGeometry is far beyond a dense page of complex glyphs
	// (20000 glyphs of 100 points are 2 M).
	DefaultMaxGeometry = 32 << 20
	// MaxStreamBytes caps one decoded stream whatever the budget.
	MaxStreamBytes = 256 << 20
)

func lim(v, def int64) int64 {
	if v <= 0 {
		return def
	}
	return v
}

// Err reports whether the task must stop (interrupt, deadline, or an
// exhausted budget) without charging anything.
func (b *Budget) Err() error {
	if b == nil {
		return nil
	}
	if b.stopped.Load() {
		return ErrInterrupted
	}
	if b.Interrupt != nil && b.Interrupt() {
		b.stopped.Store(true)
		return ErrInterrupted
	}
	if !b.Deadline.IsZero() && time.Now().After(b.Deadline) {
		b.stopped.Store(true)
		return ErrInterrupted
	}
	return nil
}

// ChargeOps charges n content operators.
func (b *Budget) ChargeOps(n int64) error {
	if b == nil {
		return nil
	}
	v := b.ops.Add(n)
	if v > lim(b.MaxOps, DefaultMaxOps) {
		return errors.Join(ErrBudget, errors.New("too many operators"))
	}
	// callers charge in batches (64 operators in the interpreter): poll
	// every time, so the deadline is time based
	return b.Err()
}

// ChargePaint charges n device pixels about to be painted and polls the
// interrupt and deadline (one paint can take a second on a large bitmap).
func (b *Budget) ChargePaint(n int64) error {
	if b == nil {
		return nil
	}
	if n < 0 || b.paint.Add(n) > lim(b.MaxPaint, DefaultMaxPaint) {
		return errors.Join(ErrBudget, errors.New("too many painted pixels"))
	}
	return b.Err()
}

// ChargeDecoded charges n decoded bytes.
func (b *Budget) ChargeDecoded(n int64) error {
	if b == nil {
		return nil
	}
	if b.decoded.Add(n) > lim(b.MaxDecoded, DefaultMaxDecoded) {
		return errors.Join(ErrBudget, errors.New("too many decoded bytes"))
	}
	return b.Err()
}

// RemainingDecoded returns how many decoded bytes may still be charged
// (capped at MaxStreamBytes).
func (b *Budget) RemainingDecoded() int64 {
	if b == nil {
		return MaxStreamBytes
	}
	r := lim(b.MaxDecoded, DefaultMaxDecoded) - b.decoded.Load()
	if r < 0 {
		r = 0
	}
	return min(r, MaxStreamBytes)
}

// ChargePixels charges n image pixels.
func (b *Budget) ChargePixels(n int64) error {
	if b == nil {
		return nil
	}
	if n < 0 || b.pixels.Add(n) > lim(b.MaxPixels, DefaultMaxPixels) {
		return errors.Join(ErrBudget, errors.New("too many image pixels"))
	}
	return b.Err()
}

// ChargeGeometry charges n units (points plus verbs) of glyph-outline
// path geometry. It does not poll the interrupt (callers do, per batch
// of glyphs).
func (b *Budget) ChargeGeometry(n int64) error {
	if b == nil {
		return nil
	}
	if n < 0 || b.geometry.Add(n) > lim(b.MaxGeometry, DefaultMaxGeometry) {
		return errors.Join(ErrBudget, errors.New("too much glyph geometry"))
	}
	return nil
}

// ChargeFont charges one font program load.
func (b *Budget) ChargeFont() error {
	if b == nil {
		return nil
	}
	if b.fonts.Add(1) > lim(b.MaxFonts, DefaultMaxFonts) {
		return errors.Join(ErrBudget, errors.New("too many fonts"))
	}
	return nil
}

// Stop makes every later check fail with ErrInterrupted.
func (b *Budget) Stop() {
	if b != nil {
		b.stopped.Store(true)
	}
}

// Ops returns the operators charged so far.
func (b *Budget) Ops() int64 {
	if b == nil {
		return 0
	}
	return b.ops.Load()
}
