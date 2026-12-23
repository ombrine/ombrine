package webapi_test

import "testing"

// DataTransfer.items: string items over the data store (editors walk
// clipboardData.items looking for images before reading text).
func TestDataTransferItems(t *testing.T) {
	e := newEnv(t, ``)
	check(t, e,
		`var d = new DataTransfer(); d.setData('text/plain', 'a'); d.items.length + ':' + d.items[0].kind + ':' + d.items[0].type + ':' + (d.items === d.items) + ':' + (d.items[0] instanceof DataTransferItem)`, "1:string:text/plain:true:true",
		`d.items.add('<b>b</b>', 'text/html').type + ':' + d.types.join() + ':' + d.getData('text/html')`, "text/html:text/plain,text/html:<b>b</b>",
		`(function(){ try { d.items.add('x', 'text/plain') } catch (e) { return e.name } })()`, "NotSupportedError",
		`String(d.items.add({}))`, "null",
		`[...d.items].map(function(i){ return i.type }).join() + ':' + d.items[0].getAsFile()`, "text/plain,text/html:null",
		`d.items.remove(0); d.types.join() + ':' + d.items.length`, "text/html:1",
		`var got; d.items[0].getAsString(function(s){ got = s }); String(got)`, "undefined",
		`d.items.clear(); d.types.length + ':' + d.items.length`, "0:0",
	)
	e.RunTasks()
	check(t, e, `String(got)`, "<b>b</b>") // the data as it was when getAsString was called
	noErrors(t, e)
}

// Without an editing host the editing commands are unsupported by the
// test host (the engine implements EditCommandHost).
func TestExecCommandWithoutEditingHost(t *testing.T) {
	e := newEnv(t, `<div id=d contenteditable>x</div>`)
	check(t, e,
		`document.execCommand('insertText', false, 'y') + ':' + document.queryCommandSupported('insertText') + ':' + d.textContent`, "false:false:x",
	)
	noErrors(t, e)
}
