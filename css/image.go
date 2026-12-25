package css

import (
	"math"
	"strings"
)

// Image is a computed <image> value: *URLImage, *LinearGradient,
// *RadialGradient, *ConicGradient or *ImageSet. A nil Image means none.
type Image interface {
	String() string
	isImage()
}

// ColorImage is image(<color>), a solid-color image (the computed value
// of none inside light-dark(), CSS Color 5 §8).
type ColorImage struct{ Color Color }

func (*ColorImage) isImage()         {}
func (c *ColorImage) String() string { return "image(" + c.Color.String() + ")" }

// URLImage is url(...).
type URLImage struct{ URL string }

func (*URLImage) isImage()         {}
func (u *URLImage) String() string { return "url(" + SerializeString(u.URL) + ")" }

// ColorStop is a gradient color stop or (Hint) a color transition hint.
// Pos.Unit == UnitAuto means no position given. For conic gradients
// positions are percentages of a full turn.
type ColorStop struct {
	Color Color
	Pos   Length
	Hint  bool
	// Angle marks a conic stop position given as an angle (Pos still holds
	// a percentage of a turn); it only affects serialization.
	Angle bool
}

// interpolationString serializes a gradient's color interpolation method
// ("in <space> [<hue> hue]"), or "" when it is the default: srgb for
// gradients whose colors are all legacy, oklab otherwise (CSS Images 4
// §3.1), with shorter hue interpolation.
func interpolationString(space, hue string, stops []ColorStop) string {
	if space == "" {
		return ""
	}
	if hue == "" && (space == "srgb" || space == "oklab") {
		legacy := true
		for _, s := range stops {
			if !s.Hint && !s.Color.IsLegacy() {
				legacy = false
				break
			}
		}
		if (space == "srgb") == legacy {
			return ""
		}
	}
	return interpolationText(space, hue)
}

func interpolationText(space, hue string) string {
	if hue != "" {
		return "in " + space + " " + hue + " hue"
	}
	return "in " + space
}

// joinFirst joins non-empty gradient prelude components with spaces.
func joinFirst(parts ...string) string {
	out := ""
	for _, p := range parts {
		if p == "" {
			continue
		}
		if out != "" {
			out += " "
		}
		out += p
	}
	return out
}

// LinearGradient is linear-gradient() / repeating-linear-gradient().
type LinearGradient struct {
	Repeating bool
	// Angle in degrees (CSS convention: 0 = to top, 90 = to right). When
	// ToCorner is set, the angle depends on the box: use AngleFor.
	Angle    float64
	ToCorner bool
	// CornerX / CornerY name the corner of "to <corner>"; without
	// ToCorner, a non-zero one is the side of "to <side>" (kept for
	// serialization, as in Blink; Angle holds its angle).
	CornerX int // -1 left, +1 right
	CornerY int // -1 top, +1 bottom
	Stops   []ColorStop
	// Space is the interpolation color space given with "in" (canonical
	// name, "" when omitted: srgb if all colors are legacy, else oklab);
	// Hue the hue interpolation method for polar spaces ("" = shorter).
	Space string
	Hue   string
}

func (*LinearGradient) isImage() {}

// AngleFor returns the gradient angle (degrees) for a box of size w×h.
func (g *LinearGradient) AngleFor(w, h float64) float64 {
	if !g.ToCorner {
		return g.Angle
	}
	// the angle is such that the 50% line passes through the other corners
	a := math.Atan2(w, h) * 180 / math.Pi // angle of "to top right" measured from top
	switch {
	case g.CornerX > 0 && g.CornerY < 0:
		return 90 - (90 - a)
	case g.CornerX > 0 && g.CornerY > 0:
		return 180 - a
	case g.CornerX < 0 && g.CornerY > 0:
		return 180 + a
	default:
		return 360 - a
	}
}

func (g *LinearGradient) String() string {
	name := "linear-gradient("
	if g.Repeating {
		name = "repeating-linear-gradient("
	}
	var first string
	if g.ToCorner {
		x := map[int]string{-1: "left", 1: "right"}[g.CornerX]
		y := map[int]string{-1: "top", 1: "bottom"}[g.CornerY]
		first = "to " + strings.TrimSpace(x+" "+y)
		if g.CornerX != 0 && g.CornerY != 0 {
			first = "to " + x + " " + y
		}
	} else if g.CornerX != 0 || g.CornerY != 0 {
		if g.CornerX != 0 || g.CornerY != 1 { // "to bottom" is the default
			first = "to " + map[int]string{-1: "left", 1: "right"}[g.CornerX] + map[int]string{-1: "top", 1: "bottom"}[g.CornerY]
		}
	} else if g.Angle != 180 {
		first = FormatNumber(g.Angle) + "deg"
	}
	first = joinFirst(first, interpolationString(g.Space, g.Hue, g.Stops))
	return name + joinGradient(first, g.Stops, false) + ")"
}

