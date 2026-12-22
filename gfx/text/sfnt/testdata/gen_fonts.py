#!/usr/bin/env python3
"""Generates the small test fonts of gfx/text/sfnt and their fontTools
reference outlines (*.ftdump, read by sfnt's TestTestdataOracle).

Run from this directory with fontTools installed:  python3 gen_fonts.py
Optional inputs (system fonts) are skipped when missing.
"""
import os
from fontTools.fontBuilder import FontBuilder
from fontTools.pens.ttGlyphPen import TTGlyphPen
from fontTools.pens.t2CharStringPen import T2CharStringPen
from fontTools.misc.psCharStrings import T2CharString
from fontTools.ttLib import TTFont, newTable
from fontTools.ttLib.tables._g_l_y_f import Glyph, GlyphComponent
from fontTools.ttLib.tables import _c_m_a_p, _k_e_r_n
from fontTools.pens.recordingPen import DecomposingRecordingPen


def rect(x0, y0, x1, y1):
    p = TTGlyphPen(None)
    p.moveTo((x0, y0)); p.lineTo((x1, y0)); p.lineTo((x1, y1)); p.lineTo((x0, y1)); p.closePath()
    return p.glyph()


def blob():
    # quadratic contour with consecutive off-curve points (odd sums)
    p = TTGlyphPen(None)
    p.moveTo((101, 0))
    p.qCurveTo((301, 1), (403, 205), (400, 400))
    p.qCurveTo((301, 603), (99, 597), (0, 401))
    p.closePath()
    # an all-off-curve contour
    p.qCurveTo((500, 100), (700, 101), (701, 303), (499, 299), None)
    p.closePath()
    return p.glyph()


def comp(name, x=0, y=0, flags=0, transform=None, pts=None):
    c = GlyphComponent()
    c.glyphName = name
    c.flags = flags
    if pts:
        c.firstPt, c.secondPt = pts
    else:
        c.x, c.y = x, y
    if transform:
        c.transform = transform
    return c


def composite(*comps):
    g = Glyph()
    g.numberOfContours = -1
    g.components = list(comps)
    return g


