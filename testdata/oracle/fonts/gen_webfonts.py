#!/usr/bin/env python3
"""Generates the small web fonts used by the font oracle cases and the
engine/webapi web font tests.

Run at development time only (tests never run Python):

    python3 testdata/oracle/fonts/gen_webfonts.py testdata/oracle/fonts

Requires fontTools (tested with 4.57) and brotli (for the .woff2 copy).
Units per em 1000; hhea, OS/2 typo (USE_TYPO_METRICS) and win metrics all
say ascent 800, descent 200, line gap 0, so every engine agrees on them.

wfbox.ttf  "WF Box"   space 250, every other printable ASCII glyph is a
                      600-unit box (100,0)-(500,700). Full name
                      "WF Box Regular", PostScript "WFBox-Regular".
wfbox.woff2           the same font as WOFF2.
wfwide.ttf "WF Wide"  printable ASCII, advance 900 (space 900 too).
wfnarrow.ttf "WF Narrow" printable ASCII, advance 300 (space 300 too).
wficons.ttf "WF Icons" Material-Symbols-like ligature icon font: a-z are
                      thin 300-unit bars, space 250; GSUB liga turns the
                      words "home", "star" and "menu" into 1000-unit icon
                      glyphs (a square, a triangle, three bars). U+E88A
                      maps to "home" too.
"""
import os
import sys

from fontTools.fontBuilder import FontBuilder
from fontTools.pens.ttGlyphPen import TTGlyphPen
from fontTools.feaLib.builder import addOpenTypeFeaturesFromString


def poly(*contours):
    pen = TTGlyphPen(None)
    for pts in contours:
        pen.moveTo(pts[0])
        for p in pts[1:]:
            pen.lineTo(p)
        pen.closePath()
    return pen.glyph()


def rect(x0, y0, x1, y1):
    return poly([(x0, y0), (x0, y1), (x1, y1), (x1, y0)])


def empty():
    return TTGlyphPen(None).glyph()


ASCII = [chr(c) for c in range(0x21, 0x7F)]


def gname(ch):
    return "u%04X" % ord(ch)


def build(path, family, glyphs, advances, cmap, fea=None, woff2=None):
    order = [".notdef"] + [n for n in glyphs if n != ".notdef"]
    fb = FontBuilder(1000, isTTF=True)
    fb.setupGlyphOrder(order)
    fb.setupCharacterMap(cmap)
    g = {".notdef": rect(50, 0, 450, 700)}
    g.update(glyphs)
    fb.setupGlyf(g)
    adv = {".notdef": 500}
    adv.update(advances)
    metrics = {}
    for n in order:
        gl = g[n]
        lsb = gl.xMin if hasattr(gl, "xMin") and gl.numberOfContours else 0
        metrics[n] = (adv[n], lsb)
    fb.setupHorizontalMetrics(metrics)
    fb.setupHorizontalHeader(ascent=800, descent=-200, lineGap=0)
    ps = family.replace(" ", "") + "-Regular"
    fb.setupNameTable({"familyName": family, "styleName": "Regular",
                       "fullName": family + " Regular", "psName": ps,
                       "uniqueFontIdentifier": ps})
    fb.setupOS2(sTypoAscender=800, sTypoDescender=-200, sTypoLineGap=0,
                usWinAscent=800, usWinDescent=200, sxHeight=500, sCapHeight=700,
                fsSelection=0x40 | 0x80, achVendID="TEST", version=4)
    fb.setupPost()
    if fea:
        addOpenTypeFeaturesFromString(fb.font, fea)
    fb.font.save(path)
    if woff2:
        fb.font.flavor = "woff2"
        fb.font.save(woff2)


def uniform(path, family, advance, space, box):
    glyphs, adv, cmap = {}, {}, {}
    glyphs["space"] = empty()
    adv["space"] = space
    cmap[0x20] = "space"
    for ch in ASCII:
        n = gname(ch)
        glyphs[n] = rect(*box)
        adv[n] = advance
        cmap[ord(ch)] = n
    return glyphs, adv, cmap


def main(out):
    g, a, c = uniform(None, "WF Box", 600, 250, (100, 0, 500, 700))
    build(os.path.join(out, "wfbox.ttf"), "WF Box", g, a, c, woff2=os.path.join(out, "wfbox.woff2"))
    g, a, c = uniform(None, "WF Wide", 900, 900, (100, 0, 800, 700))
    build(os.path.join(out, "wfwide.ttf"), "WF Wide", g, a, c)
    g, a, c = uniform(None, "WF Narrow", 300, 300, (50, 0, 250, 700))
    build(os.path.join(out, "wfnarrow.ttf"), "WF Narrow", g, a, c)

    glyphs, adv, cmap = {"space": empty()}, {"space": 250}, {0x20: "space"}
    for ch in "abcdefghijklmnopqrstuvwxyz":
        glyphs[ch] = rect(100, 0, 200, 500)
        adv[ch] = 300
        cmap[ord(ch)] = ch
    glyphs["home"] = rect(100, 0, 900, 800)
    glyphs["star"] = poly([(100, 0), (500, 800), (900, 0)])
    glyphs["menu"] = poly([(100, 0), (100, 150), (900, 150), (900, 0)],
                          [(100, 325), (100, 475), (900, 475), (900, 325)],
                          [(100, 650), (100, 800), (900, 800), (900, 650)])
    for n in ("home", "star", "menu"):
        adv[n] = 1000
    cmap[0xE88A] = "home"
    fea = """
languagesystem DFLT dflt;
languagesystem latn dflt;
feature liga {
    sub h o m e by home;
    sub s t a r by star;
    sub m e n u by menu;
} liga;
"""
    build(os.path.join(out, "wficons.ttf"), "WF Icons", glyphs, adv, cmap, fea=fea)


if __name__ == "__main__":
    main(sys.argv[1] if len(sys.argv) > 1 else os.path.dirname(os.path.abspath(__file__)))
