package backup

import (
	"bytes"
	"errors"
	"runtime"
	"strconv"
	"testing"

	"browser/profile"
)

// STG-07: parseContents must reject JSON array/map amplification bombs BEFORE
// allocating millions of Go structs (e.g. vault.Address).
func TestSRBackupJSONStructAmplificationBounded(t *testing.T) {
	if testing.Short() {
		t.Skip("builds 6 MiB JSON bomb")
	}
	// 2,000,000 empty Address objects = 6 MiB JSON, which decodes into ~500+ MiB
	// of vault.Address structs if not counted prior to json.Decoder.Decode.
	const n = 2_000_000
	var b bytes.Buffer
	b.Grow(3*n + 128)
	b.WriteString(`{"format":"ombrine-profile","version":1,"passwords":{"addresses":[`)
	for i := range n {
		if i > 0 {
			b.WriteByte(',')
		}
		b.WriteString(`{}`)
	}
	b.WriteString(`]}}`)
	plain := b.Bytes()
	b = bytes.Buffer{}

	runtime.GC()
	var m0, m1 runtime.MemStats
	runtime.ReadMemStats(&m0)
	_, err := parseContents(plain)
	runtime.ReadMemStats(&m1)

	if !errors.Is(err, ErrTooLarge) && !errors.Is(err, ErrCorrupt) {
		t.Fatalf("expected ErrTooLarge/ErrCorrupt, got %v", err)
	}
	allocMiB := (m1.TotalAlloc - m0.TotalAlloc) >> 20
	if allocMiB > 50 {
		t.Fatalf("parseContents allocated %d MiB on 6 MiB address array bomb", allocMiB)
	}
}

// STG-29: Applying a backup in Merge mode must preserve existing container site
// assignments (must not silently reassign bank.example out of Banking).
func TestSRBackupMergePreservesContainerSiteAssignments(t *testing.T) {
	dst, err := profile.Open(profile.Options{Dir: t.TempDir(), CacheBytes: -1})
	if err != nil {
		t.Fatal(err)
	}
	defer dst.Close()
	if err := dst.Containers().Assign("bank.example", "banking"); err != nil {
		t.Fatal(err)
	}

	b := &Backup{c: &Contents{
		Format:  contentsFormat,
		Version: FormatVersion,
		Containers: &Containers{
			List:  []ContainerDef{{Name: "Personal", Color: "blue"}},
			Sites: []ContainerSite{{Site: "bank.example", Container: "Personal"}},
		},
	}}
	b.Apply(Sources{Profile: dst}, Selection{Containers: true}, Merge)

	for _, s := range dst.Containers().Sites() {
		if s.Site == "bank.example" && s.ID != "banking" {
			t.Fatalf("Merge mode overwrote bank.example container from banking to %q", s.ID)
		}
	}
}

// checkBackupCounts must not be bypassed by trailing duplicate `"passwords":null`,
// `"filters":null`, or `"containers":null`, nor by repeated in-cap sections.
func TestSRBackupJSONNullDuplicateBypass(t *testing.T) {
	// 1) Oversized passwords.addresses followed by duplicate "passwords":null.
	const n = 300_000
	var b bytes.Buffer
	b.Grow(3*n + 256)
	b.WriteString(`{"format":"ombrine-profile","version":1,"passwords":{"addresses":[`)
	for i := range n {
		if i > 0 {
			b.WriteByte(',')
		}
		b.WriteString(`{}`)
	}
	b.WriteString(`]},"passwords":null}`)
	plain := b.Bytes()

	runtime.GC()
	var m0, m1 runtime.MemStats
	runtime.ReadMemStats(&m0)
	_, err := parseContents(plain)
	runtime.ReadMemStats(&m1)
	if !errors.Is(err, ErrTooLarge) {
		t.Fatalf("passwords+null bypass: expected ErrTooLarge, got %v", err)
	}
	if allocMiB := (m1.TotalAlloc - m0.TotalAlloc) >> 20; allocMiB > 50 {
		t.Fatalf("passwords+null bypass allocated %d MiB", allocMiB)
	}

	// 2) Oversized filters.userStyles followed by duplicate "filters":null.
	var fb bytes.Buffer
	fb.WriteString(`{"format":"ombrine-profile","version":1,"filters":{"userStyles":{`)
	for i := range maxUserStyles + 100 {
		if i > 0 {
			fb.WriteByte(',')
		}
		fb.WriteString(`"k`)
		fb.WriteString(strconv.Itoa(i))
		fb.WriteString(`":""`)
	}
	fb.WriteString(`}},"filters":null}`)
	if _, err := parseContents(fb.Bytes()); !errors.Is(err, ErrTooLarge) {
		t.Fatalf("filters+null bypass: expected ErrTooLarge, got %v", err)
	}

	// 3) Oversized containers.sites followed by duplicate "containers":null.
	var cb bytes.Buffer
	cb.WriteString(`{"format":"ombrine-profile","version":1,"containers":{"sites":[`)
	for i := range maxContainerSites + 100 {
		if i > 0 {
			cb.WriteByte(',')
		}
		cb.WriteString(`{}`)
	}
	cb.WriteString(`]},"containers":null}`)
	if _, err := parseContents(cb.Bytes()); !errors.Is(err, ErrTooLarge) {
		t.Fatalf("containers+null bypass: expected ErrTooLarge, got %v", err)
	}

	// 4) Repeated in-cap passwords sections with null resets exceeding cap in sum.
	var rb bytes.Buffer
	rb.WriteString(`{"format":"ombrine-profile","version":1`)
	chunk := `,"passwords":{"addresses":[`
	for i := range maxAddresses {
		if i > 0 {
			chunk += ","
		}
		chunk += `{}`
	}
	chunk += `]},"passwords":null`
	rb.WriteString(chunk)
	rb.WriteString(chunk)
	rb.WriteByte('}')
	if _, err := parseContents(rb.Bytes()); !errors.Is(err, ErrTooLarge) {
		t.Fatalf("repeated passwords+null sum bypass: expected ErrTooLarge, got %v", err)
	}
}