def gen_ttfeatures():
    order = [".notdef", "A", "B", "blob", "Aring", "scaled", "xyscaled", "twobytwo", "scaledoff",
             "pointmatch", "nested1", "nested2", "nested3", "space", "uni4E00"]
    fb = FontBuilder(1000, isTTF=True)
    fb.setupGlyphOrder(order)
    cmap = {ord("A"): "A", ord("B"): "B", ord("o"): "blob", 0xC5: "Aring", ord("s"): "scaled",
            ord("x"): "xyscaled", ord("t"): "twobytwo", ord("f"): "scaledoff", ord("p"): "pointmatch",
            ord("n"): "nested3", ord(" "): "space", 0x4E00: "uni4E00", 0x1F600: "B"}
    fb.setupCharacterMap(cmap)
    ring = rect(200, 700, 300, 800)
    glyphs = {
        ".notdef": rect(50, 0, 450, 700),
        "A": rect(0, 0, 500, 700),
        "B": rect(10, 0, 490, 650),
        "blob": blob(),
        "Aring": composite(comp("A"), comp("A", 125, 700, transform=[[0.25, 0], [0, 0.25]])),
        "scaled": composite(comp("blob", 13, 17, transform=[[0.75, 0], [0, 0.75]])),
        "xyscaled": composite(comp("blob", -5, 9, transform=[[0.5, 0], [0, 1.25]])),
        "twobytwo": composite(comp("blob", 3, 4, transform=[[0.8, 0.3], [-0.2, 0.9]])),
        "scaledoff": composite(comp("blob", 100, 50, flags=0x0800, transform=[[0.5, 0], [0, 0.5]])),
        # point 2 of B meets point 0 of the second A
        "pointmatch": composite(comp("B"), comp("A", pts=(2, 0))),
        "nested1": composite(comp("blob", 7, 0)),
        "nested2": composite(comp("nested1", 0, 11, transform=[[0.5, 0], [0, 0.5]]), comp("A", 600, 0)),
        "nested3": composite(comp("nested2", 1, 1), comp("scaled", 900, 0)),
        "space": Glyph(),
        "uni4E00": rect(0, 300, 1000, 380),
    }
    del ring
    fb.setupGlyf(glyphs)
    fb.setupHorizontalMetrics({n: (500 + 7 * i, 10) for i, n in enumerate(order)})
    fb.setupHorizontalHeader(ascent=800, descent=-200)
    fb.setupNameTable({"familyName": "Test Features", "styleName": "Regular"})
    fb.setupOS2(sTypoAscender=780, usWinAscent=800, usWinDescent=200, sxHeight=480, sCapHeight=700)
    fb.setupPost(keepGlyphNames=True)
    font = fb.font
    # localized family name
    font["name"].setName("Testschrift", 1, 3, 1, 0x407)
    # vertical metrics
    fb.setupVerticalMetrics({n: (1000, 100 + i) for i, n in enumerate(order)})
    fb.setupVerticalHeader(ascent=500, descent=-500)
    # extra cmap subtables: formats 0, 6, 13 and 14
    cm = font["cmap"]
    t0 = _c_m_a_p.CmapSubtable.newSubtable(0)
    t0.platformID, t0.platEncID, t0.language = 1, 0, 0
    t0.cmap = {0x41: "A", 0x81: "Aring"}  # 0x81 = Å in Mac Roman
    t6 = _c_m_a_p.CmapSubtable.newSubtable(6)
    t6.platformID, t6.platEncID, t6.language = 0, 1, 0
    t6.cmap = {0x41: "A", 0x42: "B", 0x45: "blob"}
    t14 = _c_m_a_p.CmapSubtable.newSubtable(14)
    t14.platformID, t14.platEncID, t14.language = 0, 5, 0
    t14.cmap = {}
    t14.uvsDict = {0xFE00: [(0x41, None), (0x42, "blob")], 0xE0100: [(0x4E00, "A")]}
    cm.tables.extend([t0, t6, t14])
    # legacy kern format 0
    kern = newTable("kern")
    kern.version = 0
    st = _k_e_r_n.KernTable_format_0()
    st.version, st.coverage, st.format = 0, 1, 0
    st.kernTable = {("A", "B"): -40, ("B", "A"): 25, ("A", "A"): 7}
    kern.kernTables = [st]
    font["kern"] = kern
    font.save("ttfeatures.ttf")


def gen_cff2var():
    order = [".notdef", "A", "B"]
    fb = FontBuilder(1000, isTTF=False)
    fb.setupGlyphOrder(order)
    fb.setupCharacterMap({ord("A"): "A", ord("B"): "B"})
    # rmoveto with a blended x, blended lines and a blended curve
    prog_a = [100, 50, -20, 1, "blend", 0, "rmoveto",
              400, 100, 60, 1, "blend", 0, "rlineto",
              0, 700, 0, 10, 20, 5, 2, "blend", "rlineto",
              -200, 0, 30, 0, 0, -8, 2, "blend", "rlineto"]
    prog_b = [10, 0, "rmoveto", 100, 0, 200, 100, 0, 300, "rrcurveto", -150, 25, "hlineto"]
    nd = [50, 0, "rmoveto", 400, 0, 700, -400, "hlineto"]
    cs = {n: T2CharString(program=p) for n, p in zip(order, [nd, prog_a, prog_b])}
    fb.setupCFF2(cs)
    fb.setupHorizontalMetrics({n: (500, 0) for n in order})
    fb.setupHorizontalHeader(ascent=800, descent=-200)
    fb.setupNameTable({"familyName": "Test CFF2", "styleName": "Regular"})
    fb.setupOS2()
    fb.setupPost()
    fb.setupFvar([("wght", 400, 400, 900, "Weight")], [])
    fb.setupCFF2Regions([{"wght": (0, 1.0, 1.0)}, {"wght": (0, 0.5, 1.0)}])
    fb.font.save("cff2var.otf")


