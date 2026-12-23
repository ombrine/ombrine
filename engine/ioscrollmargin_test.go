package engine

import "testing"

// TestWebIntersectionObserverScrollMargin: scrollMargin expands the
// scrollport of a scroll container root and of the scroll containers
// between the targets and the implicit root, which clip the targets
// (rows of 50px in 400px scrollers, scrollMargin 100px: rows 0-10 touch
// [-100, 500]).
func TestWebIntersectionObserverScrollMargin(t *testing.T) {
	s := newServer(t, map[string]string{
		"/p": `<!DOCTYPE html><style>body{margin:0}.sc{height:400px;overflow:auto;position:absolute;top:0;width:300px}
.row{height:50px}</style>
<div class=sc id=a></div><div class=sc id=b style="left:320px"></div>
<div class=sc id=c style="left:640px;overflow:hidden"></div><script>
var counts = {a: 0, b: 0, c: 0};
function fill(id, root, margin) {
  var sc = document.getElementById(id);
  for (var i = 0; i < 40; i++) { var r = document.createElement('div'); r.className = 'row'; sc.appendChild(r) }
  var io = new IntersectionObserver(function (es) {
    es.forEach(function (e) { if (e.isIntersecting) counts[id]++ });
  }, {root: root, scrollMargin: margin});
  [].forEach.call(sc.children, function (r) { io.observe(r) });
  return io;
}
var ioA = fill('a', null, '100px');
fill('b', document.getElementById('b'), '10%');
fill('c', null, '100px');
requestAnimationFrame(function () { requestAnimationFrame(function () {
  console.log('counts:' + counts.a + ',' + counts.b + ',' + counts.c + ':' + ioA.scrollMargin + ':' + ('scrollMargin' in IntersectionObserver.prototype));
}) });
</script>`,
	})
	tp := newWebPage(t)
	tp.load(s.URL + "/p")
	// a: 100px around the scrollport, rows 0-10; b: 10% of 400px, rows 0-8;
	// c: overflow:hidden is a scroll container too (rows 0-10)
	tp.waitFor("counts", func(d *Doc) bool { return len(tp.logs.get("log counts:")) > 0 })
	if got := tp.logs.get("log counts:")[0]; got != "11,9,11:100px 100px 100px 100px:true" {
		t.Errorf("counts %s, want 11,9,11:100px 100px 100px 100px:true", got)
	}
}
