package webapi_test

import "testing"

const svgTFDoc = `<svg id=s width=100 height=100>` +
	`<defs><linearGradient id=lg><stop offset=0 stop-color=red /></linearGradient></defs>` +
	`<g id=g transform="translate(10, 20) rotate(45 1 2)"><rect id=r width=10 height=10 /></g>` +
	`</svg>`

const tfCatch = `(function(f){try{f();return 'none'}catch(e){return e.name}})`

func TestSVGTransformList(t *testing.T) {
	e := newEnv(t, svgTFDoc)
	check(t, e,
		`var s = document.getElementById('s'), g = document.getElementById('g'), r = document.getElementById('r');
		 var lg = document.getElementById('lg');
		 var bl = g.transform.baseVal;
		 [g.transform instanceof SVGAnimatedTransformList, bl instanceof SVGTransformList, g.transform === g.transform,
		  bl === g.transform.baseVal, bl !== g.transform.animVal].join()`, "true,true,true,true,true",
		`[bl.numberOfItems, bl.length, bl.getItem(0).type, bl.getItem(1).type, bl.getItem(1).angle].join()`, "2,2,2,4,45",
		`[SVGTransform.SVG_TRANSFORM_UNKNOWN, SVGTransform.SVG_TRANSFORM_MATRIX, SVGTransform.SVG_TRANSFORM_SKEWY, bl.getItem(0).SVG_TRANSFORM_ROTATE].join()`, "0,1,6,4",
		`bl[0] === bl.getItem(0) && bl[1] === bl.getItem(1) && bl[2] === undefined`, "true",
		`[...bl].length + ',' + bl.getItem(0).matrix.e + ',' + bl.getItem(0).matrix.f`, "2,10,20",
		tfCatch+`(() => new SVGTransform())`, "TypeError",
		tfCatch+`(() => bl.getItem(2))`, "IndexSizeError",

		// createSVGTransform + setters, MotionMark Suits style.
		`var t = s.createSVGTransform(); [t instanceof SVGTransform, t.type, t.matrix.a, t.matrix.e, t.angle].join()`, "true,1,1,0,0",
		`t.setRotate(90, 0, 0); [t.type, t.angle, Math.round(t.matrix.b), Math.round(t.matrix.c)].join()`, "4,90,1,-1",
		`lg.gradientTransform.baseVal.initialize(t) === t`, "true",
		`lg.getAttribute('gradientTransform')`, "rotate(90)",
		`t.setTranslate(0.1, 5); lg.getAttribute('gradientTransform')`, "translate(0.1 5)",
		`t.setScale(2, 3); lg.getAttribute('gradientTransform')`, "scale(2 3)",
		`t.setRotate(30, 10, 20); lg.getAttribute('gradientTransform')`, "rotate(30 10 20)",
		`t.setSkewX(10); lg.getAttribute('gradientTransform')`, "skewX(10)",
		`t.setSkewY(-5); lg.getAttribute('gradientTransform')`, "skewY(-5)",
		`t.setMatrix({a: 1, b: 0, c: 0, d: 1, e: 7, f: 8}); [t.type, lg.getAttribute('gradientTransform')].join()`, "1,matrix(1 0 0 1 7 8)",
		`t.setTranslate(1e7, 0); lg.getAttribute('gradientTransform')`, "translate(1.00000e+7 0)",
		tfCatch+`(() => t.setTranslate(NaN, 0))`, "TypeError",
		tfCatch+`(() => t.setRotate(1, 2))`, "TypeError",

		// Live matrix: writes turn the item into a matrix transform.
		`t.setTranslate(1, 2); t.matrix.a = 3; [t.type, lg.getAttribute('gradientTransform')].join()`, "1,matrix(3 0 0 1 1 2)",
		`t.matrix === t.matrix && t.matrix instanceof DOMMatrix`, "true",
		`t.matrix.translateSelf(1, 1); lg.getAttribute('gradientTransform')`, "matrix(3 0 0 1 4 3)",

		// setAttribute re-parses the list; old items are detached.
		`lg.setAttribute('gradientTransform', 'scale(2) translate(1,2)'); var gl = lg.gradientTransform.baseVal; [gl.numberOfItems, gl.getItem(0).type, gl.getItem(0).matrix.d].join()`, "2,3,2",
		`t.setScale(5, 5); lg.getAttribute('gradientTransform')`, "scale(2) translate(1,2)",
		`gl.getItem(0) !== t`, "true",

		// Insertion of items that are already in a list copies them.
		`var it = gl.getItem(0); var ap = bl.appendItem(it); [ap !== it, bl.numberOfItems, g.getAttribute('transform')].join()`, "true,3,translate(10 20) rotate(45 1 2) scale(2 2)",
		`ap.setScale(4, 4); [it.matrix.a, lg.getAttribute('gradientTransform')].join()`, "2,scale(2) translate(1,2)",
		`var free = s.createSVGTransform(); free.setTranslate(5, 6); bl.insertItemBefore(free, 0) === free`, "true",
		`g.getAttribute('transform')`, "translate(5 6) translate(10 20) rotate(45 1 2) scale(4 4)",
		`var x = s.createSVGTransform(); x.setSkewX(1); bl.insertItemBefore(x, 100); bl.numberOfItems + ',' + bl.getItem(4).type`, "5,5",
		`var rm = bl.removeItem(4); [rm === x, bl.numberOfItems, rm.type].join()`, "true,4,5",
		`rm.setSkewX(2); g.getAttribute('transform')`, "translate(5 6) translate(10 20) rotate(45 1 2) scale(4 4)",
		`var rp = s.createSVGTransform(); rp.setScale(1, 2); bl.replaceItem(rp, 3) === rp && bl.getItem(3) === rp`, "true",
		tfCatch+`(() => bl.replaceItem(rp, 9))`, "IndexSizeError",
		tfCatch+`(() => bl.removeItem(9))`, "IndexSizeError",
		tfCatch+`(() => bl.appendItem({}))`, "TypeError",
		tfCatch+`(() => bl.appendItem())`, "TypeError",

		// Indexed setter = replaceItem.
		`var ix = s.createSVGTransform(); ix.setTranslate(3, 3); bl[0] = ix; bl.getItem(0) === ix`, "true",
		tfCatch+`(() => { 'use strict'; bl[0] = 5 })`, "TypeError",

		// consolidate.
		`bl.initialize(s.createSVGTransformFromMatrix(s.createSVGMatrix().translate(3, 4))); bl.numberOfItems + ',' + g.getAttribute('transform')`, "1,matrix(1 0 0 1 3 4)",
		`var sc = s.createSVGTransform(); sc.setScale(2, 2); bl.appendItem(sc); var cs = bl.consolidate(); [cs.type, bl.numberOfItems, g.getAttribute('transform')].join()`, "1,1,matrix(2 0 0 2 3 4)",
		`bl.clear(); [bl.numberOfItems, g.getAttribute('transform'), bl.consolidate()].join()`, "0,,",
		`bl.createSVGTransformFromMatrix({e: 9}).matrix.e`, "9",

		// Parse errors give an empty list; removal too.
		`g.setAttribute('transform', 'translate(1,)'); bl.numberOfItems`, "0",
		`g.setAttribute('transform', 'translate(1) ,'); bl.numberOfItems`, "0",
		`g.setAttribute('transform', 'matrix(1 0 0 1 2)'); bl.numberOfItems`, "0",
		`g.setAttribute('transform', 'translate(1)scale(2,3),rotate(-1e1)'); [bl.numberOfItems, bl.getItem(0).matrix.f, bl.getItem(1).matrix.d, bl.getItem(2).angle].join()`, "3,0,3,-10",
		`g.removeAttribute('transform'); bl.numberOfItems`, "0",

		// animVal is read-only.
		`g.setAttribute('transform', 'scale(2)'); var av = g.transform.animVal; av.numberOfItems + ',' + av.getItem(0).type`, "1,3",
		tfCatch+`(() => av.clear())`, "NoModificationAllowedError",
		tfCatch+`(() => av.appendItem(s.createSVGTransform()))`, "NoModificationAllowedError",
		tfCatch+`(() => av.getItem(0).setScale(1, 1))`, "NoModificationAllowedError",
		tfCatch+`(() => { av.getItem(0).matrix.a = 5 })`, "NoModificationAllowedError",
		`g.getAttribute('transform')`, "scale(2)",

		`[s.createSVGNumber().value, s.createSVGRect().width, s.createSVGPoint().x, s.createSVGMatrix().d].join()`, "0,0,0,1",
		`var len = s.createSVGLength(); len.newValueSpecifiedUnits(SVGLength.SVG_LENGTHTYPE_IN, 1); [len.value, len.valueAsString, len.unitType].join()`, "96,1in,8",
		`len.convertToSpecifiedUnits(SVGLength.SVG_LENGTHTYPE_PX); len.valueAsString`, "96px",
		`len.valueAsString = '2.5em'; [len.value, len.unitType].join()`, "40,3",
		tfCatch+`(() => { len.valueAsString = 'abc' })`, "SyntaxError",
		`typeof s.createSVGMatrix().scaleNonUniform + typeof s.createSVGMatrix().rotateFromVector`, "functionfunction",
	)
	noErrors(t, e)
}

func TestSVGTransformListHostile(t *testing.T) {
	e := newEnv(t, svgTFDoc)
	check(t, e,
		`var s = document.getElementById('s'), g = document.getElementById('g'), bl = g.transform.baseVal;
		 g.setAttribute('transform', 'scale(1) '.repeat(10001)); bl.numberOfItems`, "0",
		`g.setAttribute('transform', 'scale(1) '.repeat(5000)); bl.numberOfItems`, "5000",
		tfCatch+`(() => bl.appendItem(s.createSVGTransform()))`, "QuotaExceededError",
		`g.setAttribute('transform', 'rotate(1e999) translate(1e308,1e308)'); bl.numberOfItems`, "0",
		`g.setAttribute('transform', 'translate(1e308,1e308) scale(1e308)'); bl.consolidate().type`, "1",
		`typeof g.getAttribute('transform')`, "string",
	)
}
