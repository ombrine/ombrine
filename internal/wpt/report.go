//go:build linux

package wpt

import (
	"encoding/json"
	"strconv"
)

// timeoutMultiplier is passed to testharness.js setup() by the replaced
// testharnessreport.js (set from Options before the server starts).
var timeoutMultiplier = 1.0

// reportJS replaces /resources/testharnessreport.js. It configures the
// harness (no DOM output, timeout multiplier) and streams subtest results
// and the harness status to the runner through console.log lines that
// start with token. Results are batched (a page may have thousands of
// subtests; the console caps messages per window) and also flushable from
// the runner (window.__wptFlush) when the hard timeout hits.
func reportJS(token string) string {
	tok, _ := json.Marshal(token)
	return `(function(){
var T=` + string(tok) + `,con=console,log=console.log,J=JSON.stringify,S=String;
var buf=[],size=0,timer=0,ST=setTimeout;
function emit(kind,obj){
  var s;try{s=J(obj)}catch(e){s='null'}
  s=s.split('%').join('\\u0025');
  try{log.call(con,T+kind+':'+s)}catch(e){}
}
function clip(s,n){s=S(s==null?'':s);return s.length>n?s.slice(0,n)+'\u2026':s}
function flush(){
  timer=0;
  while(buf.length){
    var chunk=[],n=0;
    while(buf.length&&(n<30000||!chunk.length)){var r=buf.shift();n+=r[0].length+r[2].length+16;chunk.push(r)}
    emit('r',chunk);
  }
  size=0;
}
try{Object.defineProperty(window,'__wptFlush',{value:flush})}catch(e){}
emit('loaded',{});
setup({output:false,timeout_multiplier:` + strconv.FormatFloat(timeoutMultiplier, 'g', -1, 64) + `});
add_result_callback(function(t){
  var r=[clip(t.name,4000),t.status,clip(t.message,600)];
  buf.push(r);size+=r[0].length+r[2].length;
  if(size>30000||buf.length>=500)flush();
  else if(!timer)timer=ST(flush,20);
});
add_completion_callback(function(tests,st){
  flush();
  emit('done',{status:st.status,message:clip(st.message,2000),n:tests.length});
});
})();
`
}
