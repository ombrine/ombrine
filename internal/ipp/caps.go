package ipp

import (
	"slices"
	"strings"
)

// Optional printer capabilities read from printer attributes (the
// printer is untrusted input: every list is bounded and filtered).

const maxCapValues = 64 // entries kept per capability list

// qualityEnums maps print-quality keywords to their enum values (RFC 8011
// 5.2.13).
var qualityEnums = map[string]int32{"draft": 3, "normal": 4, "high": 5}

// validKeyword reports whether s is a plausible IPP keyword (RFC 8011
// 5.1.4: lowercase letters, digits, '-', '_', '.'; 1-255 bytes).
func validKeyword(s string) bool {
	if s == "" || len(s) > 255 {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !(c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '-' || c == '_' || c == '.') {
			return false
		}
	}
	return true
}

func parseCaps(g *Group, p *Printer) {
	if g == nil {
		return
	}
	if u := strings.ToLower(g.String("printer-uuid")); strings.HasPrefix(u, "urn:uuid:") {
		u = u[len("urn:uuid:"):]
		if len(u) == 36 && strings.Trim(u, "0123456789abcdef-") == "" {
			p.UUID = u
		}
	}
	for _, m := range g.Strings("multiple-document-handling-supported") {
		if m == "separate-documents-uncollated-copies" {
			p.Collate = true
		}
	}
	if a := g.Get("number-up-supported"); a != nil {
		var ups []int
		for _, v := range a.Values {
			switch v.Tag {
			case TagInteger:
				ups = append(ups, int(v.Int))
			case TagRange:
				for _, n := range []int{2, 4, 6, 9, 16} {
					if int32(n) >= v.Range[0] && int32(n) <= v.Range[1] {
						ups = append(ups, n)
					}
				}
			}
			if len(ups) > maxCapValues {
				break
			}
		}
		for _, n := range ups {
			if n > 1 && n <= 16 && !slices.Contains(p.NumberUp, n) {
				p.NumberUp = append(p.NumberUp, n)
			}
		}
		slices.Sort(p.NumberUp)
	}
	if a := g.Get("print-quality-supported"); a != nil {
		has := map[int32]bool{}
		for _, v := range a.Values {
			if v.Tag == TagEnum || v.Tag == TagInteger {
				has[v.Int] = true
			}
		}
		for _, k := range []string{"draft", "normal", "high"} {
			if has[qualityEnums[k]] {
				p.Qualities = append(p.Qualities, k)
			}
		}
		if len(p.Qualities) < 2 {
			p.Qualities = nil // nothing to choose
		}
	}
	for _, s := range g.Strings("media-source-supported") {
		if len(p.Sources) >= maxCapValues {
			break
		}
		if validKeyword(s) && !slices.Contains(p.Sources, s) {
			p.Sources = append(p.Sources, s)
		}
	}
	if a := g.Get("pwg-raster-document-resolution-supported"); a != nil {
		for _, v := range a.Values {
			if v.Tag != TagResolution || len(p.RasterResolutions) >= maxCapValues {
				continue
			}
			x, y, units := v.Resolution[0], v.Resolution[1], v.Resolution[2]
			if x != y || (units != 3 && units != 4) { // RFC 8010 3.9: 3 = dpi, 4 = dots per cm
				continue
			}
			dpi := int(x)
			if units == 4 { // dots per centimeter
				dpi = int(float64(x)*2.54 + 0.5)
			}
			if dpi >= 72 && dpi <= 2400 && !slices.Contains(p.RasterResolutions, dpi) {
				p.RasterResolutions = append(p.RasterResolutions, dpi)
			}
		}
		slices.Sort(p.RasterResolutions)
	}
	for _, s := range g.Strings("pwg-raster-document-type-supported") {
		if len(p.RasterTypes) < maxCapValues && validKeyword(s) {
			p.RasterTypes = append(p.RasterTypes, s)
		}
	}
	if s := g.String("pwg-raster-document-sheet-back"); validKeyword(s) {
		p.SheetBack = s
	}
}

// SupportsFormat reports whether the printer lists the MIME type.
func (p Printer) SupportsFormat(mime string) bool {
	for _, f := range p.Formats {
		if strings.EqualFold(f, mime) {
			return true
		}
	}
	return false
}

// ListsPDF reports whether the printer explicitly lists application/pdf
// (SupportsPDF also accepts printers that list nothing).
func (p Printer) ListsPDF() bool { return p.SupportsFormat("application/pdf") }

// SupportsPWGRaster reports whether the printer takes PWG Raster at an
// 8-bit type we produce (sgray_8 or srgb_8) and a usable resolution.
func (p Printer) SupportsPWGRaster() bool {
	if !p.SupportsFormat(FormatPWGRaster) || len(p.RasterResolutions) == 0 {
		return false
	}
	return slices.Contains(p.RasterTypes, "sgray_8") || slices.Contains(p.RasterTypes, "srgb_8")
}

// RasterDPI picks the PWG Raster resolution to print at: the lowest one
// at or above 300 dpi (capped at 600), else the highest available.
func (p Printer) RasterDPI() int {
	best := 0
	for _, r := range p.RasterResolutions {
		if r >= 300 && r <= 600 {
			return r
		}
		if r < 300 {
			best = r
		}
	}
	if best == 0 && len(p.RasterResolutions) > 0 {
		best = p.RasterResolutions[0] // all above 600: the lowest
	}
	return best
}

// RasterColor reports whether to send sRGB (true) or sGray raster for a
// job that wants color.
func (p Printer) RasterColor(wantColor bool) bool {
	hasRGB := slices.Contains(p.RasterTypes, "srgb_8")
	hasGray := slices.Contains(p.RasterTypes, "sgray_8")
	if wantColor {
		return hasRGB
	}
	return !hasGray
}