func joinGradient(first string, stops []ColorStop, conic bool) string {
	var parts []string
	if first != "" {
		parts = append(parts, first)
	}
	for _, s := range stops {
		if s.Hint {
			parts = append(parts, s.Pos.String())
			continue
		}
		p := s.Color.String()
		if s.Pos.Unit != UnitAuto {
			if conic && s.Angle && s.Pos.Unit == UnitPercent {
				p += " " + FormatNumber(s.Pos.Value*3.6) + "deg"
			} else {
				p += " " + s.Pos.String()
			}
		}
		parts = append(parts, p)
	}
	return strings.Join(parts, ", ")
}

// RadialShape is circle or ellipse.
type RadialShape uint8

const (
	RadialEllipse RadialShape = iota
	RadialCircle
)

// RadialExtent is the size keyword of a radial gradient.
type RadialExtent uint8

const (
	ExtentFarthestCorner RadialExtent = iota
	ExtentFarthestSide
	ExtentClosestCorner
	ExtentClosestSide
	ExtentExplicit // RX/RY
)

var extentNames = []string{"farthest-corner", "farthest-side", "closest-corner", "closest-side", ""}

// RadialGradient is radial-gradient() / repeating-radial-gradient().
type RadialGradient struct {
	Repeating bool
	Shape     RadialShape
	Extent    RadialExtent
	RX, RY    Length // explicit size (circle uses RX)
	Position  Position2D
	Stops     []ColorStop
	Space     string // as LinearGradient
	Hue       string
}

func (*RadialGradient) isImage() {}

func (g *RadialGradient) String() string {
	name := "radial-gradient("
	if g.Repeating {
		name = "repeating-radial-gradient("
	}
	var p []string
	if g.Shape == RadialCircle && g.Extent != ExtentExplicit {
		p = append(p, "circle") // a single explicit size implies circle
	}
	if g.Extent == ExtentExplicit {
		p = append(p, g.RX.String())
		if g.Shape == RadialEllipse {
			p = append(p, g.RY.String())
		}
	} else if g.Extent != ExtentFarthestCorner {
		p = append(p, extentNames[g.Extent])
	}
	if !(g.Position.X == Pct(50) && g.Position.Y == Pct(50)) {
		p = append(p, "at "+g.Position.String())
	}
	p = append(p, interpolationString(g.Space, g.Hue, g.Stops))
	return name + joinGradient(joinFirst(p...), g.Stops, false) + ")"
}

// ConicGradient is conic-gradient() / repeating-conic-gradient().
type ConicGradient struct {
	Repeating bool
	From      float64 // degrees
	Position  Position2D
	Stops     []ColorStop // positions as % of a turn
	Space     string      // as LinearGradient
	Hue       string
}

func (*ConicGradient) isImage() {}

func (g *ConicGradient) String() string {
	name := "conic-gradient("
	if g.Repeating {
		name = "repeating-conic-gradient("
	}
	var p []string
	if g.From != 0 {
		p = append(p, "from "+FormatNumber(g.From)+"deg")
	}
	if !(g.Position.X == Pct(50) && g.Position.Y == Pct(50)) {
		p = append(p, "at "+g.Position.String())
	}
	p = append(p, interpolationString(g.Space, g.Hue, g.Stops))
	return name + joinGradient(joinFirst(p...), g.Stops, true) + ")"
}

// ImageSetOption is one image-set() candidate.
type ImageSetOption struct {
	Image      Image
	Resolution float64 // dppx
	Type       string
}

// ImageSet is image-set() / -webkit-image-set().
type ImageSet struct{ Options []ImageSetOption }

func (*ImageSet) isImage() {}

func (s *ImageSet) String() string {
	var parts []string
	for _, o := range s.Options {
		p := o.Image.String() + " " + FormatNumber(o.Resolution) + "x"
		if o.Type != "" {
			p += " type(" + SerializeString(o.Type) + ")"
		}
		parts = append(parts, p)
	}
	return "image-set(" + strings.Join(parts, ", ") + ")"
}

