package webapi_test

import (
	"fmt"
	"image"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"browser/netload"
	"browser/webapi/webapitest"
)

// formsEnv creates a test environment and exposes elements with an id as
// globals (window named access is not under test here).
func formsEnv(t *testing.T, src string, opts ...webapitest.Options) *webapitest.Env {
	e := webapitest.New(t, src, opts...)
	e.Run(`document.querySelectorAll('[id]').forEach(function(el){ window[el.id] = el })`)
	return e
}

func formsNoErrors(t *testing.T, e *webapitest.Env) {
	t.Helper()
	if errs := e.Errors(); len(errs) > 0 {
		t.Errorf("console errors:\n%s", strings.Join(errs, "\n"))
	}
}

func TestFormsInputValues(t *testing.T) {
	e := formsEnv(t, `<!doctype html><body>
<input id=t value="a&#10;b">
<input id=c type=checkbox>
<input id=cv type=checkbox value=yes>
<input id=n type=number value="12">
<input id=r type=range>
<input id=r2 type=range min=0 max=1000 value=700>
<input id=col type=color value="#FFAA00">
<input id=h type=hidden value=hv>
<input id=f type=file>
<input id=em type=email multiple value=" a@b.c , d@e.f ">
<input id=dt type=datetime-local value="2020-01-02 03:04:00">
</body>`)
	e.Expect(`t.value`, "ab")
	e.Expect(`t.value = 'x\ny'; t.value + ':' + t.defaultValue`, "xy:a\nb")
	e.Expect(`c.value + ':' + cv.value`, "on:yes")
	e.Expect(`c.checked = true; c.checked + ':' + c.defaultChecked`, "true:false")
	e.Expect(`c.indeterminate = true; c.indeterminate`, "true")
	e.Expect(`n.value = 'abc'; n.value`, "")
	e.Expect(`n.value = '1e3'; n.value`, "1e3")
	e.Expect(`n.value = '5.'; n.value`, "")
	e.Expect(`r.value`, "50")
	e.Expect(`r2.value`, "700")
	e.Expect(`r2.value = '5000'; r2.value`, "1000")
	e.Expect(`r.value = '33.3'; r.value`, "33")
	e.Expect(`col.value`, "#ffaa00")
	e.Expect(`col.value = 'red'; col.value`, "#000000")
	e.Expect(`h.value = 'z'; h.value + h.getAttribute('value')`, "zz")
	e.Expect(`f.value`, "")
	e.Expect(`(function(){ try { f.value = 'x'; return 'no' } catch (e) { return e.name } })()`, "InvalidStateError")
	e.Expect(`f.files.length + ':' + (f.files instanceof FileList) + ':' + t.files`, "0:true:null")
	e.Expect(`em.value`, "a@b.c,d@e.f")
	e.Expect(`dt.value`, "2020-01-02T03:04")
	e.Expect(`t.type = 'bogus'; t.type`, "text")
	e.Expect(`t.form`, "null")
	formsNoErrors(t, e)
}

func TestFormsRadioGroups(t *testing.T) {
	e := formsEnv(t, `<!doctype html><form id=f>
<input type=radio name=g value=a id=a checked>
<input type=radio name=g value=b id=b>
<input type=radio name=g value=c id=c>
</form><input type=radio name=g id=o checked>`)
	e.Expect(`b.checked = true; [a.checked, b.checked, c.checked, o.checked].join()`, "false,true,false,true")
	e.Expect(`c.click(); [a.checked, b.checked, c.checked].join()`, "false,false,true")
	e.Expect(`f.elements.g instanceof RadioNodeList`, "true")
	e.Expect(`f.elements.g.value`, "c")
	e.Expect(`f.elements.g.value = 'a'; a.checked + ':' + f.elements.g.length`, "true:3")
	e.Expect(`f.g === f.elements.namedItem('g')`, "true")
	formsNoErrors(t, e)
}

