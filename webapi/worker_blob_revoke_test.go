package webapi_test

import "testing"

// new Worker(blobURL) followed at once by URL.revokeObjectURL (the MDN
// idiom; apnews) still runs the worker: the URL keeps its blob entry.
func TestWorkerBlobRevokedRightAfter(t *testing.T) {
	s := newWorkerServer(t, map[string]string{})
	e := workerEnv(t, s)
	e.Run(`var log = [];
var u = URL.createObjectURL(new Blob(["postMessage('worker-ok')"], {type: "text/javascript"}));
var b = new Worker(u); URL.revokeObjectURL(u);
b.onmessage = function(e) { log.push(e.data) }; b.onerror = function() { log.push('error') };`)
	if got := waitLog(t, e, 1); got != "worker-ok" {
		t.Errorf("got %s", got)
	}
}