// Best picks the option best suited to the device pixel ratio.
func (s *ImageSet) Best(dpr float64) Image {
	var best *ImageSetOption
	for i := range s.Options {
		o := &s.Options[i]
		if best == nil {
			best = o
			continue
		}
		// prefer the smallest resolution >= dpr, else the largest
		if (o.Resolution >= dpr && (best.Resolution < dpr || o.Resolution < best.Resolution)) ||
			(best.Resolution < dpr && o.Resolution > best.Resolution) {
			best = o
		}
	}
	if best == nil {
		return nil
	}
	return best.Image
}

// ---------------------------------------------------------------------------
// specified images (colors and lengths not yet computed)

type specStop struct {
	color *specColor
	pos   Length
	pos2  Length // second position (double-position stops); UnitAuto if absent
	hint  bool
	// ang/ang2: conic position given as an angle (pos/pos2 hold % of a turn)
	ang, ang2 bool
}

type specImage struct {
	kind      uint8         // 0 url, 1 linear, 2 radial, 3 conic, 4 image-set, 5 light-dark
	ld        [2]*specImage // light-dark(): light, dark (nil = none)
	url       string
	repeating bool
	angle     float64
	toCorner  bool
	cx, cy    int
	shape     RadialShape
	extent    RadialExtent
	rx, ry    Length
	pos       specPosition
	from      float64
	stops     []specStop
	space     string
	hue       string
	set       []specSetOpt
}

type specSetOpt struct {
	img *specImage
	res float64
	typ string
}

func (s *specImage) compute(cx *computeCtx) Image {
	return s.computeDepth(cx, 0)
}

func (s *specImage) computeDepth(cx *computeCtx, depth int) Image {
	if s == nil || depth > maxCVDepth {
		return nil
	}
	switch s.kind {
	case 0:
		return &URLImage{URL: cx.resolveURL(s.url)}
	case 1:
		return &LinearGradient{Repeating: s.repeating, Angle: s.angle, ToCorner: s.toCorner, CornerX: s.cx, CornerY: s.cy, Stops: computeStops(s.stops, cx), Space: s.space, Hue: s.hue}
	case 2:
		g := &RadialGradient{Repeating: s.repeating, Shape: s.shape, Extent: s.extent, Position: s.pos.compute(cx), Stops: computeStops(s.stops, cx), Space: s.space, Hue: s.hue}
		if s.extent == ExtentExplicit {
			g.RX = cx.length(s.rx)
			g.RY = cx.length(s.ry)
		}
		return g
	case 3:
		return &ConicGradient{Repeating: s.repeating, From: s.from, Position: s.pos.compute(cx), Stops: computeStops(s.stops, cx), Space: s.space, Hue: s.hue}
	case 5:
		img := s.ld[0]
		if cx.dark {
			img = s.ld[1]
		}
		if img == nil {
			return &ColorImage{Color: Transparent}
		}
		return img.computeDepth(cx, depth+1)
	case 4:
		set := &ImageSet{}
		for _, o := range s.set {
			set.Options = append(set.Options, ImageSetOption{Image: o.img.computeDepth(cx, depth+1), Resolution: o.res, Type: o.typ})
		}
		return set
	}
	return nil
}

func computeStops(st []specStop, cx *computeCtx) []ColorStop {
	out := make([]ColorStop, 0, len(st))
	for _, s := range st {
		if s.hint {
			out = append(out, ColorStop{Hint: true, Pos: cx.length(s.pos), Angle: s.ang})
			continue
		}
		c := cx.color(s.color)
		out = append(out, ColorStop{Color: c, Pos: cx.length(s.pos), Angle: s.ang})
		if s.pos2.Unit != UnitAuto {
			out = append(out, ColorStop{Color: c, Pos: cx.length(s.pos2), Angle: s.ang2})
		}
	}
	return out
}

// parseImage parses an <image> (url or gradient or image-set).
func parseImage(p *vcur) (*specImage, bool) {
	return parseImageDepth(p, 0)
}