func TestFormsSelectOptions(t *testing.T) {
	e := formsEnv(t, `<!doctype html><select id=s>
<option>A</option><option value=bv selected>B</option><optgroup label=g><option id=oc>C</option></optgroup>
</select><select id=m multiple><option>1<option selected>2<option selected>3</select>`)
	e.Expect(`s.length + ':' + s.selectedIndex + ':' + s.value + ':' + s.type`, "3:1:bv:select-one")
	e.Expect(`s.options === s.options`, "true")
	e.Expect(`s.options[2].text + s[2].index + oc.index`, "C22")
	e.Expect(`s.selectedIndex = 2; s.value + ':' + s.selectedOptions.length + ':' + s.selectedOptions[0].id`, "C:1:oc")
	e.Expect(`s.value = 'A'; s.selectedIndex`, "0")
	e.Expect(`m.type + ':' + m.selectedOptions.length + ':' + m.value`, "select-multiple:2:2")
	e.Expect(`var o = new Option('Dee', 'dv', true, true); [o instanceof HTMLOptionElement, o.text, o.value, o.defaultSelected, o.selected, Option.name, Object.getPrototypeOf(o) === HTMLOptionElement.prototype].join()`,
		"true,Dee,dv,true,true,Option,true")
	e.Expect(`s.add(o); s.length + ':' + s.value + ':' + o.index`, "4:dv:3")
	e.Expect(`s.add(new Option('Zero'), 0); s.options[0].text + ':' + s.length`, "Zero:5")
	e.Expect(`s.add(new Option('Before C'), oc); oc.previousSibling.text`, "Before C")
	e.Expect(`s.remove(0); s.options[0].text`, "A")
	e.Expect(`s.options.remove(0); s.options[0].text`, "B")
	e.Expect(`s.options.length = 2; s.length`, "2")
	e.Expect(`s.options.length = 4; s.length + ':' + s.options[3].text`, "4:")
	e.Expect(`s[6] = new Option('six'); s.length + ':' + s.options[6].text`, "7:six")
	e.Expect(`s.options[0] = new Option('first'); s.options[0].text + ':' + s.length`, "first:7")
	e.Expect(`s.options[0] = null; s.length`, "6")
	e.Expect(`s.length = 0; s.length + ':' + s.selectedIndex`, "0:-1")
	e.Expect(`(function(){ try { s.add(s); } catch (e) { return e.name } })()`, "TypeError")
	e.Expect(`s.options.selectedIndex`, "-1")
	e.Expect(`typeof s.namedItem`, "function")
	e.Expect(`var dl = document.createElement('datalist'); dl.innerHTML = '<option>x<option>y'; dl.options.length`, "2")
	e.Expect(`var opt = document.createElement('option'); opt.textContent = '  a  b '; opt.label + '|' + opt.value + '|' + opt.text`, "a b|a b|a b")
	formsNoErrors(t, e)
}

func TestFormsElementsAndNamedAccess(t *testing.T) {
	e := formsEnv(t, `<!doctype html><form id=f action="/go">
<input name=user id=uid value=u1>
<input name=action value=x>
<input type=image name=img>
<fieldset id=fs><legend id=lg>L</legend><textarea name=ta>t</textarea><output id=out name=o>5</output></fieldset>
<img name=pic id=im>
</form><input form=f name=outside value=o>`)
	e.Expect(`f.elements.length + ':' + f.length`, "6:6")
	e.Expect(`f.elements[0] === uid && f[0] === uid`, "true")
	e.Expect(`f.user === uid && f.uid === uid && f.elements.user === uid`, "true")
	e.Expect(`f.outside.value`, "o")
	e.Expect(`f.action.tagName`, "INPUT")
	e.Expect(`f.pic === im`, "true")
	e.Expect(`f.img`, "undefined")
	e.Expect(`fs.elements.length + ':' + fs.type + ':' + (fs.form === f)`, "2:fieldset:true")
	e.Expect(`lg.form === f`, "true")
	e.Expect(`out.value + ':' + out.type + ':' + (out.form === f)`, "5:output:true")
	// past names map
	e.Expect(`var u = f.user; u.name = 'renamed'; f.user === uid`, "true")
	e.Expect(`Object.keys(f).indexOf('0') >= 0`, "true")
	e.Expect(`var g = document.createElement('form'); g.method = 'POST'; g.method + ':' + g.enctype`, "post:application/x-www-form-urlencoded")
	e.Expect(`var g2 = document.createElement('form'); g2.action`, "http://example.test/")
	e.Expect(`g2.action = 'x/y'; g2.action`, "http://example.test/x/y")
	formsNoErrors(t, e)
}