def gen_seac():
    order = [".notdef", "A", "acute", "Aacute"]
    fb = FontBuilder(1000, isTTF=False)
    fb.setupGlyphOrder(order)
    fb.setupCharacterMap({ord("A"): "A", 0xB4: "acute", 0xC1: "Aacute"})
    progs = {
        ".notdef": [500, 0, 0, "rmoveto", 400, 700, -400, "hlineto", "endchar"],
        "A": [600, 0, 0, "rmoveto", 300, 700, 300, -700, "rlineto", -150, 300, "rmoveto", 0, 50.5, 100.25, 0, 0, -50, "rrcurveto", "endchar"],
        "acute": [300, 100, 600, "rmoveto", 100, 150, 50, -20, "rlineto", "endchar"],
        # seac: adx ady bchar(A=65) achar(acute=194)
        "Aacute": [600, 150, 120, 65, 194, "endchar"],
    }
    cs = {n: T2CharString(program=p) for n, p in progs.items()}
    fb.setupCFF("TestSeac", {"FullName": "Test Seac"}, cs, {})
    fb.setupHorizontalMetrics({n: (600, 0) for n in order})
    fb.setupHorizontalHeader(ascent=800, descent=-200)
    fb.setupNameTable({"familyName": "Test Seac", "styleName": "Regular"})
    fb.setupOS2()
    fb.setupPost()
    fb.font.save("seac.otf")


def gen_subsets():
    from fontTools import subset
    jobs = [
        ("/usr/share/fonts/opentype/noto/NotoSansCJK-Regular.ttc", 0, "cidcff.otf", "一二三永語あア한"),
        ("/usr/share/fonts/truetype/dejavu/DejaVuSans.ttf", None, "dejavusub.ttf", "AÅfiö→€"),
    ]
    for path, idx, out, text in jobs:
        if not os.path.exists(path):
            continue
        opts = subset.Options()
        opts.layout_features = []
        opts.notdef_outline = True
        opts.name_IDs = [1, 2, 4, 6]
        opts.hinting = False
        opts.desubroutinize = False
        f = TTFont(path, fontNumber=idx or 0, lazy=False)
        s = subset.Subsetter(opts)
        s.populate(text=text)
        s.subset(f)
        for t in ("GSUB", "GPOS", "GDEF", "BASE", "VORG", "kern", "DSIG"):
            if t in f:
                del f[t]
        f.save(out)


def dump(path, out, locations=(None,)):
    """Writes reference outlines in the format of ftoracle_test.go."""
    with open(out, "w") as w:
        for loc in locations:
            f = TTFont(path)
            order = f.getGlyphOrder()
            if "glyf" in f:
                glyf = f["glyf"]
                w.write("glyf\n")
                for gid, name in enumerate(order):
                    coords, ends, flags = glyf[name].getCoordinates(glyf)
                    w.write("g %d %d %d\n" % (gid, len(coords), len(ends)))
                    w.write(" ".join("%r %r %d" % (x, y, fl & 1) for (x, y), fl in zip(coords, flags)) + "\n")
                    w.write(" ".join(str(e) for e in ends) + "\n")
                continue
            if loc is None:
                gs = f.getGlyphSet()
                w.write("cff\n")
            else:
                gs = f.getGlyphSet(location=loc, normalized=True)
                w.write("cff %s\n" % " ".join("%r" % v for v in loc.values()))
            for gid, name in enumerate(order):
                pen = DecomposingRecordingPen(gs)
                gs[name].draw(pen)
                ops, start, cur = [], None, None
                for op, args in pen.value:
                    if op == "moveTo":
                        start = cur = args[0]; ops.append("M %r %r" % args[0])
                    elif op == "lineTo":
                        cur = args[0]; ops.append("L %r %r" % args[0])
                    elif op == "curveTo":
                        cur = args[-1]; ops.append("C " + " ".join("%r %r" % p for p in args))
                    elif op in ("closePath", "endPath"):
                        if cur is not None and cur != start:
                            ops.append("L %r %r" % start)
                        start = cur = None
                w.write("g %d %d\n" % (gid, len(ops)))
                w.write(";".join(ops) + "\n")


if __name__ == "__main__":
    gen_ttfeatures()
    gen_cff2var()
    gen_seac()
    gen_subsets()
    dump("ttfeatures.ttf", "ttfeatures.ftdump")
    dump("seac.otf", "seac.ftdump")
    dump("cff2var.otf", "cff2var.ftdump", locations=(None, {"wght": 0.5}, {"wght": 1.0}, {"wght": 0.25}))
    for f in ("cidcff.otf", "dejavusub.ttf"):
        if os.path.exists(f):
            dump(f, f.rsplit(".", 1)[0] + ".ftdump")
