package webapi_test

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.org/x/net/websocket"

	"browser/netload"
	"browser/webapi"
	"browser/webapi/webapitest"
)

// netEnv creates a window whose document lives at docURL with a fresh
// loader.
func netEnv(t *testing.T, docURL string, html string) *webapitest.Env {
	t.Helper()
	if html == "" {
		html = "<!doctype html><body></body>"
	}
	return webapitest.New(t, html, webapitest.Options{URL: docURL, Loader: netload.NewLoader()})
}

// waitDone waits for the JS global `done` to become truthy.
func waitDone(t *testing.T, e *webapitest.Env) {
	t.Helper()
	if !e.WaitJS(5*time.Second, "typeof done !== 'undefined' && done") {
		v, _ := e.W.Eval("typeof log !== 'undefined' ? JSON.stringify(log) : ''")
		t.Fatalf("timeout waiting for done; log=%v console=%s", v.Export(), e.ConsoleText())
	}
}

func TestNetURLParsing(t *testing.T) {
	e := netEnv(t, "http://example.test/dir/page.html", "")
	cases := []struct{ expr, want string }{
		{`new URL("https://EXAMPLE.com:443/a/../b/./c?x=1#f").href`, "https://example.com/b/c?x=1#f"},
		{`new URL("../x?q", "http://h/a/b/c").href`, "http://h/a/x?q"},
		{`new URL("//other/p", "https://h/").href`, "https://other/p"},
		{`new URL("http://user:pa ss@h:8080/p").href`, "http://user:pa%20ss@h:8080/p"},
		{`new URL("http://0x7f.1/").host`, "127.0.0.1"},
		{`new URL("http://[0:0:0:0:0:0:0:1]:81/").host`, "[::1]:81"},
		{`new URL("http://[2001:db8::1:0:0:1]/").hostname`, "[2001:db8::1:0:0:1]"},
		{`new URL("http://bücher.example/").host`, "xn--bcher-kva.example"},
		{`new URL("file:///C:/x/../y").href`, "file:///C:/y"},
		{`new URL("file://localhost/etc/passwd").href`, "file:///etc/passwd"},
		{`new URL("mailto:Joe@Example.com").pathname`, "Joe@Example.com"},
		{`new URL("data:text/plain,hi there").href`, "data:text/plain,hi there"},
		{`new URL("blob:https://a.com/uuid").origin`, "https://a.com"},
		{`new URL("http://h/p?a b'c").search`, "?a%20b%27c"},
		{`new URL("foo://h/p?a b'c").search`, "?a%20b'c"},
		{`new URL("http://h/a b#c d").href`, "http://h/a%20b#c%20d"},
		{`new URL("HTTP://h\\a\\b").href`, "http://h/a/b"},
		{`new URL("http:/h/p").href`, "http://h/p"},
		{`new URL("non-spec:/.//p").href`, "non-spec:/.//p"},
		{`new URL("sc://ñ/x").host`, "%C3%B1"},
		{`URL.canParse("http://[::1")`, "false"},
		{`URL.canParse("x", "http://h/")`, "true"},
		{`URL.canParse("x")`, "false"},
		{`URL.parse("nope") === null`, "true"},
		{`(function(){try{new URL("http://a b/")}catch(e){return e.name}})()`, "TypeError"},
		{`(function(){try{new URL("http://h:99999/")}catch(e){return e.name}})()`, "TypeError"},
		{`new URL("http://1.2.3.4.5/").host`, "<error>"},
		{`new URL("https://h/").origin`, "https://h"},
		{`new URL("http://h:80/").port`, ""},
		{`new URL("ws://h:81/").port`, "81"},
		{`new URL("about:blank").origin`, "null"},
		{`JSON.stringify({u: new URL("http://h/x")})`, `{"u":"http://h/x"}`},
		{`String(new URL("rel", document.baseURI))`, "http://example.test/dir/rel"},
	}
	for _, c := range cases {
		v, err := e.W.Eval(c.expr)
		got := ""
		if err != nil {
			got = "<error>"
		} else {
			got = fmt.Sprint(v.Export())
		}
		if got != c.want {
			t.Errorf("%s = %q, want %q", c.expr, got, c.want)
		}
	}
}

func TestNetURLSetters(t *testing.T) {
	e := netEnv(t, "", "")
	e.Run(`var u = new URL("http://example.com/path?a=1#h");`)
	cases := []struct{ expr, want string }{
		{`u.protocol = "https"; u.href`, "https://example.com/path?a=1#h"},
		{`u.protocol = "foo"; u.href`, "https://example.com/path?a=1#h"},
		{`u.host = "other.org:8443"; u.href`, "https://other.org:8443/path?a=1#h"},
		{`u.port = "443"; u.href`, "https://other.org/path?a=1#h"},
		{`u.port = "12ab"; u.port`, "12"},
		{`u.port = ""; u.hostname = "h.test"; u.host`, "h.test"},
		{`u.pathname = "a b/c"; u.pathname`, "/a%20b/c"},
		{`u.search = "x=1&y=2"; u.searchParams.get("y")`, "2"},
		{`u.searchParams.append("z", "a b"); u.search`, "?x=1&y=2&z=a+b"},
		{`u.hash = "frag"; u.hash`, "#frag"},
		{`u.hash = ""; u.href`, "https://h.test/a%20b/c?x=1&y=2&z=a+b"},
		{`u.username = "me@x"; u.password = "p:w"; u.href`, "https://me%40x:p%3Aw@h.test/a%20b/c?x=1&y=2&z=a+b"},
		{`u.search = ""; u.searchParams.size`, "0"},
		{`u.href = "http://new.test/"; u.searchParams.toString() + u.host`, "new.test"},
		{`(function(){try{u.href = "bad"}catch(e){return e.name}})()`, "TypeError"},
		{`var m = new URL("mailto:x"); m.host = "h"; m.href`, "mailto:x"},
		{`var d = new URL("data:x  #f"); d.hash = ""; d.href`, "data:x %20"},
	}
	for _, c := range cases {
		e.Expect(c.expr, c.want)
	}
}

func TestNetURLSearchParams(t *testing.T) {
	e := netEnv(t, "", "")
	cases := []struct{ expr, want string }{
		{`new URLSearchParams("?a=1&b=2&a=3").getAll("a").join()`, "1,3"},
		{`new URLSearchParams("a=b+c%20d&e=%zz&=x&&f").toString()`, "a=b+c+d&e=%25zz&=x&f="},
		{`new URLSearchParams({x: "1", y: "é"}).toString()`, "x=1&y=%C3%A9"},
		{`new URLSearchParams([["a","1"],["b","~!*()'"]]).toString()`, "a=1&b=%7E%21*%28%29%27"},
		{`(function(){try{new URLSearchParams([["a"]])}catch(e){return e.name}})()`, "TypeError"},
		{`var p = new URLSearchParams("c=3&a=2&b=1&a=1"); p.sort(); p.toString()`, "a=2&a=1&b=1&c=3"},
		{`p.set("a", "z"); p.toString()`, "a=z&b=1&c=3"},
		{`p.delete("b"); p.has("b") + "," + p.size`, "false,2"},
		{`p.append("c", "4"); p.has("c", "4") + "," + p.has("c", "5")`, "true,false"},
		{`p.delete("c", "3"); p.toString()`, "a=z&c=4"},
		{`[...p].map(e => e.join(":")).join()`, "a:z,c:4"},
		{`[...p.keys()].join() + "|" + [...p.values()].join()`, "a,c|z,4"},
		{`var s=[]; p.forEach((v,k)=>s.push(k+v)); s.join()`, "az,c4"},
		{`new URLSearchParams(new URLSearchParams("q=1")).get("q")`, "1"},
		{`new URLSearchParams("a=\uD83D\uDE00").get("a").length`, "2"},
		{`new URLSearchParams("x=1").get("y")`, "<nil>"},
	}
	for _, c := range cases {
		v, err := e.W.Eval(c.expr)
		if err != nil {
			t.Errorf("%s: %v", c.expr, err)
			continue
		}
		if got := fmt.Sprint(v.Export()); got != c.want {
			t.Errorf("%s = %q, want %q", c.expr, got, c.want)
		}
	}
}