func TestFormsSubmitGET(t *testing.T) {
	e := formsEnv(t, `<!doctype html><form id=f action="/search?old=1#frag">
<input name=q value="a b&c=d~*é">
<input type=checkbox name=cb value=1 checked>
<input type=checkbox name=cb2 value=2>
<select name=s multiple><option selected>x<option selected>y<option>z</select>
<textarea name=ta>l1
l2</textarea>
<input name=dis value=v disabled>
<input type=submit name=go value=Go id=sub>
<button name=b2 value=bv id=b2>B</button>
</form>`)
	e.Run(`f.submit()`)
	e.RunTasks()
	if len(e.Navigations) != 1 {
		t.Fatalf("navigations: %v", e.Navigations)
	}
	want := "http://example.test/search?q=a+b%26c%3Dd%7E*%C3%A9&cb=1&s=x&s=y&ta=l1%0D%0Al2#frag"
	if got := e.Navigations[0].URL; got != want {
		t.Errorf("GET url\n got %s\nwant %s", got, want)
	}
	// Click on the submit button: submitter included, submit event fired.
	e.Run(`var log = []; f.addEventListener('submit', function(ev){ log.push('submit:' + (ev.submitter && ev.submitter.id) + ':' + (ev instanceof SubmitEvent)) });
	       f.addEventListener('formdata', function(ev){ log.push('formdata') });
	       b2.click();`)
	e.RunTasks()
	e.Expect(`log.join()`, "submit:b2:true,formdata")
	if len(e.Navigations) != 2 || !strings.Contains(e.Navigations[1].URL, "&b2=bv") || strings.Contains(e.Navigations[1].URL, "go=Go") {
		t.Errorf("button submission: %v", e.Navigations)
	}
	// Cancelled submit event: no navigation.
	e.Run(`f.onsubmit = function(ev){ ev.preventDefault() }; sub.click();`)
	e.RunTasks()
	if len(e.Navigations) != 2 {
		t.Errorf("cancelled submission navigated: %v", e.Navigations)
	}
	e.Run(`f.onsubmit = null`)
	// requestSubmit with submitter and formaction/formmethod overrides.
	e.Run(`sub.formAction = '/other'; f.requestSubmit(sub); f.requestSubmit(sub);`)
	e.RunTasks()
	if len(e.Navigations) != 3 || !strings.HasPrefix(e.Navigations[2].URL, "http://example.test/other?") || !strings.Contains(e.Navigations[2].URL, "go=Go") {
		t.Errorf("requestSubmit: %v", e.Navigations)
	}
	e.Expect(`log.filter(function(x){ return x.indexOf('submit') == 0 }).length`, "4")
	e.Expect(`(function(){ try { f.requestSubmit(document.createElement('input')) } catch (e) { return e.name } })()`, "TypeError")
	e.Expect(`(function(){ var b = document.createElement('button'); try { f.requestSubmit(b) } catch (e) { return e.name } })()`, "NotFoundError")
	formsNoErrors(t, e)
}

type formsPostHost struct {
	*webapitest.Host
	subs []string
}

func TestFormsSubmitPOSTAndDialog(t *testing.T) {
	e := formsEnv(t, `<!doctype html><form id=f method=post action="/p"><input name=a value="1 2"></form>
<dialog id=d><form method=dialog id=df><button id=ok value=yes>OK</button></form></dialog>`)
	e.Run(`f.submit()`)
	e.RunTasks()
	if len(e.Navigations) != 0 {
		t.Errorf("POST navigated: %v", e.Navigations)
	}
	if !strings.Contains(e.ConsoleText(), "POST") {
		t.Errorf("expected a console warning, got %q", e.ConsoleText())
	}
	e.Run(`var closes = 0; d.addEventListener('close', function(){ closes++ }); d.showModal();`)
	e.Expect(`d.open + ':' + (document.activeElement === ok)`, "true:true")
	e.Expect(`(function(){ try { d.show() } catch (e) { return e.name } })()`, "InvalidStateError")
	e.Run(`ok.click()`)
	e.Expect(`d.open + ':' + d.returnValue + ':' + closes`, "false:yes:0")
	e.RunTasks()
	e.Expect(`closes`, "1")
	e.Run(`d.show(); d.close('bye')`)
	e.RunTasks()
	e.Expect(`d.returnValue + ':' + closes`, "bye:2")
	e.Run(`d.show(); d.oncancel = function(ev){ ev.preventDefault() }; d.requestClose('x')`)
	e.Expect(`d.open`, "true")
	e.Run(`d.oncancel = null; d.requestClose('y')`)
	e.RunTasks()
	e.Expect(`d.open + d.returnValue + closes`, "falsey3")
	formsNoErrors(t, e)
}

func TestFormsJavascriptAction(t *testing.T) {
	e := formsEnv(t, `<!doctype html><form id=f action="javascript:window.ran = (window.ran||0) + 1"><input name=x></form>`)
	e.Run(`f.submit()`)
	e.Advance(time.Millisecond)
	e.Expect(`window.ran`, "1")
}

