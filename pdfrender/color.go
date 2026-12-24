// The CMYK to RGB coefficients come from pdf.js, Apache-2.0; see THIRD_PARTY_NOTICES.md.

package pdfrender

import (
	"math"

	"browser/pdfread"
)

// Colour spaces (PDF 32000-1 8.6). Everything converts to sRGB:
// ICC-based spaces are approximated by their component count (or their
// Alternate), calibrated spaces by the device spaces, Lab exactly.

type colorSpace interface {
	nComps() int
	// toRGB converts components (in their natural ranges) to 0..1 RGB.
	toRGB(c []float64) (r, g, b float64)
	// initial returns the initial colour (8.6.5).
	initial() []float64
	name() string
}

type deviceGray struct{}
type deviceRGB struct{}
type deviceCMYK struct{}

func (deviceGray) nComps() int        { return 1 }
func (deviceGray) initial() []float64 { return []float64{0} }
func (deviceGray) name() string       { return "DeviceGray" }
func (deviceGray) toRGB(c []float64) (float64, float64, float64) {
	g := clamp01(at(c, 0))
	return g, g, g
}

func (deviceRGB) nComps() int        { return 3 }
func (deviceRGB) initial() []float64 { return []float64{0, 0, 0} }
func (deviceRGB) name() string       { return "DeviceRGB" }
func (deviceRGB) toRGB(c []float64) (float64, float64, float64) {
	return clamp01(at(c, 0)), clamp01(at(c, 1)), clamp01(at(c, 2))
}

func (deviceCMYK) nComps() int        { return 4 }
func (deviceCMYK) initial() []float64 { return []float64{0, 0, 0, 1} }
func (deviceCMYK) name() string       { return "DeviceCMYK" }
func (deviceCMYK) toRGB(c []float64) (float64, float64, float64) {
	return cmykToRGB(clamp01(at(c, 0)), clamp01(at(c, 1)), clamp01(at(c, 2)), clamp01(at(c, 3)))
}

// cmykToRGB approximates a SWOP-like CMYK profile with the polynomial fit
// pdf.js uses (Apache-2.0, a fit of an uncoated CMYK ICC profile): much
// closer to what print previews and other viewers show than the naive
// (1-c)(1-k) formula, which gives oversaturated blues and greens.
func cmykToRGB(c, m, y, k float64) (float64, float64, float64) {
	r := 255 + c*(-4.387332384609988*c+54.48615194189176*m+18.82290502165302*y+212.25662451639585*k-285.2331026137004) +
		m*(1.7149763477362134*m-5.6096736904047315*y-17.873870861415444*k-5.497006427196366) +
		y*(-2.5217340131683033*y-21.248923337353073*k+17.5119270841813) +
		k*(-21.86122147463605*k-189.48180835922747)
	g := 255 + c*(8.841041422036149*c+60.118027045597366*m+6.871425592049007*y+31.159100130055922*k-79.2970844816548) +
		m*(-15.310361306967817*m+17.575251261109482*y+131.35250912493976*k-190.9453302588951) +
		y*(4.444339102852739*y+9.8632861493405*k-24.86741582555878) +
		k*(-20.737325471181034*k-187.80453709719578)
	b := 255 + c*(0.8842522430003296*c+8.078677503112928*m+30.89978309703729*y-0.23883238689178934*k-14.183576799673286) +
		m*(10.49593273432072*m+63.02378494754052*y+50.606957656360734*k-112.23884253719248) +
		y*(0.03296041114873217*y+115.60384449646641*k-193.58209356861505) +
		k*(-22.33816807309886*k-180.12613974708367)
	// black point compensation: pure K is black (text set in 0 0 0 1 k
	// would otherwise come out dark grey); k = 0 colours are unchanged
	const kr, kg, kb = 43.65696 / 255, 46.45814 / 255, 52.53569 / 255 // the fit at (0, 0, 0, 1)
	bpc := func(v, kv float64) float64 { return clamp01((clamp01(v/255) - k*kv) / (1 - k*kv)) }
	return bpc(r, kr), bpc(g, kg), bpc(b, kb)
}

func at(c []float64, i int) float64 {
	if i < len(c) {
		return c[i]
	}
	return 0
}

func clamp01(v float64) float64 {
	if v < 0 || v != v {
		return 0
	}
	if v > 1 {
		return 1
	}
	return v
}

// labSpace is CIE L*a*b* with a white point.
type labSpace struct {
	wp    [3]float64
	rng   [4]float64
	ncomp int
}