func TestNetTextEncoding(t *testing.T) {
	e := netEnv(t, "", "")
	cases := []struct{ expr, want string }{
		{`Array.from(new TextEncoder().encode("é€😀")).join()`, "195,169,226,130,172,240,159,152,128"},
		{`new TextEncoder().encode().length`, "0"},
		{`new TextEncoder().encoding`, "utf-8"},
		{`Array.from(new TextEncoder().encode("\uD800")).join()`, "239,191,189"},
		{`var d = new Uint8Array(4); var r = new TextEncoder().encodeInto("a€b", d); r.read + "," + r.written + "," + Array.from(d).join()`, "2,4,97,226,130,172"},
		{`new TextDecoder().decode(new Uint8Array([0xEF,0xBB,0xBF,104,105]))`, "hi"},
		{`new TextDecoder("utf-8", {ignoreBOM: true}).decode(new Uint8Array([0xEF,0xBB,0xBF,104])).length`, "2"},
		{`new TextDecoder().decode(new Uint8Array([0xff, 0x41]))`, "\uFFFDA"},
		{`(function(){try{new TextDecoder("utf-8",{fatal:true}).decode(new Uint8Array([0xff]))}catch(e){return e.name}})()`, "TypeError"},
		{`var td = new TextDecoder(); td.decode(new Uint8Array([0xE2, 0x82]), {stream: true}) + "|" + td.decode(new Uint8Array([0xAC]))`, "|€"},
		{`new TextDecoder("latin1").encoding`, "windows-1252"},
		{`new TextDecoder("windows-1252").decode(new Uint8Array([0x80, 0xE9]))`, "€é"},
		{`new TextDecoder("utf-16le").decode(new Uint8Array([0x41,0,0x3D,0xD8,0,0xDE]))`, "A😀"},
		{`new TextDecoder("utf-16be").decode(new Uint8Array([0xFE,0xFF,0,0x42]))`, "B"},
		{`new TextDecoder("shift_jis").decode(new Uint8Array([0x82,0xA0]))`, "あ"},
		{`(function(){try{new TextDecoder("bogus")}catch(e){return e.name}})()`, "RangeError"},
		{`(function(){try{new TextDecoder("replacement")}catch(e){return e.name}})()`, "RangeError"},
		{`new TextDecoder().decode(new Uint8Array([104,105]).buffer)`, "hi"},
		{`new TextDecoder().decode(new DataView(new Uint8Array([65,66,67]).buffer, 1))`, "BC"},
		{`new TextDecoder().decode()`, ""},
	}
	for _, c := range cases {
		v, err := e.W.Eval(c.expr)
		if err != nil {
			t.Errorf("%s: %v", c.expr, err)
			continue
		}
		if got := fmt.Sprint(v.Export()); got != c.want {
			t.Errorf("%s = %q, want %q", c.expr, got, c.want)
		}
	}
}

func TestNetBlobFileReader(t *testing.T) {
	e := netEnv(t, "", "")
	e.Expect(`var b = new Blob(["ab", new Uint8Array([99, 100]), new Blob(["e"])], {type: "Text/Plain"}); b.size + b.type`, "5text/plain")
	e.Expect(`new Blob(["x"], {type: "a\u00e9"}).type`, "")
	e.Expect(`b.slice(1, -1).size + "," + b.slice(-2).size + "," + b.slice(3, 1).size`, "3,2,0")
	e.Expect(`new Blob(["a\r\nb\rc"], {endings: "native"}).size`, "5")
	e.Expect(`var f = new File(["hello"], "h.txt", {type: "text/plain", lastModified: 42}); f.name + f.lastModified + f.size + (f instanceof Blob)`, "h.txt425true")
	e.Expect(`typeof new File([], "x").lastModified`, "number")
	e.Run(`
	  var log = [];
	  b.text().then(t => log.push("text:" + t));
	  b.arrayBuffer().then(a => log.push("ab:" + a.byteLength));
	  b.bytes().then(a => log.push("bytes:" + a[2]));
	  var r = new FileReader();
	  ["loadstart","progress","load","loadend"].forEach(t => r.addEventListener(t, ev => log.push(t + ":" + r.readyState + ":" + ev.loaded)));
	  r.onload = () => { log.push("result:" + r.result); };
	  r.readAsText(f);
	  log.push("state:" + r.readyState);
	  var r2 = new FileReader(), done = false;
	  r2.onloadend = () => { log.push("url:" + r2.result); 
	    var r3 = new FileReader(); r3.onload = () => { log.push("bin:" + r3.result.length);
	      var r4 = new FileReader(); r4.onload = () => { log.push("buf:" + r4.result.byteLength); done = true; };
	      r4.readAsArrayBuffer(b);
	    }; r3.readAsBinaryString(new Blob([new Uint8Array([200, 201])])); };
	  r2.readAsDataURL(new Blob(["hi"]));
	  try { r.readAsText(f) } catch (e) { log.push("busy:" + e.name) }
	`)
	waitDone(t, e)
	e.Expect(`log.join("|")`, "state:1|busy:InvalidStateError|text:abcde|ab:5|bytes:99|loadstart:1:0|progress:1:5|load:2:5|result:hello|loadend:2:5|url:data:application/octet-stream;base64,aGk=|bin:2|buf:5")
	// abort
	e.Run(`
	  var alog = []; var ra = new FileReader();
	  ra.onabort = () => alog.push("abort:" + ra.readyState); ra.onloadend = () => alog.push("loadend"); ra.onload = () => alog.push("load");
	  ra.readAsText(new Blob(["x"])); ra.abort();`)
	e.RunTasks()
	e.Expect(`alog.join()`, "abort:2,loadend")
	// structuredClone of Blob/File
	e.Run(`var c = structuredClone(f); var cdone = false; c.text().then(t => { cdone = t + c.name + (c instanceof File) + (c !== f) })`)
	e.RunTasks()
	e.Expect(`cdone`, "helloh.txttruetrue")
}