func TestFormsReset(t *testing.T) {
	e := formsEnv(t, `<!doctype html><form id=f>
<input id=t value=orig><input id=c type=checkbox checked><textarea id=ta>dv</textarea>
<select id=s><option>a<option selected>b</select><output id=o>od</output>
<input type=reset id=r></form>`)
	e.Run(`t.value = 'changed'; c.checked = false; ta.value = 'x'; s.selectedIndex = 0; o.value = 'ov';`)
	e.Expect(`t.value + c.checked + ta.value + s.value + o.value + o.defaultValue`, "changedfalsexaovod")
	e.Run(`var n = 0; f.onreset = function(ev){ n++; if (n == 1) ev.preventDefault() }; f.reset()`)
	e.Expect(`t.value`, "changed")
	e.Run(`r.click()`)
	e.Expect(`n + t.value + c.checked + ta.value + s.value + o.value`, "2origtruedvbod")
	formsNoErrors(t, e)
}

func TestFormsValidity(t *testing.T) {
	e := formsEnv(t, `<!doctype html><form id=f>
<input id=req required>
<input id=pat pattern="[a-z]+" value="abc">
<input id=em type=email value="not-an-email">
<input id=url type=url value="http://ok.test/">
<input id=num type=number min=1 max=10 step=2 value=4>
<input id=ml minlength=3 maxlength=5>
<input id=dis required disabled>
<input id=cb type=checkbox required>
<input type=radio name=r required id=r1><input type=radio name=r id=r2>
<select id=sel required><option value="">choose<option>x</select>
<textarea id=ta required></textarea>
<input id=d type=date min=2020-01-01 value=2019-12-31>
<button id=btn>b</button>
</form>`)
	e.Expect(`req.validity.valueMissing + ':' + req.validity.valid + ':' + req.willValidate + ':' + req.validationMessage`, "true:false:true:Please fill out this field.")
	e.Expect(`req.value = 'x'; req.validity.valid`, "true")
	e.Expect(`pat.validity.patternMismatch`, "false")
	e.Expect(`pat.value = 'ABC'; pat.validity.patternMismatch`, "true")
	e.Expect(`em.validity.typeMismatch`, "true")
	// :invalid/:valid follow the same constraints (pattern, type)
	e.Expect(`pat.matches(':invalid') + ':' + em.matches(':invalid') + ':' + url.matches(':valid') + ':' + dis.matches(':invalid')`, "true:true:true:false")
	e.Expect(`em.value = 'a@b.example'; em.validity.typeMismatch`, "false")
	e.Expect(`url.validity.typeMismatch`, "false")
	e.Expect(`url.value = 'nope'; url.validity.typeMismatch`, "true")
	e.Expect(`num.validity.stepMismatch`, "true")
	e.Expect(`num.value = 5; num.validity.valid`, "true")
	e.Expect(`num.value = 0; num.validity.rangeUnderflow`, "true")
	e.Expect(`num.value = 11; num.validity.rangeOverflow + ':' + num.validity.stepMismatch`, "true:false")
	e.Expect(`ml.value = 'ab'; ml.validity.tooShort + ':' + ml.validity.valid`, "false:true")
	e.Expect(`dis.willValidate + ':' + dis.checkValidity()`, "false:true")
	e.Expect(`cb.validity.valueMissing`, "true")
	e.Expect(`r2.validity.valueMissing`, "true")
	e.Expect(`r2.checked = true; r1.validity.valueMissing`, "false")
	e.Expect(`sel.validity.valueMissing`, "true")
	e.Expect(`sel.selectedIndex = 1; sel.validity.valueMissing`, "false")
	e.Expect(`ta.validity.valueMissing`, "true")
	e.Expect(`d.validity.rangeUnderflow`, "true")
	e.Expect(`btn.willValidate + ':' + btn.validity.valid`, "true:true")
	e.Expect(`btn.setCustomValidity('bad'); btn.validity.customError + ':' + btn.validationMessage + ':' + btn.validity.valid`, "true:bad:false")
	e.Run(`var inv = []; f.addEventListener('invalid', function(ev){ inv.push(ev.target.id) }, true);`)
	e.Expect(`f.checkValidity()`, "false")
	e.Expect(`inv.join()`, "pat,url,num,cb,ta,d,btn")
	e.Expect(`ta.value = 'x'; ta.checkValidity()`, "true")
	// An invalid form is not submitted by requestSubmit, but is by submit().
	e.Run(`f.requestSubmit()`)
	e.RunTasks()
	if len(e.Navigations) != 0 {
		t.Errorf("invalid form submitted: %v", e.Navigations)
	}
	e.Run(`f.noValidate = true; f.requestSubmit()`)
	e.RunTasks()
	if len(e.Navigations) != 1 {
		t.Errorf("novalidate form not submitted: %v", e.Navigations)
	}
	formsNoErrors(t, e)
}