func (l *labSpace) nComps() int  { return 3 }
func (l *labSpace) name() string { return "Lab" }
func (l *labSpace) initial() []float64 {
	return []float64{0, clamp(0, l.rng[0], l.rng[1]), clamp(0, l.rng[2], l.rng[3])}
}
func (l *labSpace) toRGB(c []float64) (float64, float64, float64) {
	L := clamp(at(c, 0), 0, 100)
	a := clamp(at(c, 1), l.rng[0], l.rng[1])
	bb := clamp(at(c, 2), l.rng[2], l.rng[3])
	m := (L + 16) / 116
	ll := m + a/500
	n := m - bb/200
	g := func(x float64) float64 {
		if x >= 6.0/29 {
			return x * x * x
		}
		return 108.0 / 841 * (x - 4.0/29)
	}
	X, Y, Z := l.wp[0]*g(ll), l.wp[1]*g(m), l.wp[2]*g(n)
	// Bradford-free approximation: scale to D65 then XYZ -> linear sRGB
	X, Z = X*0.9505/l.wp[0], Z*1.089/l.wp[2]
	r := 3.2406*X - 1.5372*Y - 0.4986*Z
	gg := -0.9689*X + 1.8758*Y + 0.0415*Z
	b := 0.0557*X - 0.2040*Y + 1.0570*Z
	return srgbGamma(r), srgbGamma(gg), srgbGamma(b)
}

func srgbGamma(v float64) float64 {
	v = clamp01(v)
	if v <= 0.0031308 {
		return 12.92 * v
	}
	return 1.055*math.Pow(v, 1/2.4) - 0.055
}

// indexedSpace maps an index through a lookup table into a base space.
type indexedSpace struct {
	base   colorSpace
	hival  int
	lookup []byte
}

func (s *indexedSpace) nComps() int        { return 1 }
func (s *indexedSpace) name() string       { return "Indexed" }
func (s *indexedSpace) initial() []float64 { return []float64{0} }
func (s *indexedSpace) toRGB(c []float64) (float64, float64, float64) {
	i := int(math.Round(at(c, 0)))
	if i < 0 {
		i = 0
	}
	if i > s.hival {
		i = s.hival
	}
	n := s.base.nComps()
	var comps [maxFuncOutputs]float64
	dec := baseDecode(s.base)
	for k := 0; k < n && k < len(comps); k++ {
		v := 0.0
		if p := i*n + k; p < len(s.lookup) {
			v = float64(s.lookup[p]) / 255
		}
		comps[k] = dec[2*k] + v*(dec[2*k+1]-dec[2*k])
	}
	return s.base.toRGB(comps[:n])
}

// baseDecode returns the natural component ranges of a space (used to
// scale 0..1 samples).
func baseDecode(cs colorSpace) []float64 {
	if l, ok := cs.(*labSpace); ok {
		return []float64{0, 100, l.rng[0], l.rng[1], l.rng[2], l.rng[3]}
	}
	n := cs.nComps()
	out := make([]float64, 2*n)
	for i := 0; i < n; i++ {
		out[2*i+1] = 1
	}
	return out
}

// separationSpace covers Separation and DeviceN: a tint transform into
// an alternate space. A small cache memoizes recent conversions.
type separationSpace struct {
	n      int
	alt    colorSpace
	tint   function
	none   bool // Separation /None: paints nothing
	all    bool // Separation /All: registration colour, treated as gray
	nm     string
	cacheK []float64
	cacheV [3]float64
}

func (s *separationSpace) nComps() int  { return s.n }
func (s *separationSpace) name() string { return s.nm }
func (s *separationSpace) initial() []float64 {
	out := make([]float64, s.n)
	for i := range out {
		out[i] = 1
	}
	return out
}
func (s *separationSpace) toRGB(c []float64) (float64, float64, float64) {
	if s.all {
		g := 1 - clamp01(at(c, 0))
		return g, g, g
	}
	if s.tint == nil {
		g := 1 - clamp01(at(c, 0))
		return g, g, g
	}
	var out [maxFuncOutputs]float64
	no := s.tint.nOut()
	if no > len(out) {
		no = len(out)
	}
	in := c
	if len(in) > s.n {
		in = in[:s.n]
	}
	s.tint.eval(in, out[:no])
	return s.alt.toRGB(out[:no])
}

// patternSpace is the Pattern colour space; under is the space of
// uncoloured patterns' colour components (nil for coloured patterns).
type patternSpace struct{ under colorSpace }

func (p *patternSpace) nComps() int {
	if p.under != nil {
		return p.under.nComps()
	}
	return 0
}
func (p *patternSpace) name() string       { return "Pattern" }
func (p *patternSpace) initial() []float64 { return nil }
func (p *patternSpace) toRGB(c []float64) (float64, float64, float64) {
	if p.under != nil {
		return p.under.toRGB(c)
	}
	return 0, 0, 0
}

// resolveColorSpace parses a colour space object, looking names up in
// the resources' /ColorSpace dictionary.
func (r *Renderer) resolveColorSpace(o pdfread.Object, res pdfread.Dict, b *pdfread.Budget) colorSpace {
	cs := r.colorSpace(o, res, b, 0)
	if cs == nil {
		return deviceGray{}
	}
	return cs
}

