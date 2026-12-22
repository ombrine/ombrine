//go:build linux

package oracle

import (
	"encoding/json"
	"fmt"
	"math"
	"regexp"
	"strconv"
	"strings"
)

// jsProbe is the wire form of a probe handed to the in-page runner.
type jsProbe struct {
	K      string    `json:"k"`
	Sel    string    `json:"sel,omitempty"`
	All    bool      `json:"all,omitempty"`
	Prop   string    `json:"prop,omitempty"`
	Pseudo string    `json:"pseudo,omitempty"`
	Pt     []float64 `json:"pt,omitempty"`
	Src    string    `json:"src,omitempty"`
}

func toJSProbe(p *Probe) jsProbe {
	switch p.Kind() {
	case "layout":
		return jsProbe{K: "layout", Sel: p.Layout, All: p.All}
	case "css":
		return jsProbe{K: "css", Sel: p.CSS, Prop: p.Prop, Pseudo: p.Pseudo}
	case "link":
		return jsProbe{K: "link", Pt: p.Link}
	case "hit":
		return jsProbe{K: "hit", Pt: p.Hit}
	case "js":
		return jsProbe{K: "js", Src: p.JS}
	}
	return jsProbe{K: p.Kind()}
}

// runnerJS evaluates probes in the page and returns a JSON string:
// [{"v": value} | {"e": "error"} | {"u": true} (undefined)]. It uses the
// JSON/String references the monitor saved, so a fixture that replaces
// JSON.stringify cannot corrupt the report.
const runnerJS = `(function(P){
var K=window.__oracleJSON||{stringify:JSON.stringify,String:String},J=K.stringify,S=K.String;
function desc(e){if(!e||e.nodeType!==1)return null;var s=S(e.localName||e.tagName).toLowerCase();
 var id=e.getAttribute('id');if(id)s+='#'+id;var c=e.getAttribute('class');
 if(c){c=c.split(/[ \t\n\f\r]+/).filter(function(x){return x;});if(c.length)s+='.'+c.join('.');}return s;}
function rect(e){if(!e.getClientRects().length)return null;var r=e.getBoundingClientRect();
 return [r.left+window.scrollX,r.top+window.scrollY,r.width,r.height];}
function isLink(e){if(!e||e.nodeType!==1)return false;var n=S(e.localName).toLowerCase();
 if(e.namespaceURI==='http://www.w3.org/1999/xhtml')return (n==='a'||n==='area')&&e.hasAttribute('href');
 if(e.namespaceURI==='http://www.w3.org/2000/svg')return n==='a'&&(e.hasAttribute('href')||e.hasAttributeNS('http://www.w3.org/1999/xlink','href'));return false;}
var out=[];
for(var i=0;i<P.length;i++){var p=P[i];try{var v;
 if(p.k==='layout'){if(p.all){v=[];var l=document.querySelectorAll(p.sel);for(var j=0;j<l.length;j++)v.push(rect(l[j]));}
  else{var e=document.querySelector(p.sel);if(!e)throw new Error('no element matches '+p.sel);v=rect(e);}}
 else if(p.k==='css'){var e=document.querySelector(p.sel);if(!e)throw new Error('no element matches '+p.sel);
  v=(p.pseudo?getComputedStyle(e,p.pseudo):getComputedStyle(e)).getPropertyValue(p.prop);}
 else if(p.k==='hit'){v=desc(document.elementFromPoint(p.pt[0],p.pt[1]));}
 else if(p.k==='link'){var e=document.elementFromPoint(p.pt[0],p.pt[1]);while(e&&!isLink(e))e=e.parentElement||(e.parentNode&&e.parentNode.nodeType===1?e.parentNode:null);
  v=e?(e.getAttribute('href')!==null?e.getAttribute('href'):e.getAttributeNS('http://www.w3.org/1999/xlink','href')):null;}
 else if(p.k==='js'){v=(0,eval)('('+p.src+'\n)');}
 else throw new Error('unknown probe kind '+p.k);
 if(v===undefined)out.push({u:true});else{var s=J(v);out.push(s===undefined?{u:true}:{v:v});}
}catch(err){out.push({e:S(err&&err.message!==undefined?err.message:err)});}}
return J(out);})`

// runnerCall returns a JS expression that runs probes and evaluates to the
// JSON report string.
func runnerCall(ps []jsProbe) string {
	b, _ := json.Marshal(ps)
	return runnerJS + "(" + string(b) + ")"
}

// probeResult is one probe's raw outcome on one engine.
type probeResult struct {
	Value any    `json:"v,omitempty"`
	Undef bool   `json:"u,omitempty"`
	Err   string `json:"e,omitempty"`
	// Img is the screenshot crop for paint/pixels probes (not serialized).
	Img *rgbaImage `json:"-"`
}