func TestFormsLabels(t *testing.T) {
	e := formsEnv(t, `<!doctype html><form id=f>
<label id=l1 for=i>One</label><label id=l2>Two <input id=i></label>
<label id=l3><span>x</span><select id=s></select></label>
<input type=hidden id=h></form>`)
	e.Expect(`i.labels.length + ':' + (i.labels[0] === l1) + ':' + (i.labels[1] === l2)`, "2:true:true")
	e.Expect(`i.labels === i.labels`, "true")
	e.Expect(`l1.control === i && l2.control === i && l3.control === s`, "true")
	e.Expect(`l1.form === f`, "true")
	e.Expect(`h.labels`, "null")
	e.Expect(`l1.htmlFor = 's'; i.labels.length + ':' + s.labels.length`, "1:2")
	e.Run(`var clicks = 0; s.addEventListener('click', function(){ clicks++ }); l3.click()`)
	e.Expect(`clicks`, "1")
	formsNoErrors(t, e)
}

func TestFormsValueAs(t *testing.T) {
	e := formsEnv(t, `<!doctype html>
<input id=d type=date value=2021-03-04>
<input id=m type=month value=1970-03>
<input id=wk type=week value=2021-W01>
<input id=tm type=time value=01:02>
<input id=dl type=datetime-local value=1970-01-02T00:00>
<input id=n type=number value=2.5 step=0.1>
<input id=r type=range value=30 step=10>
<input id=t>`)
	e.Expect(`d.valueAsNumber`, fmt.Sprint(int64(1614816000000)))
	e.Expect(`d.valueAsDate.toISOString()`, "2021-03-04T00:00:00.000Z")
	e.Expect(`d.valueAsNumber = 0; d.value`, "1970-01-01")
	e.Expect(`d.valueAsDate = new Date(Date.UTC(2000, 1, 29)); d.value`, "2000-02-29")
	e.Expect(`d.valueAsDate = null; d.value`, "")
	e.Expect(`m.valueAsNumber + ':' + m.valueAsDate.toISOString()`, "2:1970-03-01T00:00:00.000Z")
	e.Expect(`m.valueAsNumber = 14; m.value`, "1971-03")
	e.Expect(`wk.valueAsDate.toISOString()`, "2021-01-04T00:00:00.000Z")
	e.Expect(`wk.valueAsNumber = Date.UTC(2020, 11, 31); wk.value`, "2020-W53")
	e.Expect(`tm.valueAsNumber`, "3720000")
	e.Expect(`tm.valueAsNumber = 3723500; tm.value`, "01:02:03.500")
	e.Expect(`dl.valueAsNumber + ':' + dl.valueAsDate`, "86400000:null")
	e.Expect(`n.valueAsNumber`, "2.5")
	e.Expect(`n.stepUp(); n.value`, "2.6")
	e.Expect(`n.stepDown(3); n.value`, "2.3")
	e.Expect(`n.valueAsNumber = NaN; n.value`, "")
	e.Expect(`n.stepUp(); n.value`, "0.1")
	e.Expect(`r.stepUp(2); r.value`, "50")
	e.Expect(`d.value = '2021-01-31'; d.stepUp(); d.value`, "2021-02-01")
	e.Expect(`isNaN(t.valueAsNumber) + ':' + t.valueAsDate`, "true:null")
	e.Expect(`(function(){ try { t.valueAsNumber = 1 } catch (e) { return e.name } })()`, "InvalidStateError")
	e.Expect(`(function(){ try { t.stepUp() } catch (e) { return e.name } })()`, "InvalidStateError")
	e.Expect(`(function(){ try { n.valueAsNumber = Infinity } catch (e) { return e.name } })()`, "TypeError")
	e.Expect(`(function(){ try { d.valueAsDate = 5 } catch (e) { return e.name } })()`, "TypeError")
	e.Expect(`d.value = '2021-02-30'; d.value`, "")
	formsNoErrors(t, e)
}