func (r *Renderer) colorSpace(o pdfread.Object, res pdfread.Dict, b *pdfread.Budget, depth int) colorSpace {
	if depth > 6 {
		return nil
	}
	d := r.doc
	o = d.Resolve(o)
	switch v := o.(type) {
	case pdfread.Name:
		switch v {
		case "DeviceGray", "G", "CalGray":
			return deviceGray{}
		case "DeviceRGB", "RGB", "CalRGB":
			return deviceRGB{}
		case "DeviceCMYK", "CMYK":
			return deviceCMYK{}
		case "Pattern":
			return &patternSpace{}
		}
		if res != nil {
			if csd := d.Dict(res["ColorSpace"]); csd != nil {
				if e, ok := csd[v]; ok {
					return r.colorSpace(e, nil, b, depth+1)
				}
			}
		}
		return nil
	case pdfread.Array:
		if len(v) == 0 {
			return nil
		}
		// cache parsed array spaces by identity of their first ref
		fam := d.Name(v[0])
		switch fam {
		case "DeviceGray", "CalGray", "G":
			return deviceGray{}
		case "DeviceRGB", "CalRGB", "RGB":
			return deviceRGB{}
		case "DeviceCMYK", "CMYK":
			return deviceCMYK{}
		case "Lab":
			l := &labSpace{wp: [3]float64{0.9505, 1, 1.089}, rng: [4]float64{-100, 100, -100, 100}}
			if len(v) > 1 {
				dd := d.Dict(v[1])
				if wp := numArray(d, dd["WhitePoint"]); len(wp) == 3 && wp[0] > 0 && wp[1] > 0 && wp[2] > 0 {
					l.wp = [3]float64{wp[0], wp[1], wp[2]}
				}
				if rg := numArray(d, dd["Range"]); len(rg) == 4 {
					l.rng = [4]float64{rg[0], rg[1], rg[2], rg[3]}
				}
			}
			return l
		case "ICCBased":
			if len(v) < 2 {
				return nil
			}
			s := d.Stream(v[1])
			if s == nil {
				return nil
			}
			n, _ := d.Int(s.Dict["N"])
			switch n {
			case 1:
				return deviceGray{}
			case 3:
				return deviceRGB{}
			case 4:
				return deviceCMYK{}
			}
			if alt := s.Dict["Alternate"]; alt != nil {
				return r.colorSpace(alt, res, b, depth+1)
			}
			return nil
		case "Indexed", "I":
			if len(v) < 4 {
				return nil
			}
			base := r.colorSpace(v[1], res, b, depth+1)
			if base == nil {
				return nil
			}
			if _, bad := base.(*patternSpace); bad {
				return nil
			}
			if _, bad := base.(*indexedSpace); bad {
				return nil
			}
			hival, _ := d.Int(v[2])
			hival = max(0, min(hival, 255))
			var lookup []byte
			switch lu := d.Resolve(v[3]).(type) {
			case pdfread.String:
				lookup = []byte(lu)
			case *pdfread.Stream:
				lookup, _ = d.Decode(lu, b)
			}
			return &indexedSpace{base: base, hival: hival, lookup: lookup}
		case "Separation":
			if len(v) < 4 {
				return nil
			}
			s := &separationSpace{n: 1, nm: "Separation"}
			switch d.Name(v[1]) {
			case "None":
				s.none = true
			case "All":
				s.all = true
			}
			s.alt = r.colorSpace(v[2], res, b, depth+1)
			if s.alt == nil {
				s.alt = deviceGray{}
			}
			if f, err := r.loadFunction(v[3], b); err == nil {
				s.tint = f
			}
			return s
		case "DeviceN":
			if len(v) < 4 {
				return nil
			}
			names := d.Array(v[1])
			if len(names) == 0 || len(names) > maxFuncInputs*4 {
				return nil
			}
			s := &separationSpace{n: len(names), nm: "DeviceN"}
			allNone := true
			for _, nm := range names {
				if d.Name(nm) != "None" {
					allNone = false
				}
			}
			s.none = allNone
			s.alt = r.colorSpace(v[2], res, b, depth+1)
			if s.alt == nil {
				s.alt = deviceGray{}
			}
			if f, err := r.loadFunction(v[3], b); err == nil {
				s.tint = f
			}
			return s
		case "Pattern":
			p := &patternSpace{}
			if len(v) > 1 {
				p.under = r.colorSpace(v[1], res, b, depth+1)
			}
			return p
		}
	case *pdfread.Stream:
		// some writers reference an ICC stream directly
		n, _ := d.Int(v.Dict["N"])
		switch n {
		case 1:
			return deviceGray{}
		case 3:
			return deviceRGB{}
		case 4:
			return deviceCMYK{}
		}
	}
	return nil
}