func parseImageDepth(p *vcur, depth int) (*specImage, bool) {
	if depth > maxCVDepth {
		return nil, false
	}
	c := p.peek()
	if c == nil {
		return nil, false
	}
	if c.Type == URLToken {
		p.i++
		return &specImage{kind: 0, url: p.resolve(c.Value)}, true
	}
	if c.Type != FunctionToken {
		return nil, false
	}
	name := asciiLower(c.Value)
	switch name {
	case "url", "src":
		a := trimWS(c.Children)
		if len(a) < 1 || a[0].Type != StringToken {
			return nil, false
		}
		p.i++
		return &specImage{kind: 0, url: p.resolve(a[0].Value)}, true
	case "linear-gradient", "repeating-linear-gradient", "-webkit-linear-gradient", "-webkit-repeating-linear-gradient":
		img, ok := parseLinearGradient(c.Children, strings.Contains(name, "repeating"), strings.HasPrefix(name, "-"), p.base)
		if ok {
			p.i++
		}
		return img, ok
	case "radial-gradient", "repeating-radial-gradient", "-webkit-radial-gradient", "-webkit-repeating-radial-gradient":
		img, ok := parseRadialGradient(c.Children, strings.Contains(name, "repeating"), strings.HasPrefix(name, "-"))
		if ok {
			p.i++
		}
		return img, ok
	case "conic-gradient", "repeating-conic-gradient":
		img, ok := parseConicGradient(c.Children, strings.Contains(name, "repeating"))
		if ok {
			p.i++
		}
		return img, ok
	case "image-set", "-webkit-image-set":
		img, ok := parseImageSet(c.Children, p.base, depth+1)
		if ok {
			p.i++
		}
		return img, ok
	case "light-dark":
		img, ok := parseLightDarkImage(c.Children, p.base, depth+1)
		if ok {
			p.i++
		}
		return img, ok
	}
	return nil, false
}

// parseLightDarkImage parses light-dark(<image> | none, <image> | none)
// (CSS Color 5 §8).
func parseLightDarkImage(v []ComponentValue, base string, depth int) (*specImage, bool) {
	if depth > maxCVDepth {
		return nil, false
	}
	parts := splitCommas(v)
	if len(parts) != 2 {
		return nil, false
	}
	s := &specImage{kind: 5}
	for i, part := range parts {
		cur := &vcur{v: part, base: base}
		if _, ok := cur.keyword("none"); ok {
			if !cur.done() {
				return nil, false
			}
			continue
		}
		img, ok := parseImageDepth(cur, depth+1)
		if !ok || !cur.done() {
			return nil, false
		}
		s.ld[i] = img
	}
	return s, true
}

func parseImageSet(v []ComponentValue, base string, depth int) (*specImage, bool) {
	if depth > maxCVDepth {
		return nil, false
	}
	parts := splitCommas(v)
	if len(parts) > maxCSSListItems {
		return nil, false
	}
	s := &specImage{kind: 4}
	for _, part := range parts {
		cur := &vcur{v: trimWS(part), base: base}
		var img *specImage
		if c := cur.peek(); c != nil && c.Type == StringToken {
			cur.i++
			img = &specImage{kind: 0, url: cur.resolve(c.Value)}
		} else {
			var ok bool
			img, ok = parseImageDepth(cur, depth+1)
			if !ok || img.kind == 4 {
				return nil, false
			}
		}
		opt := specSetOpt{img: img, res: 1}
		for !cur.done() {
			c := cur.next()
			if r, ok := parseDimensionCV(c, catResolution, false); ok {
				opt.res = r
				continue
			}
			if c.IsFunction("type") {
				a := trimWS(c.Children)
				if len(a) == 1 && a[0].Type == StringToken {
					opt.typ = a[0].Value
					continue
				}
			}
			return nil, false
		}
		s.set = append(s.set, opt)
	}
	return s, len(s.set) > 0
}

const maxColorStops = 512

