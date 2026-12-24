package engine

import (
	"net/http"
	"testing"
)

// TestWebCodecsFrameProvenance: VideoFrames are always origin-clean, so
// building one from a tainted image or canvas is a SecurityError, while
// same-origin and CORS-approved images work.
func TestWebCodecsFrameProvenance(t *testing.T) {
	s := newSecSites(t, map[string]secRoute{
		"A/same.png":  {png: true},
		"B/plain.png": {png: true},
		"B/cors.png":  {png: true, hdr: map[string]string{"Access-Control-Allow-Origin": "*"}},
		"A/": {body: `<script>
function probe(name, src, co) {
  var im = new Image();
  if (co) im.crossOrigin = co;
  im.onload = function(){
    var r;
    try { var f = new VideoFrame(im, {timestamp: 0}); r = f.codedWidth + 'x' + f.codedHeight; f.close(); } catch (e) { r = e.name }
    console.log(name + ':' + r);
    var c = document.createElement('canvas'); c.width = c.height = 1;
    c.getContext('2d').drawImage(im, 0, 0);
    try { new VideoFrame(c, {timestamp: 0}).close(); console.log(name + '-CANVAS:clean') } catch (e) { console.log(name + '-CANVAS:' + e.name) }
  };
  im.onerror = function(){ console.log(name + ':error') };
  im.src = src;
}
probe('SAME', '/same.png');
probe('PLAIN', '{B}/plain.png');
probe('CORS', '{B}/cors.png', 'anonymous');
</script>`},
	})
	tp := newWebPage(t)
	tp.load(s.A.URL + "/")
	for _, w := range []string{"SAME:1x1", "SAME-CANVAS:clean", "PLAIN:SecurityError", "PLAIN-CANVAS:SecurityError", "CORS:1x1", "CORS-CANVAS:clean"} {
		if !waitLog(tp, w) {
			t.Errorf("missing %q in %v", w, tp.logs.get(""))
		}
	}
	_ = http.StatusOK
}
