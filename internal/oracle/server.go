//go:build linux

package oracle

import (
	"bytes"
	"mime"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"
)

// monitorJS is injected right after the doctype of every served page,
// so it runs before any fixture script in every engine. It records script
// errors in a non-enumerable window.__oracleErrors (runtime and syntax
// errors, failed script loads, unhandled rejections; a same-origin child
// frame records into its parent's list), keeps pristine JSON/String
// references for the probe runner, flips window.__oracleSettled two task
// boundaries after load (so load-handler rejections and zero-delay timers
// have run), tracks external scripts that have not finished loading
// (window.__oraclePending(): late, script-inserted loads must complete
// before the monitor is read), and removes its own <script> element so
// DOM probes cannot see it.
const monitorJS = `<script>(function(){
var errs=null,S=String,J=JSON.stringify,P=JSON.parse,D=Object.defineProperty,W=window,pre='';
try{if(W.parent!==W&&W.parent.__oracleErrors){errs=W.parent.__oracleErrors;pre='frame: ';}}catch(e){}
if(!errs)errs=[];
function rec(m){if(errs.length<200)errs.push(pre+m);}
var fin=typeof WeakSet==='function'?new WeakSet():null;
D(W,'__oracleErrors',{value:errs});
D(W,'__oracleJSON',{value:{stringify:J,parse:P,String:S}});
D(W,'__oracleSettled',{value:false,writable:true});
D(W,'__oracleSettledAt',{value:0,writable:true});
function isScript(t){return t&&t!==W&&t.nodeType===1&&S(t.localName).toLowerCase()==='script'&&t.namespaceURI==='http://www.w3.org/1999/xhtml';}
var jsTypes=/^(|text\/javascript|application\/javascript|text\/ecmascript|application\/ecmascript|text\/jscript|module)$/;
D(W,'__oraclePending',{value:function(){if(!fin)return 0;var n=0,l=document.getElementsByTagName('script');
 for(var i=0;i<l.length;i++){var s=l[i];if(!s.hasAttribute('src')||s.noModule||fin.has(s))continue;
  var ty=s.getAttribute('type');ty=ty===null?'':S(ty).trim().toLowerCase();
  if(!jsTypes.test(ty)&&s.getAttribute('type')!==null)continue;n++;}return n;}});
W.addEventListener('error',function(e){
 var t=e.target;
 if(t&&t!==W&&t.nodeType===1){
  if(isScript(t)){if(fin)fin.add(t);rec('script load failed: '+(t.getAttribute('src')||''));}
  return;
 }
 rec('error: '+(e.message||S(e.error)));
},true);
W.addEventListener('load',function(e){if(fin&&isScript(e.target))fin.add(e.target);},true);
W.addEventListener('unhandledrejection',function(e){
 var r=e.reason;rec('unhandled rejection: '+S(r&&r.message!==undefined?r.message:r));
});
W.addEventListener('load',function(e){if(e.target!==document&&e.target!==W)return;setTimeout(function(){setTimeout(function(){W.__oracleSettled=true;W.__oracleSettledAt=Date.now();},0);},0);});
var cs=document.currentScript;if(cs&&cs.parentNode)cs.parentNode.removeChild(cs);
})();</script>`

var doctypeRe = regexp.MustCompile(`(?is)^(\xef\xbb\xbf)?\s*<!doctype[^>]*>`)

// injectMonitor inserts monitorJS after a leading doctype (keeping the
// document's quirks mode unchanged), or at the very start.
func injectMonitor(src []byte) []byte {
	var out bytes.Buffer
	if m := doctypeRe.FindIndex(src); m != nil {
		out.Write(src[:m[1]])
		out.WriteString(monitorJS)
		out.Write(src[m[1]:])
	} else {
		out.WriteString(monitorJS)
		out.Write(src)
	}
	return out.Bytes()
}

// Server serves cases (with the monitor injected) and their resources
// from a loopback-only httptest server.
type Server struct {
	srv     *httptest.Server
	root    string // corpus directory (resources), may be ""
	mu      sync.Mutex
	virtual map[string][]byte // extra in-memory pages by path ("/case/x/y.html")
	cases   map[string]*Case
}

// NewServer starts a server for the corpus rooted at root.
func NewServer(root string) *Server {
	s := &Server{root: root, virtual: map[string][]byte{}, cases: map[string]*Case{}}
	ts := httptest.NewUnstartedServer(http.HandlerFunc(s.serve))
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		panic("oracle: cannot listen on loopback: " + err.Error())
	}
	ts.Listener.Close()
	ts.Listener = l
	ts.Start()
	s.srv = ts
	return s
}

// Close stops the server.
func (s *Server) Close() { s.srv.Close() }

// AddCase registers a case; its URL is returned by URL.
func (s *Server) AddCase(c *Case) {
	s.mu.Lock()
	s.cases["/case/"+c.Name+".html"] = c
	s.mu.Unlock()
}

// AddPage registers an in-memory resource at path p (e.g. a script).
func (s *Server) AddPage(p string, body []byte) {
	s.mu.Lock()
	s.virtual[p] = body
	s.mu.Unlock()
}

// URL returns the URL of a registered case.
func (s *Server) URL(c *Case) string { return s.srv.URL + "/case/" + c.Name + ".html" }

// Base returns the server origin.
func (s *Server) Base() string { return s.srv.URL }

func (s *Server) serve(w http.ResponseWriter, r *http.Request) {
	p := path.Clean(r.URL.Path)
	w.Header().Set("Cache-Control", "no-store")
	s.mu.Lock()
	c := s.cases[p]
	v, isVirtual := s.virtual[p]
	s.mu.Unlock()
	if c != nil {
		if c.Spec.Cacheable {
			w.Header().Set("Cache-Control", "no-cache")
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Write(injectMonitor(c.HTML))
		return
	}
	if isVirtual {
		ct := mime.TypeByExtension(path.Ext(p))
		if ct == "" {
			ct = "application/octet-stream"
		}
		w.Header().Set("Content-Type", ct)
		w.Write(v)
		return
	}
	if strings.HasPrefix(p, "/oracle/slow/") {
		// a resource that fails late (harness self-check "late load")
		select {
		case <-time.After(400 * time.Millisecond):
		case <-r.Context().Done():
		}
		http.NotFound(w, r)
		return
	}
	if p == "/favicon.ico" {
		http.NotFound(w, r)
		return
	}
	// Static resources next to the cases: /case/<category>/<file>.
	if s.root != "" && strings.HasPrefix(p, "/case/") {
		rel := strings.TrimPrefix(p, "/case/")
		if !strings.Contains(rel, "..") && !strings.HasSuffix(rel, ".json") {
			fp := filepath.Join(s.root, filepath.FromSlash(rel))
			if b, err := os.ReadFile(fp); err == nil {
				ct := mime.TypeByExtension(path.Ext(p))
				if strings.HasSuffix(p, ".html") {
					b = injectMonitor(b)
					ct = "text/html; charset=utf-8"
				}
				if ct == "" {
					ct = "application/octet-stream"
				}
				w.Header().Set("Content-Type", ct)
				w.Write(b)
				return
			}
		}
	}
	http.NotFound(w, r)
}
