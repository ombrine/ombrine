package sfnt

// Head holds the fields of the head table.
type Head struct {
	Flags            uint16
	UnitsPerEm       uint16
	XMin, YMin       int16
	XMax, YMax       int16
	MacStyle         uint16
	LowestRecPPEM    uint16
	IndexToLocFormat int16
	FontRevision     uint32
}

func parseHead(t view) (Head, error) {
	// version(4) fontRevision(4) checkSumAdjustment(4) magic(4) flags(2)
	// unitsPerEm(2) created(8) modified(8) xMin yMin xMax yMax(8)
	// macStyle(2) lowestRecPPEM(2) fontDirectionHint(2)
	// indexToLocFormat(2) glyphDataFormat(2) = 54 bytes
	if len(t) < 54 {
		return Head{}, ErrFormat
	}
	h := Head{
		FontRevision:     t.u32(4),
		Flags:            t.u16(16),
		UnitsPerEm:       t.u16(18),
		XMin:             t.i16(36),
		YMin:             t.i16(38),
		XMax:             t.i16(40),
		YMax:             t.i16(42),
		MacStyle:         t.u16(44),
		LowestRecPPEM:    t.u16(46),
		IndexToLocFormat: t.i16(50),
	}
	if h.UnitsPerEm < 16 || h.UnitsPerEm > 16384 {
		return Head{}, ErrFormat
	}
	if h.IndexToLocFormat != 0 && h.IndexToLocFormat != 1 {
		return Head{}, ErrFormat
	}
	return h, nil
}

// HHea holds the fields shared by the hhea and vhea tables (for vhea,
// Ascender/Descender are vertTypoAscender/Descender and AdvanceMax is
// advanceHeightMax).
type HHea struct {
	Ascender, Descender, LineGap int16
	AdvanceMax                   uint16
	MinSideBearing1              int16 // minLeftSideBearing / minTopSideBearing
	MinSideBearing2              int16 // minRightSideBearing / minBottomSideBearing
	MaxExtent                    int16
	CaretSlopeRise               int16
	CaretSlopeRun                int16
	CaretOffset                  int16
	NumMetrics                   uint16 // numberOfHMetrics / numOfLongVerMetrics
}

func parseHHea(t view) (HHea, error) {
	if len(t) < 36 {
		return HHea{}, ErrFormat
	}
	return HHea{
		Ascender:        t.i16(4),
		Descender:       t.i16(6),
		LineGap:         t.i16(8),
		AdvanceMax:      t.u16(10),
		MinSideBearing1: t.i16(12),
		MinSideBearing2: t.i16(14),
		MaxExtent:       t.i16(16),
		CaretSlopeRise:  t.i16(18),
		CaretSlopeRun:   t.i16(20),
		CaretOffset:     t.i16(22),
		NumMetrics:      t.u16(34),
	}, nil
}

// Maxp holds the fields of the maxp table used here.
type Maxp struct {
	Version   uint32
	NumGlyphs uint16
}

func parseMaxp(t view) (Maxp, error) {
	if len(t) < 6 {
		return Maxp{}, ErrFormat
	}
	m := Maxp{Version: t.u32(0), NumGlyphs: t.u16(4)}
	if m.NumGlyphs == 0 {
		return Maxp{}, ErrFormat
	}
	return m, nil
}

// OS2 holds the fields of the OS/2 table. Fields beyond the table's
// version/length are zero.
type OS2 struct {
	Version                     uint16
	XAvgCharWidth               int16
	WeightClass, WidthClass     uint16
	FsType                      uint16
	SubscriptXSize              int16
	SubscriptYSize              int16
	SubscriptXOffset            int16
	SubscriptYOffset            int16
	SuperscriptXSize            int16
	SuperscriptYSize            int16
	SuperscriptXOffset          int16
	SuperscriptYOffset          int16
	StrikeoutSize               int16
	StrikeoutPosition           int16
	FamilyClass                 int16
	Panose                      [10]byte
	UnicodeRange                [4]uint32
	VendorID                    [4]byte
	FsSelection                 uint16
	FirstCharIndex              uint16
	LastCharIndex               uint16
	TypoAscender, TypoDescender int16
	TypoLineGap                 int16
	WinAscent, WinDescent       uint16
	HasTypo                     bool // the table is long enough for the typo/win metrics (78 bytes)
	CodePageRange               [2]uint32
	XHeight, CapHeight          int16 // version >= 2
	DefaultChar, BreakChar      uint16
	MaxContext                  uint16
	LowerOpticalPointSize       uint16 // version >= 5
	UpperOpticalPointSize       uint16
}

