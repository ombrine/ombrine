package netload

import (
	"net/url"
	"testing"
)

func BenchmarkResolve(b *testing.B) {
	base, _ := url.Parse("https://www.example.com/dir/page.html?q=1")
	refs := []string{
		"img/logo.png",
		"/static/js/app.min.js?v=12345",
		"https://cdn.example.net/fonts/roboto-v20-latin-regular.woff2",
		"../css/site.css#x",
		"//images.example.org/a/b/c/d.jpg?w=200&h=100",
	}
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		for _, r := range refs {
			if _, err := Resolve(base, r); err != nil {
				b.Fatal(err)
			}
		}
	}
}
