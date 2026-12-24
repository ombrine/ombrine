package notify

import "testing"

func TestToastXML(t *testing.T) {
	got := toastXML(Notification{Title: `<b>"Hi" & 'you'`, Body: "x\x01y", Source: "example.com", Silent: true, Persistent: true})
	want := `<toast duration="long"><visual><binding template="ToastGeneric"><text>&lt;b&gt;&quot;Hi&quot; &amp; &apos;you&apos;</text>` +
		`<text>xy</text><text placement="attribution">example.com</text></binding></visual><audio silent="true"/></toast>`
	if got != want {
		t.Fatalf("toastXML:\n got %s\nwant %s", got, want)
	}
	if got := toastXML(Notification{Title: "t"}); got != `<toast><visual><binding template="ToastGeneric"><text>t</text></binding></visual></toast>` {
		t.Fatalf("minimal: %s", got)
	}
}

func TestClip(t *testing.T) {
	if got := clip("héllo", 2); got != "h" {
		t.Fatalf("clip on a rune boundary: %q", got)
	}
	if got := clip("abc", 5); got != "abc" {
		t.Fatalf("clip short: %q", got)
	}
}