func TestNetFormData(t *testing.T) {
	e := netEnv(t, "", `<!doctype html><form id=f>
	  <input name=a value=1>
	  <input name=b type=checkbox checked>
	  <input name=c type=checkbox value=x>
	  <input name=r type=radio value=r1><input name=r type=radio value=r2 checked>
	  <select name=s multiple><option>o1<option selected>o2<option selected disabled>o3<option value=v4 selected>o4</select>
	  <textarea name=t>l1
l2</textarea>
	  <input name=d disabled value=no>
	  <input value=noname>
	  <input type=submit name=go value=Go id=sub>
	  <button name=btn value=bv id=btn>B</button>
	  <input type=hidden name=_charset_>
	  <input type=file name=up>
	  <fieldset name=fs></fieldset>
	  <datalist><input name=dl value=x></datalist>
	</form><input form=f name=outside value=o>`)
	e.Expect(`var fd = new FormData(document.getElementById("f")); [...fd].map(e => e[0] + "=" + (typeof e[1] === "string" ? e[1] : "[file " + e[1].name + "]")).join("&")`,
		"a=1&b=on&r=r2&s=o2&s=v4&t=l1\nl2&_charset_=UTF-8&up=[file ]&outside=o")
	e.Expect(`var f = document.getElementById("f"), btn = document.getElementById("btn"); [...new FormData(f, document.getElementById("sub")).keys()].join()`, "a,b,r,s,s,t,go,_charset_,up,outside")
	e.Expect(`new FormData(f, btn).get("btn")`, "bv")
	e.Expect(`(function(){try{new FormData(f, document.querySelector("[name=a]"))}catch(e){return e.name}})()`, "TypeError")
	e.Expect(`var g = new FormData(); g.append("k", "v1"); g.append("k", new Blob(["zz"], {type:"text/x"})); g.append("f", new File(["q"], "q.txt"), "renamed.txt");
	  g.getAll("k").length + ":" + g.get("k") + ":" + g.getAll("k")[1].name + ":" + g.getAll("k")[1].type + ":" + g.get("f").name`, "2:v1:blob:text/x:renamed.txt")
	e.Expect(`g.set("k", "only"); g.getAll("k").join() + g.has("f")`, "onlytrue")
	e.Expect(`g.delete("f"); g.has("f")`, "false")
	e.Expect(`var ff = new File(["1"], "one"); g.append("same", ff); g.get("same") === ff`, "true")
}

func TestNetFormEncoders(t *testing.T) {
	entries := []webapi.FormEntry{
		{Name: "a b", Value: "c&d"},
		{Name: "nl", Value: "x\ny"},
		{Name: "é", Value: "~"},
		{Name: "f", File: &webapi.FormFile{Name: "q\".txt", Type: "text/plain", Data: []byte("DATA")}},
	}
	if got := webapi.EncodeFormURLEncoded(entries); got != "a+b=c%26d&nl=x%0D%0Ay&%C3%A9=%7E&f=q%22.txt" {
		t.Errorf("urlencoded: %q", got)
	}
	if got := webapi.EncodeTextPlain(entries); got != "a b=c&d\r\nnl=x\r\ny\r\né=~\r\nf=q\".txt\r\n" {
		t.Errorf("text/plain: %q", got)
	}
	body, ct := webapi.EncodeMultipart(entries)
	if !strings.HasPrefix(ct, "multipart/form-data; boundary=") {
		t.Fatalf("content type %q", ct)
	}
	b := strings.TrimPrefix(ct, "multipart/form-data; boundary=")
	want := "--" + b + "\r\nContent-Disposition: form-data; name=\"a b\"\r\n\r\nc&d\r\n" +
		"--" + b + "\r\nContent-Disposition: form-data; name=\"nl\"\r\n\r\nx\r\ny\r\n" +
		"--" + b + "\r\nContent-Disposition: form-data; name=\"é\"\r\n\r\n~\r\n" +
		"--" + b + "\r\nContent-Disposition: form-data; name=\"f\"; filename=\"q%22.txt\"\r\nContent-Type: text/plain\r\n\r\nDATA\r\n" +
		"--" + b + "--\r\n"
	if string(body) != want {
		t.Errorf("multipart:\n%q\nwant\n%q", body, want)
	}
	// FormEntryList from Go
	e := netEnv(t, "", `<form id=f><input name=x value=1><input type=checkbox name=c></form>`)
	form := e.Doc.GetElementByID("f")
	got := e.W.FormEntryList(form, nil)
	if len(got) != 1 || got[0].Name != "x" || got[0].Value != "1" {
		t.Errorf("FormEntryList: %+v", got)
	}
}

func TestNetHeaders(t *testing.T) {
	e := netEnv(t, "", "")
	cases := []struct{ expr, want string }{
		{`var h = new Headers({"Content-Type": "text/plain", "X-B": " 2 "}); h.append("x-b", "3"); h.get("X-B")`, "2, 3"},
		{`[...h].map(e => e.join("=")).join("|")`, "content-type=text/plain|x-b=2, 3"},
		{`h.has("content-TYPE") + "," + h.has("nope")`, "true,false"},
		{`h.set("X-B", "z"); h.get("x-b")`, "z"},
		{`h.delete("x-b"); h.get("x-b")`, "<nil>"},
		{`(function(){try{h.append("bad name", "v")}catch(e){return e.name}})()`, "TypeError"},
		{`(function(){try{h.append("x", "a\nb")}catch(e){return e.name}})()`, "TypeError"},
		{`(function(){try{h.append("x", "\u0100")}catch(e){return e.name}})()`, "TypeError"},
		{`var s = new Headers([["Set-Cookie","a=1"],["set-cookie","b=2"],["a","x"]]); [...s.keys()].join() + "|" + s.getSetCookie().join(";") + "|" + s.get("set-cookie")`, "a,set-cookie,set-cookie|a=1;b=2|a=1, b=2"},
		{`new Request("/x", {headers: {"Cookie": "a", "X-Ok": "1"}}).headers.has("cookie")`, "false"},
		{`new Request("/x", {mode: "no-cors", headers: {"X-Custom": "1", "Accept": "text/html"}}).headers.has("x-custom")`, "false"},
		{`(function(){try{Response.error().headers.set("a","b")}catch(e){return e.name}})()`, "TypeError"},
		{`new Response("", {headers: {"Set-Cookie": "x"}}).headers.has("set-cookie")`, "false"},
		{`new Headers(new Headers({a: "1"})).get("a")`, "1"},
		{`var o=[]; new Headers({b:"2",a:"1"}).forEach((v,k)=>o.push(k+v)); o.join()`, "a1,b2"},
	}
	for _, c := range cases {
		v, err := e.W.Eval(c.expr)
		if err != nil {
			t.Errorf("%s: %v", c.expr, err)
			continue
		}
		if got := fmt.Sprint(v.Export()); got != c.want {
			t.Errorf("%s = %q, want %q", c.expr, got, c.want)
		}
	}
}

