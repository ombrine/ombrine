package backup

import (
	"errors"
	"testing"

	"browser/profile"
)

func TestContainersRoundTrip(t *testing.T) {
	src, err := profile.Open(profile.Options{Dir: t.TempDir(), CacheBytes: -1})
	if err != nil {
		t.Fatal(err)
	}
	defer src.Close()
	cs := src.Containers()
	club, err := cs.Create("Club", "red")
	if err != nil {
		t.Fatal(err)
	}
	if err := cs.Assign("club.example", club.ID); err != nil {
		t.Fatal(err)
	}
	if err := cs.Assign("bank.example", "banking"); err != nil {
		t.Fatal(err)
	}
	data, err := Seal(mustCollect(t, Sources{Profile: src}, Selection{Containers: true}), "correct horse battery", MinIterations)
	if err != nil {
		t.Fatal(err)
	}
	b, err := OpenBytes(data, "correct horse battery")
	if err != nil {
		t.Fatal(err)
	}
	if s := b.Summary(); !s.Has.Containers || s.Containers != 5 || s.ContainerSites != 2 {
		t.Fatalf("summary %+v", s)
	}

	dst, err := profile.Open(profile.Options{Dir: t.TempDir(), CacheBytes: -1})
	if err != nil {
		t.Fatal(err)
	}
	defer dst.Close()
	dcs := dst.Containers()
	if err := dcs.Assign("other.example", "work"); err != nil {
		t.Fatal(err)
	}
	r := b.Apply(Sources{Profile: dst}, Selection{Containers: true}, Merge)
	if len(r.Errors) != 0 || r.Containers != 1 || r.ContainerSites != 2 {
		t.Fatalf("merge %+v", r)
	}
	var nc profile.Container
	for _, c := range dcs.List() {
		if c.Name == "Club" {
			nc = c
		}
	}
	got := map[string]string{}
	for _, s := range dcs.Sites() {
		got[s.Site] = s.ID
	}
	if nc.ID == "" || nc.Color != "red" || got["club.example"] != nc.ID || got["bank.example"] != "banking" || got["other.example"] != "work" {
		t.Fatalf("after merge: %+v %v", nc, got)
	}
	// replace drops the assignments the backup lacks, keeps containers
	b.Apply(Sources{Profile: dst}, Selection{Containers: true}, Replace)
	if s := dcs.Sites(); len(s) != 2 || len(dcs.List()) != 5 {
		t.Fatalf("after replace: %v %d", s, len(dcs.List()))
	}
	// private profiles have none: skipped
	priv := profile.OpenPrivate(profile.DefaultPrefs(), nil)
	if c := mustCollect(t, Sources{Profile: priv}, Selection{Containers: true}); c.Containers != nil {
		t.Fatal("private profile exported containers")
	}
}

func TestContainersCaps(t *testing.T) {
	c := &Containers{List: make([]ContainerDef, maxContainerDefs+1)}
	if err := c.valid(); !errors.Is(err, ErrTooLarge) {
		t.Fatalf("too many: %v", err)
	}
	c = &Containers{Sites: []ContainerSite{{Site: string(make([]byte, maxContainerText+1))}}}
	if err := c.valid(); !errors.Is(err, ErrTooLarge) {
		t.Fatalf("long site: %v", err)
	}
}

func mustCollect(t *testing.T, src Sources, sel Selection) *Contents {
	t.Helper()
	c, err := Collect(src, sel)
	if err != nil {
		t.Fatal(err)
	}
	return c
}
