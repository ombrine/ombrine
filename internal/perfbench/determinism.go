//go:build linux

package perfbench

import (
	"bytes"
	"fmt"
	"regexp"
	"time"
)

// fixedEpoch is the instant Date starts at in replayed pages.
var fixedEpoch = time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)

// determinismJS returns the script injected first into every replayed HTML
// document. off is added to the real clock (fixedEpoch minus the run
// start), so dates are the same in every run up to elapsed time;
// Math.random is a fixed-seed xorshift. It also keeps pristine helpers in
// a hidden window.__pb for the harness (frame waits and result reporting
// that page script cannot break), and removes its own element.
func determinismJS(off int64) string {
	return fmt.Sprintf(`<script>(function(){var W=window;if(W.__pb)return;
var off=%d,RD=Date,s=0x2F6E2B1|0;
Math.random=function random(){s^=s<<13;s^=s>>>17;s^=s<<5;return (s>>>0)/4294967296;};
function D(a,b,c,d,e,f,g){var n=arguments.length;
 if(!new.target)return new RD(RD.now()+off).toString();
 return n===0?Reflect.construct(RD,[RD.now()+off],new.target):Reflect.construct(RD,Array.prototype.slice.call(arguments),new.target);}
D.prototype=RD.prototype;D.now=function now(){return RD.now()+off;};D.parse=RD.parse;D.UTC=RD.UTC;
try{Object.defineProperty(D,'length',{value:7});Object.defineProperty(D,'name',{value:'Date'});}catch(e){}
W.Date=D;
var MC=W.MessageChannel,MCS=[],raf=W.requestAnimationFrame,P=Promise,J=JSON.stringify,log=console.log; // MCS keeps pending channels reachable
Object.defineProperty(W,'__pb',{value:{J:J,log:function(m){log.call(console,m);},
 frame:function(){return new P(function(r){raf.call(W,function(){var c=new MC();MCS.push(c);c.port1.onmessage=function(){var i=MCS.indexOf(c);if(i>=0)MCS.splice(i,1);r([W.scrollX,W.scrollY]);};c.port2.postMessage(0);});});},
 P:P}});
var cs=document.currentScript;if(cs&&cs.parentNode)cs.parentNode.removeChild(cs);
})();</script>`, off)
}

var doctypeRe = regexp.MustCompile(`(?is)^(\xef\xbb\xbf)?\s*<!doctype[^>]*>`)

// injectFirst inserts script after a leading doctype (so the quirks mode
// does not change), or at the very start. Bodies that do not start with
// markup (JSON served as text/html) are left alone.
func injectFirst(body []byte, script string) []byte {
	t := bytes.TrimLeft(bytes.TrimPrefix(body, []byte("\xef\xbb\xbf")), " \t\r\n")
	if len(t) == 0 || t[0] != '<' {
		return body
	}
	var out bytes.Buffer
	out.Grow(len(body) + len(script))
	if m := doctypeRe.FindIndex(body); m != nil {
		out.Write(body[:m[1]])
		out.WriteString(script)
		out.Write(body[m[1]:])
	} else if bytes.HasPrefix(body, []byte("\xef\xbb\xbf")) {
		out.WriteString("\xef\xbb\xbf")
		out.WriteString(script)
		out.Write(body[3:])
	} else {
		out.WriteString(script)
		out.Write(body)
	}
	return out.Bytes()
}