func TestNetRequestResponse(t *testing.T) {
	e := netEnv(t, "http://example.test/a/", "")
	cases := []struct{ expr, want string }{
		{`var r = new Request("x?y", {method: "post", body: "hi"}); r.url + " " + r.method + " " + r.headers.get("content-type")`, "http://example.test/a/x?y POST text/plain;charset=UTF-8"},
		{`r.mode + r.credentials + r.cache + r.redirect + r.referrer`, "corssame-origindefaultfollowabout:client"},
		{`(function(){try{new Request("/", {method: "GET", body: "x"})}catch(e){return e.name}})()`, "TypeError"},
		{`(function(){try{new Request("/", {method: "TRACE"})}catch(e){return e.name}})()`, "TypeError"},
		{`(function(){try{new Request("http://u:p@h/")}catch(e){return e.name}})()`, "TypeError"},
		{`(function(){try{new Request("/", {mode: "navigate"})}catch(e){return e.name}})()`, "TypeError"},
		{`new Request("/", {method: "patch"}).method + new Request("/", {method: "delete"}).method`, "patchDELETE"},
		{`var r2 = new Request(r); r.bodyUsed + "," + r2.method`, "true,POST"},
		{`(function(){try{new Request(r)}catch(e){return e.name}})()`, "TypeError"},
		{`var res = new Response("body", {status: 201, statusText: "Created", headers: {"X": "1"}}); res.status + res.statusText + res.ok + res.headers.get("x") + res.type + res.headers.get("content-type")`, "201Createdtrue1defaulttext/plain;charset=UTF-8"},
		{`(function(){try{new Response("", {status: 99})}catch(e){return e.name}})()`, "RangeError"},
		{`(function(){try{new Response("x", {status: 204})}catch(e){return e.name}})()`, "TypeError"},
		{`Response.error().type + Response.error().status`, "error0"},
		{`var rr = Response.redirect("/next", 301); rr.status + rr.headers.get("location")`, "301http://example.test/next"},
		{`(function(){try{Response.redirect("/", 200)}catch(e){return e.name}})()`, "RangeError"},
		{`Response.json({a: 1}).headers.get("content-type")`, "application/json"},
		{`new Response(null).body === null && new Response().status === 200`, "true"},
	}
	for _, c := range cases {
		v, err := e.W.Eval(c.expr)
		if err != nil {
			t.Errorf("%s: %v", c.expr, err)
			continue
		}
		if got := fmt.Sprint(v.Export()); got != c.want {
			t.Errorf("%s = %q, want %q", c.expr, got, c.want)
		}
	}
	e.Run(`
	  var log = [], done = false;
	  (async () => {
	    const r = new Response('{"k":[1,2]}');
	    const c = r.clone();
	    log.push(JSON.stringify(await r.json()));
	    log.push(r.bodyUsed);
	    try { await r.text() } catch (e) { log.push(e.name) }
	    log.push((await c.arrayBuffer()).byteLength);
	    const b = await new Response("xyz", {headers: {"content-type": "Text/X; a=b"}}).blob();
	    log.push(b.type + b.size);
	    const fd = await new Response("a=1&b=%20", {headers: {"content-type": "application/x-www-form-urlencoded"}}).formData();
	    log.push(fd.get("b") === " ");
	    const g = new FormData(); g.append("x", "1"); g.append("f", new Blob(["ff"], {type: "text/q"}), "n.txt");
	    const rf = new Response(g);
	    const fd2 = await rf.formData();
	    log.push(fd2.get("x") + fd2.get("f").name + fd2.get("f").type + (await fd2.get("f").text()));
	    log.push((await new Request("/", {method: "PUT", body: new URLSearchParams("q=1")}).text()));
	    try { await new Response("{bad").json() } catch (e) { log.push(e.name) }
	    done = true;
	  })();`)
	waitDone(t, e)
	e.Expect(`log.join("|")`, `{"k":[1,2]}|true|TypeError|11|text/x;a=b3|true|1n.txttext/qff|q=1|SyntaxError`)
}

// ---------------------------------------------------------------------------
// fetch against real HTTP servers

type corsServer struct {
	*httptest.Server
	mu   sync.Mutex
	reqs []string
}

func (s *corsServer) log(r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.reqs = append(s.reqs, r.Method+" "+r.URL.Path+" origin="+r.Header.Get("Origin")+" cookie="+r.Header.Get("Cookie"))
}

func (s *corsServer) requests() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.reqs...)
}