// fsSelection bits.
const (
	FsItalic        = 1 << 0
	FsBold          = 1 << 5
	FsRegular       = 1 << 6
	FsUseTypoMetric = 1 << 7
	FsOblique       = 1 << 9
)

func parseOS2(t view) *OS2 {
	if len(t) < 68 {
		return nil
	}
	o := &OS2{
		Version:            t.u16(0),
		XAvgCharWidth:      t.i16(2),
		WeightClass:        t.u16(4),
		WidthClass:         t.u16(6),
		FsType:             t.u16(8),
		SubscriptXSize:     t.i16(10),
		SubscriptYSize:     t.i16(12),
		SubscriptXOffset:   t.i16(14),
		SubscriptYOffset:   t.i16(16),
		SuperscriptXSize:   t.i16(18),
		SuperscriptYSize:   t.i16(20),
		SuperscriptXOffset: t.i16(22),
		SuperscriptYOffset: t.i16(24),
		StrikeoutSize:      t.i16(26),
		StrikeoutPosition:  t.i16(28),
		FamilyClass:        t.i16(30),
		FsSelection:        t.u16(62),
		FirstCharIndex:     t.u16(64),
		LastCharIndex:      t.u16(66),
	}
	copy(o.Panose[:], t[32:42])
	for i := range o.UnicodeRange {
		o.UnicodeRange[i] = t.u32(42 + 4*i)
	}
	copy(o.VendorID[:], t[58:62])
	if len(t) >= 78 {
		o.HasTypo = true
		o.TypoAscender = t.i16(68)
		o.TypoDescender = t.i16(70)
		o.TypoLineGap = t.i16(72)
		o.WinAscent = t.u16(74)
		o.WinDescent = t.u16(76)
	}
	if o.Version >= 1 && len(t) >= 86 {
		o.CodePageRange = [2]uint32{t.u32(78), t.u32(82)}
	}
	if o.Version >= 2 && len(t) >= 96 {
		o.XHeight = t.i16(86)
		o.CapHeight = t.i16(88)
		o.DefaultChar = t.u16(90)
		o.BreakChar = t.u16(92)
		o.MaxContext = t.u16(94)
	}
	if o.Version >= 5 && len(t) >= 100 {
		o.LowerOpticalPointSize = t.u16(96)
		o.UpperOpticalPointSize = t.u16(98)
	}
	return o
}

// Post holds the header of the post table and, for formats 1 and 2, the
// glyph names.
type Post struct {
	Version            uint32
	ItalicAngle        float64 // degrees, counter-clockwise
	UnderlinePosition  int16
	UnderlineThickness int16
	IsFixedPitch       bool

	numGlyphs int  // format 2: glyph count of the name index
	names     view // format 2: glyphNameIndex + Pascal strings
}

func parsePost(t view) *Post {
	if len(t) < 32 {
		return nil
	}
	p := &Post{
		Version:            t.u32(0),
		ItalicAngle:        float64(int32(t.u32(4))) / 65536,
		UnderlinePosition:  t.i16(8),
		UnderlineThickness: t.i16(10),
		IsFixedPitch:       t.u32(12) != 0,
	}
	if p.Version == 0x00020000 && len(t) >= 34 {
		p.numGlyphs = int(t.u16(32))
		p.names, _ = t.tail(34)
	}
	return p
}
