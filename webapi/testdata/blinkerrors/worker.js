importScripts('prelude.js');
onmessage = async function(ev){
  var out = {};
  for (var i = 0; i < ev.data.length; i++) {
    var id = ev.data[i][0], src = ev.data[i][1];
    var r; try { r = await runCase(src); } catch (e) { r = ['runner-error ' + e, '']; }
    out['w.' + id] = {src: src, r: r[0], st: r[1]};
  }
  try { out.sweep = await receiverSweep(); } catch (e) { out.sweep = {ERROR: String(e)}; }
  postMessage(out);
};