// parseColorStops parses <color-stop-list> (angles allowed for conic).
func parseColorStops(parts [][]ComponentValue, conic bool) ([]specStop, bool) {
	if len(parts) > maxColorStops {
		return nil, false
	}
	var stops []specStop
	isAng := false // set by parsePos: the last position was an angle
	parsePos := func(c *ComponentValue) (Length, bool) {
		isAng = false
		if conic {
			if a, ok := parseAngleCV(c, true); ok {
				isAng = true
				return Pct(a / 3.6), true
			}
			if c.Type == PercentageToken {
				return Pct(c.Num), true
			}
			return Length{}, false
		}
		return parseLengthCV(c, fNeg|fPct)
	}
	lastWasHint := true
	for _, part := range parts {
		cur := newCur(trimWS(part))
		var st specStop
		st.pos = LengthAuto
		st.pos2 = LengthAuto
		// hint: single position
		if c := cur.peek(); c != nil {
			if l, ok := parsePos(c); ok {
				save := cur.i
				cur.i++
				if cur.done() {
					if lastWasHint {
						return nil, false
					}
					stops = append(stops, specStop{hint: true, pos: l, ang: isAng})
					lastWasHint = true
					continue
				}
				cur.i = save
			}
		}
		for !cur.done() {
			c := cur.peek()
			if st.color == nil {
				if sc, ok := parseColorCV(c); ok {
					cur.i++
					st.color = sc
					continue
				}
			}
			if l, ok := parsePos(c); ok {
				cur.i++
				if st.pos.Unit == UnitAuto {
					st.pos, st.ang = l, isAng
				} else if st.pos2.Unit == UnitAuto {
					st.pos2, st.ang2 = l, isAng
				} else {
					return nil, false
				}
				continue
			}
			return nil, false
		}
		if st.color == nil {
			return nil, false
		}
		stops = append(stops, st)
		lastWasHint = false
	}
	if lastWasHint || len(stops) < 1 {
		return nil, false
	}
	n := 0
	for _, s := range stops {
		if !s.hint {
			n++
		}
	}
	if n < 2 {
		// a single stop is allowed (renders as solid) per CSS Images 4
		if n == 1 && len(stops) == 1 {
			return stops, true
		}
		return nil, false
	}
	return stops, true
}

// parseInterpolation parses an optional <color-interpolation-method>
// ("in <space> [<hue> hue]"). It sets g.space to the canonical space name
// (xyz is xyz-d65) and g.hue to the hue method ("" for shorter); found
// reports whether one was present.
func parseInterpolation(cur *vcur, g *specImage) (found, ok bool) {
	if _, ok := cur.keyword("in"); !ok {
		return false, true
	}
	sp, ok := cur.ident()
	if !ok {
		return false, false
	}
	cs, ok := colorSpaceByName(sp)
	if !ok {
		return false, false
	}
	sp = colorSpaceNames[cs]
	hue := ""
	if isPolarSpace(sp) {
		if k, ok := cur.keyword("shorter", "longer", "increasing", "decreasing"); ok {
			if _, ok := cur.keyword("hue"); !ok {
				return false, false
			}
			if k != "shorter" {
				hue = k
			}
		}
	}
	g.space, g.hue = sp, hue
	return true, true
}

// parseGradientPosition parses a <position> (gradients, mask-position): the 3-value
// form is only valid in background-position.
func parseGradientPosition(p *vcur) (specPosition, bool) {
	start := p.i
	pos, ok := parsePosition(p)
	if !ok {
		return pos, false
	}
	n := 0
	for _, c := range p.v[start:p.i] {
		if c.Type != WhitespaceToken {
			n++
		}
	}
	if n == 3 {
		p.i = start
		return specPosition{}, false
	}
	return pos, true
}

func parseLinearGradient(v []ComponentValue, repeating, legacy bool, base string) (*specImage, bool) {
	parts := splitCommas(v)
	g := &specImage{kind: 1, repeating: repeating, angle: 180}
	first := newCur(trimWS(parts[0]))
	consumed := false
	hasInterp, ok := parseInterpolation(first, g)
	if !ok {
		return nil, false
	}
	consumed = hasInterp
	if c := first.peek(); c != nil {
		if a, ok := parseAngleCV(c, true); ok {
			first.i++
			if legacy {
				a = 90 - a
			}
			g.angle = a
			consumed = true
		} else if legacy {
			// -webkit-linear-gradient(top|left|right|bottom [corner], ...)
			x, y := 0, 0
			okAny := false
			for !first.done() {
				k, ok := first.keyword("top", "bottom", "left", "right")
				if !ok {
					break
				}
				okAny = true
				switch k {
				case "top":
					y = 1 // legacy names the start side: "top" = to bottom
				case "bottom":
					y = -1
				case "left":
					x = 1
				case "right":
					x = -1
				}
			}
			if okAny {
				consumed = true
				setDirection(g, x, y)
			}
		} else if _, ok := first.keyword("to"); ok {
			x, y := 0, 0
			for i := 0; i < 2 && !first.done(); i++ {
				k, ok := first.keyword("top", "bottom", "left", "right")
				if !ok {
					if i > 0 {
						break // "to top in oklab": the interpolation method follows
					}
					return nil, false
				}
				switch k {
				case "top":
					if y != 0 {
						return nil, false
					}
					y = -1
				case "bottom":
					if y != 0 {
						return nil, false
					}
					y = 1
				case "left":
					if x != 0 {
						return nil, false
					}
					x = -1
				case "right":
					if x != 0 {
						return nil, false
					}
					x = 1
				}
			}
			if x == 0 && y == 0 {
				return nil, false
			}
			setDirection(g, x, y)
			if !g.toCorner {
				g.cx, g.cy = x, y // "to <side>" serializes as such
			}
			consumed = true
		}
		if !hasInterp {
			found, ok := parseInterpolation(first, g)
			if !ok {
				return nil, false
			}
			consumed = consumed || found
		}
	}
	if consumed {
		if !first.done() {
			return nil, false
		}
		parts = parts[1:]
	}
	stops, ok := parseColorStops(parts, false)
	if !ok {
		return nil, false
	}
	g.stops = stops
	return g, true
}