func TestFormsSelection(t *testing.T) {
	e := formsEnv(t, `<!doctype html><input id=i value="hello world"><textarea id=ta>abc</textarea><input id=c type=checkbox><input id=em type=email>`)
	e.Expect(`i.selectionStart + ':' + i.selectionEnd + ':' + i.selectionDirection`, "0:0:none")
	e.Expect(`i.setSelectionRange(2, 5, 'backward'); i.selectionStart + ':' + i.selectionEnd + ':' + i.selectionDirection`, "2:5:backward")
	e.Expect(`i.setSelectionRange(8, 3); i.selectionStart + ':' + i.selectionEnd`, "3:3")
	e.Expect(`i.setSelectionRange(0, 100); i.selectionEnd`, "11")
	e.Expect(`i.select(); i.selectionStart + ':' + i.selectionEnd`, "0:11")
	e.Expect(`i.setRangeText('HELLO', 0, 5); i.value + ':' + i.selectionStart + ':' + i.selectionEnd`, "HELLO world:0:11")
	e.Expect(`i.setRangeText('X', 6, 11, 'select'); i.value + ':' + i.selectionStart + ':' + i.selectionEnd`, "HELLO X:6:7")
	e.Expect(`i.setSelectionRange(1, 1); i.setRangeText('__'); i.value + ':' + i.selectionStart + ':' + i.selectionEnd`, "H__ELLO X:1:1")
	e.Expect(`i.value = 'new'; i.selectionStart + ':' + i.selectionEnd`, "3:3")
	e.Expect(`i.selectionStart = 1; i.selectionStart + ':' + i.selectionEnd`, "1:3")
	e.Expect(`i.selectionEnd = 0; i.selectionStart + ':' + i.selectionEnd`, "0:0")
	e.Expect(`ta.selectionStart = 1; ta.selectionEnd = 2; ta.setRangeText('Z'); ta.value + ':' + ta.textLength`, "aZc:3")
	e.Expect(`c.selectionStart + ':' + em.selectionStart`, "null:null")
	e.Expect(`(function(){ try { c.setSelectionRange(0, 1) } catch (e) { return e.name } })()`, "InvalidStateError")
	e.Expect(`(function(){ try { i.setRangeText('x', 3, 1) } catch (e) { return e.name } })()`, "IndexSizeError")
	e.Run(`var sel = 0; i.addEventListener('select', function(){ sel++ }); i.select();`)
	e.RunTasks()
	e.Expect(`sel > 0`, "true")
	e.Expect(`(function(){ try { i.showPicker() } catch (e) { return e.name } })()`, "NotAllowedError")
	formsNoErrors(t, e)
}

func TestFormsImage(t *testing.T) {
	e := formsEnv(t, `<!doctype html><body><img id=a width=30 src="x.png"></body>`)
	e.Expect(`var img = new Image(40, 20); [img instanceof HTMLImageElement, img.tagName, img.width, img.height, img.complete, img.naturalWidth].join()`,
		"true,IMG,40,20,true,0")
	e.Expect(`img.src = 'pic.png'; img.complete + ':' + img.currentSrc`, "false:http://example.test/pic.png")
	n := e.W.NodeOf(e.Eval(`img`))
	e.Images[n] = image.NewRGBA(image.Rect(0, 0, 7, 9))
	e.Expect(`img.naturalWidth + 'x' + img.naturalHeight + ':' + img.complete`, "7x9:true")
	e.Expect(`var img2 = new Image(); img2.naturalWidth + ':' + img2.width`, "0:0")
	e.Expect(`img2.width = 12; img2.getAttribute('width')`, "12")
	e.Run(`var res = '', res3 = ''; img.decode().then(function(){ res = 'ok' });
	       var img3 = new Image(); img3.src = 'broken.png'; img3.decode().catch(function(e){ res3 = e.name });
	       img3.dispatchEvent(new Event('error'));`)
	e.RunTasks() // a decoded image's promise settles in a task
	e.Expect(`res + ':' + res3 + ':' + img3.complete`, "ok:EncodingError:true")
	e.Expect(`Image.length + ':' + Image.name + ':' + (Image.prototype === HTMLImageElement.prototype)`, "0:Image:true")
	e.Expect(`(function(){ try { Image() } catch (e) { return e.name } })()`, "TypeError")
	// Rendered size from layout: width attribute 30, no image → 30 wide.
	e.Expect(`a.width`, "30")
	formsNoErrors(t, e)
}