func newNetServer(t *testing.T) *corsServer {
	s := &corsServer{}
	mux := http.NewServeMux()
	mux.HandleFunc("/text", func(w http.ResponseWriter, r *http.Request) {
		s.log(r)
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		w.Header().Set("X-Custom", "yes")
		w.Header().Set("Set-Cookie", "sid=1; Path=/")
		fmt.Fprint(w, "hello world")
	})
	mux.HandleFunc("/json", func(w http.ResponseWriter, r *http.Request) {
		s.log(r)
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"n": 42, "s": "é"}`)
	})
	mux.HandleFunc("/echo", func(w http.ResponseWriter, r *http.Request) {
		s.log(r)
		b, _ := io.ReadAll(r.Body)
		w.Header().Set("Content-Type", "text/plain")
		fmt.Fprintf(w, "%s|%s|%s|%s", r.Method, r.Header.Get("Content-Type"), r.Header.Get("X-Test"), b)
	})
	mux.HandleFunc("/status", func(w http.ResponseWriter, r *http.Request) {
		s.log(r)
		w.WriteHeader(404)
		fmt.Fprint(w, "missing")
	})
	mux.HandleFunc("/redirect", func(w http.ResponseWriter, r *http.Request) {
		s.log(r)
		http.Redirect(w, r, "/text", http.StatusFound)
	})
	mux.HandleFunc("/slow", func(w http.ResponseWriter, r *http.Request) {
		s.log(r)
		select {
		case <-r.Context().Done():
		case <-time.After(3 * time.Second):
		}
		fmt.Fprint(w, "late")
	})
	mux.HandleFunc("/bin", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/octet-stream")
		w.Write([]byte{0, 1, 2, 255})
	})
	mux.HandleFunc("/xml", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/xml")
		fmt.Fprint(w, `<?xml version="1.0"?><root><item id="a">x</item></root>`)
	})
	mux.HandleFunc("/html", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		fmt.Fprint(w, `<!doctype html><title>T</title><p id=p>para</p>`)
	})
	mux.HandleFunc("/latin1", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/plain; charset=iso-8859-1")
		w.Write([]byte{'c', 'a', 'f', 0xe9})
	})
	// CORS endpoints
	mux.HandleFunc("/cors/allow", func(w http.ResponseWriter, r *http.Request) {
		s.log(r)
		w.Header().Set("Access-Control-Allow-Origin", "*")
		w.Header().Set("X-Hidden", "1")
		w.Header().Set("X-Exposed", "2")
		w.Header().Set("Access-Control-Expose-Headers", "X-Exposed")
		fmt.Fprint(w, "cors ok")
	})
	mux.HandleFunc("/cors/creds", func(w http.ResponseWriter, r *http.Request) {
		s.log(r)
		w.Header().Set("Access-Control-Allow-Origin", r.Header.Get("Origin"))
		w.Header().Set("Access-Control-Allow-Credentials", "true")
		fmt.Fprint(w, "creds ok")
	})
	mux.HandleFunc("/cors/star", func(w http.ResponseWriter, r *http.Request) {
		s.log(r)
		w.Header().Set("Access-Control-Allow-Origin", "*")
		fmt.Fprint(w, "star")
	})
	mux.HandleFunc("/cors/deny", func(w http.ResponseWriter, r *http.Request) {
		s.log(r)
		fmt.Fprint(w, "secret")
	})
	mux.HandleFunc("/cors/preflight", func(w http.ResponseWriter, r *http.Request) {
		s.log(r)
		w.Header().Set("Access-Control-Allow-Origin", "*")
		if r.Method == "OPTIONS" {
			w.Header().Set("Access-Control-Allow-Methods", "PUT, DELETE")
			w.Header().Set("Access-Control-Allow-Headers", "X-Test")
			w.WriteHeader(204)
			return
		}
		fmt.Fprint(w, "pf:"+r.Method+":"+r.Header.Get("X-Test"))
	})
	mux.HandleFunc("/setcookie", func(w http.ResponseWriter, r *http.Request) {
		s.log(r)
		w.Header().Set("Set-Cookie", "c=v; Path=/")
		fmt.Fprint(w, "set")
	})
	s.Server = httptest.NewServer(mux)
	t.Cleanup(s.Close)
	return s
}

func TestNetFetchBasic(t *testing.T) {
	srv := newNetServer(t)
	e := netEnv(t, srv.URL+"/page.html", "")
	e.Run(`
	  var log = [], done = false;
	  (async () => {
	    let r = await fetch("/text");
	    log.push(r.status + " " + r.ok + " " + r.type + " " + r.url.replace(location.origin, ""));
	    log.push(r.headers.get("x-custom") + " " + r.headers.get("content-type") + " " + r.headers.has("set-cookie"));
	    log.push(await r.text());
	    let j = await (await fetch("json")).json();
	    log.push(j.n + j.s);
	    let ab = await (await fetch("/bin")).arrayBuffer();
	    log.push(Array.from(new Uint8Array(ab)).join(","));
	    let b = await (await fetch("/bin")).blob();
	    log.push(b.size + b.type);
	    let e = await (await fetch("/echo", {method: "POST", body: JSON.stringify({a: 1}), headers: {"X-Test": "t1", "Content-Type": "application/json"}})).text();
	    log.push(e);
	    let fd = new FormData(); fd.append("k", "v");
	    let m = await (await fetch("/echo", {method: "POST", body: fd})).text();
	    log.push("mp:" + (m.split("|")[1].startsWith("multipart/form-data; boundary=") && m.includes('name="k"')));
	    let u = await (await fetch("/echo", {method: "PUT", body: new URLSearchParams({x: "1 2"})})).text();
	    log.push(u);
	    let bb = await (await fetch("/echo", {method: "POST", body: new Uint8Array([65, 66])})).text();
	    log.push(bb);
	    let s = await fetch("/status");
	    log.push(s.status + " " + s.ok + " " + await s.text());
	    let rd = await fetch("/redirect");
	    log.push(rd.redirected + " " + rd.url.endsWith("/text"));
	    try { await fetch("/redirect", {redirect: "error"}) } catch (e) { log.push("rerr:" + e.name) }
	    let man = await fetch("/redirect", {redirect: "manual"});
	    log.push(man.type + man.status);
	    let req = new Request("/echo", {method: "POST", body: "via request"});
	    log.push(await (await fetch(req)).text());
	    try { await fetch("http://[bad") } catch (e) { log.push("bad:" + e.name) }
	    try { await fetch("/x", {method: "GET", body: "no"}) } catch (e) { log.push("get-body:" + e.name) }
	    let d = await fetch("data:text/plain;base64,aGVsbG8=");
	    log.push(d.type + ":" + d.headers.get("content-type") + ":" + await d.text());
	    try { await fetch("file:///etc/passwd") } catch (e) { log.push("file:" + e.name) }
	    let head = await fetch("/text", {method: "HEAD"});
	    log.push("head:" + (await head.text()).length);
	    done = true;
	  })().catch(e => { log.push("ERR " + e); done = true; });`)
	waitDone(t, e)
	want := []string{
		"200 true basic /text",
		"yes text/plain; charset=utf-8 false",
		"hello world",
		"42é",
		"0,1,2,255",
		"4application/octet-stream",
		`POST|application/json|t1|{"a":1}`,
		"mp:true",
		"PUT|application/x-www-form-urlencoded;charset=UTF-8||x=1+2",
		"POST|||AB",
		"404 false missing",
		"true true",
		"rerr:TypeError",
		"opaqueredirect0",
		"POST|text/plain;charset=UTF-8||via request",
		"bad:TypeError",
		"get-body:TypeError",
		"basic:text/plain:hello",
		"file:TypeError",
		"head:0",
	}
	v, _ := e.W.Eval(`JSON.stringify(log)`)
	got := v.Export().(string)
	for _, w := range want {
		if !strings.Contains(got, fmt.Sprintf("%q", w)) {
			t.Errorf("missing %q in %s", w, got)
		}
	}
}

func TestNetFetchAbort(t *testing.T) {
	srv := newNetServer(t)
	e := netEnv(t, srv.URL+"/", "")
	start := time.Now()
	e.Run(`
	  var log = [], done = false;
	  var ac = new AbortController();
	  fetch("/slow", {signal: ac.signal}).then(() => log.push("resolved"), e => { log.push(e.name); done = true; });
	  setTimeout(() => ac.abort(), 0);
	  fetch("/text", {signal: AbortSignal.abort("why")}).catch(e => log.push("pre:" + e));
	  var ac2 = new AbortController();
	  fetch("/slow", {signal: ac2.signal}).catch(e => log.push("custom:" + e.message));
	  ac2.abort(new Error("mine"));
	`)
	e.Advance(time.Millisecond)
	waitDone(t, e)
	if time.Since(start) > 2*time.Second {
		t.Errorf("abort took too long")
	}
	e.Expect(`log.sort().join()`, "AbortError,custom:mine,pre:why")
}

func TestNetFetchCORS(t *testing.T) {
	same := newNetServer(t)
	other := newNetServer(t)
	e := netEnv(t, same.URL+"/", "")
	e.Run(fmt.Sprintf(`var O = %q;`, other.URL))
	e.Run(`
	  var log = [], done = false;
	  (async () => {
	    let r = await fetch(O + "/cors/allow");
	    log.push("allow:" + r.type + ":" + (await r.text()) + ":" + r.headers.get("x-hidden") + ":" + r.headers.get("x-exposed") + ":" + r.headers.get("content-type"));
	    try { await fetch(O + "/cors/deny"); log.push("deny:no-error") } catch (e) { log.push("deny:" + e.name + ":" + e.message) }
	    let o = await fetch(O + "/cors/deny", {mode: "no-cors"});
	    log.push("opaque:" + o.type + ":" + o.status + ":" + (await o.text()) + ":" + [...o.headers].length);
	    try { await fetch(O + "/cors/allow", {mode: "same-origin"}) } catch (e) { log.push("same-origin:" + e.name) }
	    try { await fetch(O + "/cors/star", {credentials: "include"}) } catch (e) { log.push("star-creds:" + e.name) }
	    let c = await fetch(O + "/cors/creds", {credentials: "include"});
	    log.push("creds:" + await c.text());
	    let p = await fetch(O + "/cors/preflight", {method: "PUT", headers: {"X-Test": "pt"}});
	    log.push("preflight:" + await p.text());
	    try { await fetch(O + "/cors/preflight", {method: "PATCH"}) } catch (e) { log.push("pf-deny:" + e.name) }
	    try { await fetch(O + "/cors/allow", {headers: {"X-Other": "1"}}) } catch (e) { log.push("pf-fail:" + e.name) }
	    done = true;
	  })().catch(e => { log.push("ERR " + e); done = true; });`)
	waitDone(t, e)
	e.Expect(`log.join("\n")`, strings.Join([]string{
		"allow:cors:cors ok:null:2:text/plain; charset=utf-8",
		"deny:TypeError:Failed to fetch",
		"opaque:opaque:0::0",
		"same-origin:TypeError",
		"star-creds:TypeError",
		"creds:creds ok",
		"preflight:pf:PUT:pt",
		"pf-deny:TypeError",
		"pf-fail:TypeError",
	}, "\n"))
	reqs := strings.Join(other.requests(), "\n")
	if !strings.Contains(reqs, "GET /cors/allow origin="+same.URL) {
		t.Errorf("Origin header not sent: %s", reqs)
	}
	if !strings.Contains(reqs, "OPTIONS /cors/preflight") || !strings.Contains(reqs, "PUT /cors/preflight") {
		t.Errorf("preflight not performed: %s", reqs)
	}
	if strings.Contains(reqs, "PATCH /cors/preflight") {
		t.Errorf("request sent despite failed preflight: %s", reqs)
	}
	if strings.Contains(reqs, "GET /cors/allow origin="+same.URL+" cookie=x") {
		t.Errorf("unexpected cookie")
	}
}

func TestNetFetchCookies(t *testing.T) {
	srv := newNetServer(t)
	e := netEnv(t, srv.URL+"/", "")
	e.Run(`var done = false; fetch("/setcookie").then(() => fetch("/text")).then(() => fetch("/text", {credentials: "omit"})).then(() => done = true)`)
	waitDone(t, e)
	reqs := srv.requests()
	if len(reqs) != 3 || !strings.HasSuffix(reqs[1], "cookie=c=v") || !strings.HasSuffix(reqs[2], "cookie=") {
		t.Errorf("cookies: %q", reqs)
	}
}

func TestNetBlobURL(t *testing.T) {
	e := netEnv(t, "http://example.test/", "")
	e.Run(`
	  var log = [], done = false;
	  var u = URL.createObjectURL(new Blob(["blob body"], {type: "text/x-test"}));
	  log.push(u.startsWith("blob:http://example.test/"));
	  (async () => {
	    let r = await fetch(u);
	    log.push(r.status + ":" + r.headers.get("content-type") + ":" + await r.text());
	    let x = new XMLHttpRequest(); x.open("GET", u, false); x.send(); log.push("xhr:" + x.responseText);
	    URL.revokeObjectURL(u);
	    try { await fetch(u) } catch (e) { log.push("revoked:" + e.name) }
	    done = true;
	  })().catch(e => { log.push("ERR " + e); done = true; });`)
	waitDone(t, e)
	e.Expect(`log.join("|")`, "true|200:text/x-test:blob body|xhr:blob body|revoked:TypeError")
	// another origin cannot read it
	e.Run(`var u2 = URL.createObjectURL(new Blob(["secret"]))`)
	v, _ := e.W.Eval("u2")
	e2 := netEnv(t, "http://other.test/", "")
	e2.Run(fmt.Sprintf(`var done = false, res = ""; fetch(%q).then(r => r.text()).then(t => {res = t; done = true}, e => {res = e.name; done = true})`, v.Export()))
	waitDone(t, e2)
	e2.Expect("res", "TypeError")
}

func TestNetXHRAsync(t *testing.T) {
	srv := newNetServer(t)
	e := netEnv(t, srv.URL+"/", "")
	e.Run(`
	  var log = [], done = false;
	  var x = new XMLHttpRequest();
	  log.push("rs:" + x.readyState);
	  x.onreadystatechange = () => log.push("rsc" + x.readyState);
	  ["loadstart","progress","load","loadend","error","abort"].forEach(t => x.addEventListener(t, ev => log.push(t + (t === "progress" ? ":" + ev.loaded + "/" + ev.total + ":" + ev.lengthComputable : ""))));
	  x.upload.onloadstart = () => log.push("up-loadstart");
	  x.upload.onload = () => log.push("up-load");
	  x.upload.onloadend = () => log.push("up-loadend");
	  x.open("POST", "/echo");
	  x.setRequestHeader("X-Test", "a");
	  x.setRequestHeader("x-test", "b");
	  x.setRequestHeader("Cookie", "evil");
	  x.send("payload");
	  log.push("sent");
	  x.onloadend = () => {
	    log.push("status:" + x.status + ":" + x.statusText + ":" + x.responseText + ":" + x.getResponseHeader("content-type") + ":" + x.responseURL.endsWith("/echo"));
	    log.push("all:" + JSON.stringify(x.getAllResponseHeaders().split("\r\n").filter(l => l.startsWith("content-type"))));
	    done = true;
	  };`)
	waitDone(t, e)
	e.Expect(`log.join("|")`, "rs:0|rsc1|loadstart|up-loadstart|sent|up-load|up-loadend|rsc2|rsc3|progress:42/42:true|rsc4|load|loadend|status:200:OK:POST|text/plain;charset=UTF-8|a, b|payload:text/plain:true|all:[\"content-type: text/plain\"]")
}

func TestNetXHRResponseTypes(t *testing.T) {
	srv := newNetServer(t)
	e := netEnv(t, srv.URL+"/", "")
	e.Run(`
	  var log = [], done = false;
	  function get(url, type) {
	    return new Promise((res, rej) => {
	      const x = new XMLHttpRequest();
	      x.open("GET", url);
	      if (type) x.responseType = type;
	      x.onload = () => res(x);
	      x.onerror = () => rej(new Error("xhr error"));
	      x.send();
	    });
	  }
	  (async () => {
	    let x = await get("/json", "json"); log.push("json:" + x.response.n);
	    x = await get("/bin", "arraybuffer"); log.push("ab:" + new Uint8Array(x.response)[3] + ":" + (x.response === x.response));
	    x = await get("/bin", "blob"); log.push("blob:" + x.response.size + ":" + x.response.type);
	    x = await get("/xml", ""); log.push("xml:" + x.responseXML.getElementById("a").textContent + ":" + x.responseXML.documentElement.nodeName);
	    x = await get("/html", "document"); log.push("html:" + x.response.getElementById("p").textContent + ":" + x.response.title);
	    x = await get("/html", ""); log.push("html-empty:" + x.responseXML);
	    x = await get("/latin1", "text"); log.push("latin1:" + x.response);
	    x = await get("/bin", "arraybuffer"); try { x.responseText } catch (e) { log.push("rt:" + e.name) }
	    const y = new XMLHttpRequest(); y.open("GET", "/latin1"); y.overrideMimeType("text/plain; charset=utf-8"); 
	    await new Promise(r => { y.onload = r; y.send(); }); log.push("override:" + y.responseText.length);
	    x = await get("/json", "json"); 
	    const z = new XMLHttpRequest(); z.open("GET", "/text"); z.responseType = "json"; await new Promise(r => { z.onload = r; z.send(); }); log.push("badjson:" + z.response);
	    done = true;
	  })().catch(e => { log.push("ERR " + e); done = true; });`)
	waitDone(t, e)
	e.Expect(`log.join("|")`, "json:42|ab:255:true|blob:4:application/octet-stream|xml:x:root|html:para:T|html-empty:null|latin1:café|rt:InvalidStateError|override:4|badjson:null")
}

func TestNetXHRSync(t *testing.T) {
	srv := newNetServer(t)
	other := newNetServer(t)
	e := netEnv(t, srv.URL+"/", "")
	e.Run(fmt.Sprintf(`var O = %q;`, other.URL))
	e.Expect(`var log = []; var x = new XMLHttpRequest(); x.onreadystatechange = () => log.push(x.readyState); x.onload = () => log.push("load");
	  x.open("GET", "/text", false); x.send(); log.join() + ":" + x.status + ":" + x.responseText`, "1,4,load:200:hello world")
	e.Expect(`var x2 = new XMLHttpRequest(); x2.open("GET", O + "/cors/deny", false); (function(){try{x2.send()}catch(e){return e.name + ":" + x2.readyState + ":" + x2.status}})()`, "NetworkError:4:0")
	e.Expect(`var x3 = new XMLHttpRequest(); x3.open("GET", O + "/cors/allow", false); x3.send(); x3.responseText + ":" + x3.getResponseHeader("x-hidden") + ":" + x3.getResponseHeader("X-Exposed")`, "cors ok:null:2")
	e.Expect(`var x4 = new XMLHttpRequest(); x4.open("GET", "/text", false); (function(){try{x4.responseType = "json"}catch(e){return e.name}})()`, "InvalidAccessError")
	e.Expect(`var x5 = new XMLHttpRequest(); (function(){try{x5.send()}catch(e){return e.name}})()`, "InvalidStateError")
	e.Expect(`(function(){try{x5.open("GET", "http://[x")}catch(e){return e.name}})()`, "SyntaxError")
	e.Expect(`(function(){try{x5.open("CONNECT", "/")}catch(e){return e.name}})()`, "SecurityError")
}

func TestNetXHRAbortErrorTimeout(t *testing.T) {
	srv := newNetServer(t)
	e := netEnv(t, srv.URL+"/", "")
	e.Run(`
	  var log = [];
	  var x = new XMLHttpRequest();
	  x.onreadystatechange = () => log.push("rsc" + x.readyState);
	  ["abort","loadend","error","timeout","load"].forEach(t => x.addEventListener(t, () => log.push(t)));
	  x.open("GET", "/slow"); x.send(); x.abort();
	  log.push("after:" + x.readyState + ":" + x.status);
	`)
	e.Expect(`log.join()`, "rsc1,rsc4,abort,loadend,after:0:0")
	// network error
	e.Run(`
	  var elog = [], edone = false;
	  var y = new XMLHttpRequest();
	  y.onerror = (ev) => elog.push("error:" + ev.type + ":" + y.readyState + ":" + y.status);
	  y.onloadend = () => { elog.push("loadend"); edone = true; };
	  y.open("GET", "http://127.0.0.1:1/"); y.send();`)
	if !e.WaitJS(5*time.Second, "edone") {
		t.Fatal("no error event")
	}
	e.Expect(`elog.join()`, "error:error:4:0,loadend")
	// timeout (virtual clock)
	e.Run(`
	  var tlog = [];
	  var z = new XMLHttpRequest();
	  z.timeout = 50;
	  z.ontimeout = (ev) => tlog.push("timeout:" + z.readyState);
	  z.onloadend = () => tlog.push("loadend");
	  z.open("GET", "/slow"); z.send();`)
	e.Advance(60 * time.Millisecond)
	e.Expect(`tlog.join()`, "timeout:4,loadend")
}

func TestNetXHRUploadFormData(t *testing.T) {
	srv := newNetServer(t)
	e := netEnv(t, srv.URL+"/", `<form id=f><input name=a value="x y"><textarea name=t>1
2</textarea></form>`)
	e.Run(`var done = false, res; var x = new XMLHttpRequest(); x.open("POST", "/echo"); x.onload = () => { res = x.responseText; done = true }; x.send(new FormData(document.getElementById("f")));`)
	waitDone(t, e)
	v, _ := e.W.Eval("res")
	s := v.Export().(string)
	if !strings.Contains(s, "multipart/form-data; boundary=") || !strings.Contains(s, "name=\"a\"\r\n\r\nx y\r\n") || !strings.Contains(s, "1\r\n2") {
		t.Errorf("multipart body: %q", s)
	}
}

func TestNetWebSocket(t *testing.T) {
	codec := websocket.Codec{
		Marshal: func(v interface{}) ([]byte, byte, error) {
			m := v.(wsMsg)
			return m.data, m.typ, nil
		},
		Unmarshal: func(data []byte, typ byte, v interface{}) error {
			m := v.(*wsMsg)
			m.data, m.typ = append([]byte(nil), data...), typ
			return nil
		},
	}
	mux := http.NewServeMux()
	mux.Handle("/echo", websocket.Server{
		Handshake: func(cfg *websocket.Config, r *http.Request) error {
			for _, p := range cfg.Protocol {
				if p == "chat" {
					cfg.Protocol = []string{"chat"}
					return nil
				}
			}
			cfg.Protocol = nil
			return nil
		},
		Handler: func(c *websocket.Conn) {
			for {
				var m wsMsg
				if err := codec.Receive(c, &m); err != nil {
					c.Close() // sends a close frame (1000)
					return
				}
				if m.typ == websocket.TextFrame {
					m.data = append([]byte("echo:"), m.data...)
				}
				if string(m.data) == "echo:bye" {
					c.Close()
					return
				}
				codec.Send(c, m)
			}
		},
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()
	e := netEnv(t, srv.URL+"/", "")
	wsURL := "ws" + strings.TrimPrefix(srv.URL, "http")
	e.Run(fmt.Sprintf(`var WSU = %q;`, wsURL))
	e.Run(`
	  var log = [], done = false;
	  var ws = new WebSocket(WSU + "/echo", ["x", "chat"]);
	  log.push("state:" + ws.readyState);
	  try { ws.send("early") } catch (e) { log.push("early:" + e.name) }
	  ws.binaryType = "arraybuffer";
	  ws.onopen = () => { log.push("open:" + ws.protocol + ":" + ws.readyState); ws.send("hi"); ws.send(new Uint8Array([1, 2, 3])); };
	  ws.onmessage = (ev) => {
	    if (typeof ev.data === "string") { log.push("text:" + ev.data + ":" + (ev instanceof MessageEvent) + ":" + (ev.origin === WSU)); }
	    else { log.push("bin:" + new Uint8Array(ev.data).join(",")); ws.close(1000, "done"); log.push("closing:" + ws.readyState); }
	  };
	  ws.onerror = () => log.push("error");
	  ws.onclose = (ev) => { log.push("close:" + ev.wasClean + ":" + ev.code + ":" + ws.readyState); done = true; };
	`)
	waitDone(t, e)
	e.Expect(`log.join("|")`, "state:0|early:InvalidStateError|open:chat:1|text:echo:hi:true:true|bin:1,2,3|closing:2|close:true:1000:3")
	// server closes abruptly
	e.Run(`var done2 = false, log2 = []; var w2 = new WebSocket(WSU + "/echo"); w2.onopen = () => w2.send("bye"); w2.onclose = (ev) => { log2.push(ev.code + ":" + w2.protocol); done2 = true; };`)
	if !e.WaitJS(5*time.Second, "done2") {
		t.Fatal("no close")
	}
	e.Expect(`log2.join()`, "1000:")
	// handshake failure
	e.Run(`var done3 = false, log3 = []; var w3 = new WebSocket(WSU + "/nope"); w3.onerror = () => log3.push("error"); w3.onclose = (ev) => { log3.push("close:" + ev.wasClean + ":" + ev.code); done3 = true; };`)
	if !e.WaitJS(5*time.Second, "done3") {
		t.Fatal("no close for failed handshake")
	}
	e.Expect(`log3.join()`, "error,close:false:1006")
	e.Expect(`(function(){try{new WebSocket("ftp://x/")}catch(e){return e.name}})()`, "SyntaxError")
	e.Expect(`(function(){try{new WebSocket("ws://x/#f")}catch(e){return e.name}})()`, "SyntaxError")
	e.Expect(`(function(){try{new WebSocket("ws://x/", ["a", "a"])}catch(e){return e.name}})()`, "SyntaxError")
	e.Expect(`(function(){try{ws.close(1001)}catch(e){return e.name}})()`, "InvalidAccessError")
}

type wsMsg struct {
	data []byte
	typ  byte
}

func TestNetURLSearchParamsInit(t *testing.T) {
	e := netEnv(t, "", "")
	e.Expect(`[...new URLSearchParams({"\uD835x": "1", "xx": "2", "\uD83Dx": "3"})].join("|")`, "\uFFFDx,3|xx,2")
	e.Expect(`var p = new URLSearchParams("a=b"); p[Symbol.iterator] = function*(){ yield ["c", "d"]; }; new URLSearchParams(p).toString()`, "c=d")
	e.Expect(`var u = new URL("sc:space    #f"); u.searchParams.delete("x"); u.href`, "sc:space   %20#f")
	e.Expect(`var u2 = new URL("https://h/?a"); u2.search = "\ttest"; [...u2.searchParams.keys()].join()`, "test")
	e.Expect(`var bu = URL.createObjectURL(new Blob(["x"])); new URL(bu).origin === location.origin`, "true")
}

// TestNetHyperlinkDecomposition: a/area URL decomposition reads and
// writes the WHATWG URL record of the href (shared parser with URL).
func TestNetHyperlinkDecomposition(t *testing.T) {
	e := netEnv(t, "http://example.test/dir/page.html", "")
	e.Run(`function A(h){var a=document.createElement("a");a.href=h;return a}`)
	cases := []struct{ expr, want string }{
		{`A("https://test:@test").href`, "https://test@test/"},
		{`A("x?a b#c d").href`, "http://example.test/dir/x?a%20b#c%20d"},
		{`A("http://h/a|b^{}").pathname`, "/a|b%5E%7B%7D"},
		{`A("#\u0001x").hash`, "#%01x"},
		{`var a=A("http://h.test/p?x#y"); a.protocol="https"; a.host="o.test:81"; a.pathname="a b/../c"; a.search="z=1 2"; a.hash="h h"; a.href`, "https://o.test:81/c?z=1%202#h%20h"},
		{`var b=A("http://[::1"); b.hostname="x"; b.getAttribute("href") + "|" + b.protocol + "|" + b.host`, "http://[::1|:|"},
		{`A("http://a.b.c.XN--pokxncvks/").host`, "a.b.c.xn--pokxncvks"},
		{`A("file://localhost/C|/x").href`, "file:///C:/x"},
		{`A("blob:https://a.test/u").origin`, "https://a.test"},
		{`(function(){try{open("http://[::1")}catch(e){return e.name}})()`, "SyntaxError"},
		{`webkitURL === URL`, "true"},
	}
	for _, c := range cases {
		e.Expect(c.expr, c.want)
	}
}

// TestNetBaseElementWHATWG: <base href> is parsed by the URL parser, also
// for non-special bases net/url cannot represent.
func TestNetBaseElementWHATWG(t *testing.T) {
	e := netEnv(t, "http://example.test/", `<!doctype html><base href="a://"><a id=x href="t.html">x</a>`)
	e.Expect(`document.getElementById("x").href`, "a:///t.html")
	e2 := netEnv(t, "http://example.test/", `<!doctype html><base href="non-spec:/..//p"><a id=x href="">x</a>`)
	e2.Expect(`document.getElementById("x").href`, "non-spec:/.//p")
}

// TestNetDocURLNeverFallsBack (URL review H3, M2): the window's document
// URL is read with the browser's URL parser; a document URL that does not
// parse never turns into about:blank (a secure context).
func TestNetDocURLNeverFallsBack(t *testing.T) {
	e := netEnv(t, "http://example.test/", "")
	for _, s := range []string{
		"data:text/html,\x01<script>1</script>", // raw control byte (older data: URLs)
		"http://a%7Bb%7D/p",                     // net/url's serialization of host a{b}
		"not a url",
	} {
		e.W.Document().URL = s
		e.Expect(`isSecureContext + "|" + (location.href === "about:blank")`, "false|false")
	}
	e.W.Document().URL = "http://a%7Bb%7D/p"
	e.Expect(`location.hostname`, "a{b}")
	e.W.Document().URL = "https://example.test/"
	e.Expect(`isSecureContext`, "true")
}

// TestNetSearchParamsURLLimit (URL review M8): URLSearchParams of a URL
// cannot make its href longer than the URL parser accepts.
func TestNetSearchParamsURLLimit(t *testing.T) {
	e := netEnv(t, "http://example.test/", "")
	e.Expect(`var u = new URL("https://h.test/"), big = "x".repeat(3 << 20), r = [];
		for (var i = 0; i < 4; i++) { try { u.searchParams.append("a", big); r.push("ok") } catch (e) { r.push(e.name) } }
		try { u.searchParams.set("b", big + big) } catch (e) { r.push(e.name) }
		r.join() + "|" + u.searchParams.size + "|" + (URL.parse(u.href) !== null) + "|" + (u.href.length < (8 << 20))`,
		"ok,ok,RangeError,RangeError,RangeError|2|true|true")
	e.Expect(`var q = new URLSearchParams("b=1&\u00e9=2&a=3&b=0&\ud83d\ude00=4&\uffff=5"); q.sort(); q.toString()`,
		"a=3&b=1&b=0&%C3%A9=2&%F0%9F%98%80=4&%EF%BF%BF=5")
}