func setDirection(g *specImage, x, y int) {
	switch {
	case x == 0 && y == -1:
		g.angle = 0
	case x == 0 && y == 1:
		g.angle = 180
	case x == -1 && y == 0:
		g.angle = 270
	case x == 1 && y == 0:
		g.angle = 90
	default:
		g.toCorner = true
		g.cx, g.cy = x, y
	}
}

func parseRadialGradient(v []ComponentValue, repeating, legacy bool) (*specImage, bool) {
	parts := splitCommas(v)
	g := &specImage{kind: 2, repeating: repeating}
	g.pos = specPosition{x: Pct(50), y: Pct(50)}
	first := newCur(trimWS(parts[0]))
	consumed := false
	shapeSet, sizeSet := false, false
	var sizes []Length
	// The grammar is [[<shape> || <size>]? [at <position>]?] ||
	// <color-interpolation-method>: group tracks the first part (0 not
	// started, 1 shape/size seen, 2 position seen, 3 closed by "in").
	group, hasInterp, lenRun := 0, false, false
	for !first.done() {
		c := first.peek()
		wasLen := lenRun
		lenRun = false
		if c.Type == IdentToken {
			k := asciiLower(c.Value)
			switch k {
			case "circle", "ellipse", "closest-side", "closest-corner", "farthest-side", "farthest-corner", "contain", "cover":
				if group >= 2 || (!legacy && (k == "contain" || k == "cover")) {
					return nil, false
				}
				group = 1
			}
			switch k {
			case "circle", "ellipse":
				if shapeSet {
					return nil, false
				}
				shapeSet = true
				if k == "circle" {
					g.shape = RadialCircle
				}
				first.i++
				consumed = true
				continue
			case "closest-side", "closest-corner", "farthest-side", "farthest-corner", "contain", "cover":
				if sizeSet {
					return nil, false
				}
				sizeSet = true
				g.extent = map[string]RadialExtent{"closest-side": ExtentClosestSide, "closest-corner": ExtentClosestCorner,
					"farthest-side": ExtentFarthestSide, "farthest-corner": ExtentFarthestCorner,
					"contain": ExtentClosestSide, "cover": ExtentFarthestCorner}[k]
				first.i++
				consumed = true
				continue
			case "at":
				if group >= 2 {
					return nil, false
				}
				group = 2
				first.i++
				pos, ok := parseGradientPosition(first)
				if !ok {
					return nil, false
				}
				g.pos = pos
				consumed = true
				continue
			case "in":
				if hasInterp {
					return nil, false
				}
				if _, ok := parseInterpolation(first, g); !ok {
					return nil, false
				}
				hasInterp = true
				if group > 0 {
					group = 3
				}
				consumed = true
				continue
			}
		}
		if l, ok := parseLengthCV(c, fPct); ok && !sizeSet {
			if group >= 2 || (len(sizes) > 0 && !wasLen) {
				return nil, false
			}
			group, lenRun = 1, true
			first.i++
			sizes = append(sizes, l)
			consumed = true
			if len(sizes) > 2 {
				return nil, false
			}
			continue
		}
		if legacy && !consumed {
			// -webkit-radial-gradient(<position>, ...)
			pos, ok := parsePosition(first)
			if ok {
				g.pos = pos
				consumed = true
				continue
			}
		}
		if consumed {
			return nil, false
		}
		break
	}
	if len(sizes) > 0 {
		if sizeSet {
			return nil, false
		}
		g.extent = ExtentExplicit
		g.rx = sizes[0]
		if len(sizes) == 2 {
			if g.shape == RadialCircle {
				return nil, false
			}
			g.ry = sizes[1]
		} else {
			if g.shape == RadialEllipse && shapeSet {
				return nil, false
			}
			if sizes[0].Unit == UnitPercent {
				return nil, false
			}
			g.shape = RadialCircle
			g.ry = sizes[0]
		}
	}
	if consumed {
		parts = parts[1:]
		// legacy syntax allows "<shape> <size>" as a second argument
		if legacy && len(parts) > 0 {
			sc := newCur(trimWS(parts[0]))
			got := false
			for !sc.done() {
				if k, ok := sc.keyword("circle", "ellipse"); ok {
					if k == "circle" {
						g.shape = RadialCircle
					}
					got = true
					continue
				}
				if k, ok := sc.keyword("closest-side", "closest-corner", "farthest-side", "farthest-corner", "contain", "cover"); ok {
					g.extent = map[string]RadialExtent{"closest-side": ExtentClosestSide, "closest-corner": ExtentClosestCorner,
						"farthest-side": ExtentFarthestSide, "farthest-corner": ExtentFarthestCorner,
						"contain": ExtentClosestSide, "cover": ExtentFarthestCorner}[k]
					got = true
					continue
				}
				got = false
				break
			}
			if got {
				parts = parts[1:]
			}
		}
	}
	stops, ok := parseColorStops(parts, false)
	if !ok {
		return nil, false
	}
	g.stops = stops
	return g, true
}

