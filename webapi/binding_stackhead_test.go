package webapi_test

import (
	"testing"

	"browser/netload"
	"browser/webapi"
	"browser/webapi/webapitest"
)

// TestBindingErrorStackHead checks the first line of the stack of the
// errors bindings throw, as measured in Chromium 156: a TypeError's stack
// shows its message without the "Failed to execute ..." context (thrown or
// rejecting a promise), a DOMException the platform throws has an own
// "stack" starting with the whole message, one made by script has none.
func TestBindingErrorStackHead(t *testing.T) {
	e := secureEnv(t, `<p>x</p>`)
	check(t, e,
		`(function(){ try { document.dispatchEvent() } catch (e) { return [e.message, e.stack.split('\n')[0], Object.getOwnPropertyNames(e).join('|')].join(' # ') } })()`,
		"Failed to execute 'dispatchEvent' on 'EventTarget': 1 argument required, but only 0 present. # TypeError: 1 argument required, but only 0 present. # stack|message",
		`(function(){ try { document.createElement('a b') } catch (e) { return [e.stack.split('\n')[0], Object.getOwnPropertyNames(e).join('|')].join(' # ') } })()`,
		"InvalidCharacterError: Failed to execute 'createElement' on 'Document': The tag name provided ('a b') is not a valid name. # stack",
		`var d = new DOMException('m', 'X'); [String(d.stack), 'stack' in d, Object.getOwnPropertyNames(d).length].join()`,
		"undefined,false,0",
	)
	ec := webapitest.New(t, `<p>x</p>`, webapitest.Options{URL: "https://example.test/", Window: webapi.Options{UserAgent: netload.ChromeUA("linux")}})
	ec.Run(`var rej = ''; navigator.userAgentData.getHighEntropyValues.call({}).catch(function(e){ rej = e.message + ' # ' + e.stack.split('\n')[0] })`)
	ec.RunTasks()
	check(t, ec, `rej`, "Failed to execute 'getHighEntropyValues' on 'NavigatorUAData': Illegal invocation # TypeError: Illegal invocation")
}