func decodeRunnerReport(s string, n int) ([]probeResult, error) {
	var rs []probeResult
	dec := json.NewDecoder(strings.NewReader(s))
	dec.UseNumber()
	if err := dec.Decode(&rs); err != nil {
		return nil, fmt.Errorf("bad probe report: %v", err)
	}
	if len(rs) != n {
		return nil, fmt.Errorf("probe report has %d results, want %d", len(rs), n)
	}
	for i := range rs {
		rs[i].Value = canonNumbers(rs[i].Value)
	}
	return rs, nil
}

// canonNumbers converts json.Number to float64 throughout.
func canonNumbers(v any) any {
	switch x := v.(type) {
	case json.Number:
		f, err := x.Float64()
		if err != nil {
			return x.String()
		}
		return f
	case []any:
		for i := range x {
			x[i] = canonNumbers(x[i])
		}
		return x
	case map[string]any:
		for k := range x {
			x[k] = canonNumbers(x[k])
		}
		return x
	}
	return v
}

// ---------------------------------------------------------------------------
// Normalization

// roundTo rounds half up to a multiple of step (1 or 0.01).
func roundTo(v, step float64) float64 {
	if step <= 0 {
		step = 1
	}
	r := math.Floor(v/step+0.5) * step
	if step < 1 {
		r = math.Round(r*100) / 100
	}
	if r == 0 {
		r = 0 // no negative zero
	}
	return r
}

func normRect(v any, step float64) any {
	a, ok := v.([]any)
	if !ok || len(a) != 4 {
		return v
	}
	out := make([]any, 4)
	for i, x := range a {
		f, ok := x.(float64)
		if !ok {
			return v
		}
		out[i] = roundTo(f, step)
	}
	return out
}

var numRe = regexp.MustCompile(`-?\d*\.\d+(?:[eE][-+]?\d+)?|-?\d+[eE][-+]?\d+`)
var spaceRe = regexp.MustCompile(`\s+`)

// normCSS collapses whitespace and rounds every decimal number to two
// places (engines print different precisions of the same value).
func normCSS(s string) string {
	s = strings.TrimSpace(spaceRe.ReplaceAllString(s, " "))
	return numRe.ReplaceAllStringFunc(s, func(m string) string {
		f, err := strconv.ParseFloat(m, 64)
		if err != nil {
			return m
		}
		f = math.Round(f*100) / 100
		if f == 0 {
			f = 0
		}
		return strconv.FormatFloat(f, 'f', -1, 64)
	})
}

// normalize turns a raw probe result into the value that is compared.
func normalize(p *Probe, r probeResult, step float64) any {
	if r.Err != "" {
		return map[string]any{"error": r.Err}
	}
	if r.Undef {
		return map[string]any{"undefined": true}
	}
	switch p.Kind() {
	case "layout":
		if p.All {
			a, ok := r.Value.([]any)
			if !ok {
				return r.Value
			}
			out := make([]any, len(a))
			for i := range a {
				out[i] = normRect(a[i], step)
			}
			return out
		}
		return normRect(r.Value, step)
	case "paint":
		return r.Value
	case "css":
		if s, ok := r.Value.(string); ok {
			return normCSS(s)
		}
	}
	return r.Value
}

// jsonEqual is exact JSON equality: numbers compare numerically, types
// must match, objects need the same keys.
func jsonEqual(a, b any) bool {
	switch x := a.(type) {
	case nil:
		return b == nil
	case bool:
		y, ok := b.(bool)
		return ok && x == y
	case float64:
		y, ok := b.(float64)
		return ok && (x == y || (math.IsNaN(x) && math.IsNaN(y)))
	case string:
		y, ok := b.(string)
		return ok && x == y
	case []any:
		y, ok := b.([]any)
		if !ok || len(x) != len(y) {
			return false
		}
		for i := range x {
			if !jsonEqual(x[i], y[i]) {
				return false
			}
		}
		return true
	case map[string]any:
		y, ok := b.(map[string]any)
		if !ok || len(x) != len(y) {
			return false
		}
		for k, v := range x {
			w, ok := y[k]
			if !ok || !jsonEqual(v, w) {
				return false
			}
		}
		return true
	}
	return false
}

// describeNode is the Go twin of the runner's desc(): tag#id.class.class.
func describeNodeParts(local, id, class string) string {
	s := strings.ToLower(local)
	if id != "" {
		s += "#" + id
	}
	if f := strings.FieldsFunc(class, func(r rune) bool {
		return r == ' ' || r == '\t' || r == '\n' || r == '\f' || r == '\r'
	}); len(f) > 0 {
		s += "." + strings.Join(f, ".")
	}
	return s
}