func parseConicGradient(v []ComponentValue, repeating bool) (*specImage, bool) {
	parts := splitCommas(v)
	g := &specImage{kind: 3, repeating: repeating}
	g.pos = specPosition{x: Pct(50), y: Pct(50)}
	first := newCur(trimWS(parts[0]))
	consumed := false
	// [[from <angle>]? [at <position>]?] || <color-interpolation-method>;
	// group: 0 not started, 1 from seen, 2 position seen, 3 closed by "in".
	group, hasInterp := 0, false
	for !first.done() {
		if _, ok := first.keyword("from"); ok {
			if group >= 1 {
				return nil, false
			}
			group = 1
			a, ok := parseAngleCV(first.next(), true)
			if !ok {
				return nil, false
			}
			g.from = a
			consumed = true
			continue
		}
		if _, ok := first.keyword("at"); ok {
			if group >= 2 {
				return nil, false
			}
			group = 2
			pos, ok := parseGradientPosition(first)
			if !ok {
				return nil, false
			}
			g.pos = pos
			consumed = true
			continue
		}
		if c := first.peek(); c.Type == IdentToken && strings.EqualFold(c.Value, "in") {
			if hasInterp {
				return nil, false
			}
			if _, ok := parseInterpolation(first, g); !ok {
				return nil, false
			}
			hasInterp = true
			if group > 0 {
				group = 3
			}
			consumed = true
			continue
		}
		if consumed {
			return nil, false
		}
		break
	}
	if consumed {
		parts = parts[1:]
	}
	stops, ok := parseColorStops(parts, true)
	if !ok {
		return nil, false
	}
	g.stops = stops
	return g, true
}

// ---------------------------------------------------------------------------
// <position>

type specPosition struct{ x, y Length }

func (s specPosition) compute(cx *computeCtx) Position2D {
	return Position2D{X: cx.length(s.x), Y: cx.length(s.y)}
}

// edgeOffset returns calc(100% - l) for right/bottom edges.
func edgeOffset(l Length, fromEnd bool) Length {
	if !fromEnd {
		return l
	}
	if l.Unit == UnitPercent {
		return Pct(100 - l.Value)
	}
	n := &CalcNode{Op: CalcSum, Args: []*CalcNode{
		{Op: CalcValue, Value: 100, Unit: UnitPercent},
		{Op: CalcNegate, Args: []*CalcNode{lengthToCalc(l)}},
	}}
	return Length{Unit: UnitCalc, Calc: n}
}

func lengthToCalc(l Length) *CalcNode {
	if l.Unit == UnitCalc {
		return l.Calc
	}
	return &CalcNode{Op: CalcValue, Value: l.Value, Unit: l.Unit}
}

