package webapi_test

import (
	"testing"

	"browser/webapi"
	"browser/webapi/webapitest"
)

// stickyHost adds webapi.StickyActivationStateHost to the fake host.
type stickyHost struct {
	*webapitest.Host
	sticky bool
}

func (h *stickyHost) HasBeenActive() bool { return h.sticky }

func TestUserActivation(t *testing.T) {
	e := newEnv(t, ``)
	h := &stickyHost{Host: e.Host}
	w := webapi.NewWindow(h, webapi.Options{})
	defer w.Close()
	ev := func(src string) string {
		t.Helper()
		v, err := w.Eval(src)
		if err != nil {
			t.Fatalf("%s: %v", src, err)
		}
		s, _ := w.Runtime().ToString(v)
		return s
	}
	ua := `navigator.userActivation.hasBeenActive + "/" + navigator.userActivation.isActive`
	if got := ev(ua); got != "false/false" {
		t.Errorf("initial %s", got)
	}
	h.sticky, h.Activation = true, true
	if got := ev(ua); got != "true/true" {
		t.Errorf("activated %s", got)
	}
	h.Activation = false
	if got := ev(ua); got != "true/false" {
		t.Errorf("expired %s", got)
	}
	for src, want := range map[string]string{
		`navigator.userActivation === navigator.userActivation`:                                                           "true",
		`navigator.userActivation instanceof UserActivation`:                                                              "true",
		`Object.prototype.toString.call(navigator.userActivation)`:                                                        "[object UserActivation]",
		`try { new UserActivation(); "no" } catch (e) { e.name }`:                                                         "TypeError",
		`try { Object.getOwnPropertyDescriptor(UserActivation.prototype, "isActive").get.call({}) } catch (e) { e.name }`: "TypeError",
		`"userActivation" in Navigator.prototype && !navigator.hasOwnProperty("userActivation")`:                          "true",
	} {
		if got := ev(src); got != want {
			t.Errorf("%s = %q, want %q", src, got, want)
		}
	}
}