func TestFormsScripts(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/ext.js":
			w.Header().Set("Content-Type", "text/javascript")
			fmt.Fprint(w, `window.extRan = (window.extRan || 0) + 1;`)
		default:
			w.Header().Set("Content-Type", "text/html")
			fmt.Fprint(w, `<!doctype html>`)
		}
	}))
	defer srv.Close()
	e := formsEnv(t, `<!doctype html><head></head><body><script id=p>window.p = 1</script></body>`,
		webapitest.Options{URL: srv.URL + "/", Loader: netload.NewLoader()})
	e.Expect(`var s = document.createElement('script'); s.async + ':' + p.async`, "true:false")
	e.Expect(`s.async = false; s.async`, "false")
	e.Expect(`var s2 = document.createElement('script'); s2.text = 'window.inl = 42'; document.head.appendChild(s2); window.inl`, "42")
	e.Expect(`s2.text`, "window.inl = 42")
	e.Run(`var s3 = document.createElement('script'); s3.onload = function(){ window.loaded = true }; s3.src = '/ext.js'; document.head.appendChild(s3);`)
	if !e.WaitJS(5*time.Second, `window.extRan === 1 && window.loaded === true`) {
		t.Fatalf("external script did not run: %v", e.ConsoleText())
	}
	e.Expect(`HTMLScriptElement.supports('module') + ':' + HTMLScriptElement.supports('x')`, "true:false")
	formsNoErrors(t, e)
}

func TestFormsTemplateIframeMedia(t *testing.T) {
	e := formsEnv(t, `<!doctype html><template id=t><p>hi</p></template><iframe id=f></iframe><video id=v></video>`)
	e.Expect(`t.content instanceof DocumentFragment`, "true")
	e.Expect(`t.content.firstChild.tagName + ':' + t.childNodes.length`, "P:0")
	e.Expect(`t.innerHTML = '<b>x</b>'; t.content.firstChild.tagName + ':' + (t.content === t.content)`, "B:true")
	e.Expect(`f.contentDocument + ':' + f.contentWindow`, "null:null")
	e.Expect(`[v.paused, v.readyState, isNaN(v.duration), v.canPlayType('video/mp4'), v.volume, v.muted, v.error, HTMLMediaElement.HAVE_ENOUGH_DATA, v.buffered.length].join()`,
		"true,0,true,maybe,1,false,,4,0") // (Chromium: video/mp4 "maybe")
	e.Expect(`v.currentTime = 3; v.currentTime`, "3")
	e.Expect(`(function(){ try { v.volume = 2 } catch (e) { return e.name } })()`, "IndexSizeError")
	e.Run(`var pr = ''; v.play().catch(function(e){ pr = e.name })`)
	e.Expect(`pr`, "NotAllowedError") // autoplay policy: no user activation, not muted
	e.Expect(`var a = new Audio('s.mp3'); [a instanceof HTMLAudioElement, a.src, a.preload].join()`, "true,http://example.test/s.mp3,auto")
	formsNoErrors(t, e)
}

func TestFormsDetailsToggle(t *testing.T) {
	e := formsEnv(t, `<!doctype html><details id=d name=g><summary id=s>S</summary>x</details><details id=d2 name=g open>y</details>`)
	e.Run(`var log = []; [d, d2].forEach(function(x){ x.addEventListener('toggle', function(ev){ log.push(x.id + ':' + ev.oldState + '>' + ev.newState + ':' + (ev instanceof ToggleEvent)) }) });
	       d.open = true;`)
	e.Expect(`d2.open`, "false")
	e.Expect(`log.length`, "0")
	e.RunTasks()
	e.Expect(`log.sort().join()`, "d2:open>closed:true,d:closed>open:true")
	e.Run(`log = []; s.click(); s.click(); s.click();`)
	e.RunTasks()
	e.Expect(`log.join() + ':' + d.open`, "d:open>closed:true:false")
	formsNoErrors(t, e)
}