// parsePosition parses a <position> (1-4 value syntax).
func parsePosition(p *vcur) (specPosition, bool) {
	return parsePositionOpt(p, true)
}

func parsePositionOpt(p *vcur, allowFour bool) (specPosition, bool) {
	type item struct {
		kw  string
		l   Length
		isL bool
	}
	var items []item
	save := p.i
	for len(items) < 4 {
		c := p.peek()
		if c == nil {
			break
		}
		if c.Type == IdentToken {
			k := asciiLower(c.Value)
			if k == "left" || k == "right" || k == "top" || k == "bottom" || k == "center" {
				p.i++
				items = append(items, item{kw: k})
				continue
			}
			break
		}
		if l, ok := parseLengthCV(c, fNeg|fPct); ok {
			p.i++
			items = append(items, item{l: l, isL: true})
			continue
		}
		break
	}
	isX := func(k string) bool { return k == "left" || k == "right" }
	isY := func(k string) bool { return k == "top" || k == "bottom" }
	kwPct := func(k string) Length {
		switch k {
		case "left", "top":
			return Pct(0)
		case "right", "bottom":
			return Pct(100)
		}
		return Pct(50)
	}
	fail := func() (specPosition, bool) { p.i = save; return specPosition{}, false }
	switch len(items) {
	case 1:
		it := items[0]
		if it.isL {
			return specPosition{it.l, Pct(50)}, true
		}
		if isY(it.kw) {
			return specPosition{Pct(50), kwPct(it.kw)}, true
		}
		return specPosition{kwPct(it.kw), Pct(50)}, true
	case 2:
		a, b := items[0], items[1]
		// keyword pairs may be swapped (top left)
		if !a.isL && !b.isL {
			if isY(a.kw) || isX(b.kw) {
				a, b = b, a
			}
			if isY(a.kw) || isX(b.kw) {
				return fail()
			}
			return specPosition{kwPct(a.kw), kwPct(b.kw)}, true
		}
		var x, y Length
		if a.isL {
			x = a.l
		} else {
			if isY(a.kw) {
				return fail()
			}
			x = kwPct(a.kw)
		}
		if b.isL {
			y = b.l
		} else {
			if isX(b.kw) {
				return fail()
			}
			y = kwPct(b.kw)
		}
		return specPosition{x, y}, true
	case 3, 4:
		if !allowFour {
			// backtrack to a 2-value form
			p.i = save
			return parsePositionN(p, 2)
		}
		// keyword offset forms: [left|right] len? [top|bottom] len?
		var x, y *Length
		i := 0
		for i < len(items) {
			it := items[i]
			if it.isL {
				return fail()
			}
			var off *Length
			if i+1 < len(items) && items[i+1].isL {
				l := items[i+1].l
				off = &l
			}
			var val Length
			switch {
			case it.kw == "center":
				if off != nil {
					return fail()
				}
				val = Pct(50)
			case off != nil:
				val = edgeOffset(*off, it.kw == "right" || it.kw == "bottom")
			default:
				val = kwPct(it.kw)
			}
			switch {
			case isX(it.kw):
				if x != nil {
					return fail()
				}
				x = &val
			case isY(it.kw):
				if y != nil {
					return fail()
				}
				y = &val
			default: // center
				if x == nil && !(i+2 < len(items) && isX(items[i+1].kw)) {
					x = &val
				} else if y == nil {
					y = &val
				} else {
					x = &val
				}
			}
			i++
			if off != nil {
				i++
			}
		}
		if len(items) == 3 && (items[0].isL || (!items[1].isL && !items[2].isL)) {
			return fail()
		}
		if x == nil {
			v := Pct(50)
			x = &v
		}
		if y == nil {
			v := Pct(50)
			y = &v
		}
		return specPosition{*x, *y}, true
	}
	return fail()
}

func parsePositionN(p *vcur, n int) (specPosition, bool) {
	sub := &vcur{base: p.base}
	start := p.i
	cnt := 0
	for cnt < n {
		if p.peek() == nil {
			break
		}
		p.next()
		cnt++
	}
	sub.v = p.v[start:p.i]
	pos, ok := parsePositionOpt(sub, false)
	if !ok || !sub.done() {
		p.i = start
		return specPosition{}, false
	}
	return pos, true
}
