package ipp

import (
	"math"
	"strconv"
	"strings"
)

// PWG 5101.1 self-describing media names for common paper sizes.
const (
	MediaA3      = "iso_a3_297x420mm"
	MediaA4      = "iso_a4_210x297mm"
	MediaA5      = "iso_a5_148x210mm"
	MediaB5      = "iso_b5_176x250mm"
	MediaLetter  = "na_letter_8.5x11in"
	MediaLegal   = "na_legal_8.5x14in"
	MediaTabloid = "na_ledger_11x17in"
)

var knownMedia = []struct {
	name string
	w, h float64 // mm
}{
	{MediaA3, 297, 420},
	{MediaA4, 210, 297},
	{MediaA5, 148, 210},
	{MediaB5, 176, 250},
	{MediaLetter, 215.9, 279.4},
	{MediaLegal, 215.9, 355.6},
	{MediaTabloid, 279.4, 431.8},
}

// MediaName returns the PWG media name for a portrait paper size in
// millimeters: a standard name when it matches one within 1 mm, else a
// custom self-describing name ("custom_200x300mm_200x300mm").
func MediaName(wmm, hmm float64) string {
	// below 0.01 mm the name would read "0" and not parse back
	if !(wmm >= 0.01) || !(hmm >= 0.01) || wmm > 10000 || hmm > 10000 {
		return ""
	}
	if wmm > hmm {
		wmm, hmm = hmm, wmm
	}
	for _, m := range knownMedia {
		if math.Abs(m.w-wmm) <= 1 && math.Abs(m.h-hmm) <= 1 {
			return m.name
		}
	}
	d := fmtDim(wmm) + "x" + fmtDim(hmm) + "mm"
	return "custom_" + d + "_" + d
}

func fmtDim(v float64) string {
	return strconv.FormatFloat(math.Round(v*100)/100, 'f', -1, 64)
}

// MediaSize parses the dimensions out of a PWG self-describing media
// name (its last "WxHmm" or "WxHin" component) and returns them in
// millimeters.
func MediaSize(name string) (wmm, hmm float64, ok bool) {
	if len(name) > 128 {
		return 0, 0, false
	}
	i := strings.LastIndexByte(name, '_')
	if i < 0 {
		return 0, 0, false
	}
	dim := name[i+1:]
	scale := 1.0
	switch {
	case strings.HasSuffix(dim, "mm"):
		dim = dim[:len(dim)-2]
	case strings.HasSuffix(dim, "in"):
		dim, scale = dim[:len(dim)-2], 25.4
	default:
		return 0, 0, false
	}
	ws, hs, found := strings.Cut(dim, "x")
	if !found {
		return 0, 0, false
	}
	w, err1 := strconv.ParseFloat(ws, 64)
	h, err2 := strconv.ParseFloat(hs, 64)
	if err1 != nil || err2 != nil || !(w > 0) || !(h > 0) || w > 10000 || h > 10000 {
		return 0, 0, false
	}
	return w * scale, h * scale, true
}