func TestFormsAnchorURL(t *testing.T) {
	e := formsEnv(t, `<!doctype html><a id=a href="https://user:pw@example.com:8080/p/q?x=1#h">l</a><a id=b>no</a><area id=ar href="/rel">`)
	e.Expect(`[a.protocol, a.username, a.password, a.host, a.hostname, a.port, a.pathname, a.search, a.hash, a.origin].join('|')`,
		"https:|user|pw|example.com:8080|example.com|8080|/p/q|?x=1|#h|https://example.com:8080")
	e.Expect(`a.port = '443'; a.href`, "https://user:pw@example.com/p/q?x=1#h")
	e.Expect(`a.hostname = 'other.org'; a.host`, "other.org")
	e.Expect(`a.pathname = 'a b'; a.pathname`, "/a%20b")
	e.Expect(`a.search = 'k=v w'; a.search`, "?k=v%20w")
	e.Expect(`a.hash = 'frag'; a.hash`, "#frag")
	e.Expect(`a.protocol = 'http'; a.href`, "http://user:pw@other.org/a%20b?k=v%20w#frag")
	e.Expect(`a.protocol = 'foo'; a.protocol`, "http:")
	e.Expect(`a.username = ''; a.password = ''; a.href`, "http://other.org/a%20b?k=v%20w#frag")
	e.Expect(`a.host = 'h.test:81'; a.port + a.hostname`, "81h.test")
	e.Expect(`a.search = ''; a.hash = ''; a.href`, "http://h.test:81/a%20b")
	e.Expect(`String(a)`, "http://h.test:81/a%20b")
	e.Expect(`b.protocol + '|' + b.host + '|' + b.origin`, ":||")
	e.Expect(`b.host = 'x'; b.hasAttribute('href')`, "false")
	e.Expect(`ar.pathname + ar.origin`, "/relhttp://example.test")
	formsNoErrors(t, e)
}

func TestFormsMiscControls(t *testing.T) {
	e := formsEnv(t, `<!doctype html><form id=f><progress id=p value=0.5></progress><progress id=pi></progress>
<meter id=m value=2></meter><label for=m>m</label><button id=b type=reset>r</button><button id=b2>s</button>
<input id=i list=dl><datalist id=dl><option>a</option></datalist><object id=ob></object></form>`)
	e.Expect(`p.value + ':' + p.max + ':' + p.position + ':' + pi.position`, "0.5:1:0.5:-1")
	e.Expect(`p.max = 4; p.value = 2; p.position`, "0.5")
	e.Expect(`p.value = 9; p.value`, "4")
	e.Expect(`m.labels.length`, "1")
	e.Expect(`b.type + ':' + b.willValidate + ':' + b2.type + ':' + b2.willValidate + ':' + (b.form === f)`, "reset:false:submit:true:true")
	e.Expect(`i.list === dl`, "true")
	e.Expect(`ob.willValidate + ':' + ob.contentDocument + ':' + (ob.form === f)`, "false:null:true")
	formsNoErrors(t, e)
}

func TestFormsHostilePatterns(t *testing.T) {
	e := formsEnv(t, `<!doctype html><form id=f><input id=i pattern="(" value="x"><select id=s></select></form>`)
	e.Expect(`i.validity.patternMismatch`, "false")
	e.Expect(`s.length = 4294967295; s.length`, "0")
	e.Expect(`s[4000000000] = new Option('x'); s.length`, "0")
	e.Expect(`f[100] + ':' + f['']`, "undefined:undefined")
	e.Expect(`i.setSelectionRange(4294967295, 4294967295); i.selectionStart`, "1")
}

func TestFormsDynamicStructure(t *testing.T) {
	e := formsEnv(t, `<!doctype html><body><input id=ext form=f2 name=ext></body>`)
	e.Expect(`var f = document.createElement('form'); f.id = 'f2'; var els = f.elements; els.length + ':' + f.length`, "0:0")
	e.Expect(`var i = document.createElement('input'); i.name = 'a'; f.appendChild(i); els.length + ':' + (f.a === i) + ':' + (els.a === i)`, "1:true:true")
	e.Expect(`document.body.appendChild(f); els.length + ':' + (f.ext === ext)`, "2:true")
	e.Expect(`i.name = 'b'; (f.b === i) + ':' + (els.a === undefined) + ':' + (f.a === i)`, "true:true:true")
	e.Expect(`i.type = 'image'; els.length + ':' + f.length`, "1:1")
	e.Expect(`i.type = 'text'; ext.removeAttribute('form'); els.length + ':' + (els[0] === i)`, "1:true")
	e.Expect(`i.id = 'x'; els.namedItem('x') === i`, "true")
	e.Expect(`i.remove(); els.length + ':' + f.length + ':' + els.x`, "0:0:undefined")
	e.Expect(`f.innerHTML = '<input name=r type=radio value=1><input name=r type=radio value=2 checked>'; els.r.length + ':' + els.r.value + ':' + f.r.value`, "2:2:2")
	e.Expect(`var d = new DOMParser().parseFromString('<form><input name=q></form>', 'text/html'); var df = d.forms ? d.forms[0] : d.querySelector('form'); df.elements.length + ':' + (df.q === df.elements[0])`, "1:true")
	e.Expect(`df.appendChild(d.createElement('select')); df.elements.length`, "2")
	formsNoErrors(t, e)
}
