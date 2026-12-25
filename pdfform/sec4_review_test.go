package pdfform

import (
	"fmt"
	"runtime"
	"strings"
	"testing"

	"browser/pdfread"
)

// PDF-C6: inherited /Opt arrays must be bounded in aggregate across all fields.
func TestSec4InheritedOptAggregateBounded(t *testing.T) {
	const numFields = 60
	const optPerField = 2000 // 60 * 2000 = 120,000 > 50,000 aggregate cap
	bigStr := strings.Repeat("A", 512)

	var objs []string
	// 1: Catalog, 2: Pages, 3: Page, 4: AcroForm, 5: big string, 6: /Opt array, 7: parent field
	objs = append(objs,
		"<< /Type /Catalog /Pages 2 0 R /AcroForm 4 0 R >>",
		"<< /Type /Pages /Kids [3 0 R] /Count 1 >>",
		"<< /Type /Page /Parent 2 0 R /MediaBox [0 0 612 792] >>",
		"<< /Fields [7 0 R] >>",
		fmt.Sprintf("(%s)", bigStr),
	)
	var optArr strings.Builder
	optArr.WriteByte('[')
	for i := 0; i < optPerField; i++ {
		optArr.WriteString("5 0 R ")
	}
	optArr.WriteByte(']')
	objs = append(objs, optArr.String())

	var kids strings.Builder
	kids.WriteByte('[')
	for i := 0; i < numFields; i++ {
		fmt.Fprintf(&kids, "%d 0 R ", 8+i)
	}
	kids.WriteByte(']')
	objs = append(objs, fmt.Sprintf("<< /FT /Ch /T (grp) /Opt 6 0 R /Kids %s >>", kids.String()))
	for i := 0; i < numFields; i++ {
		objs = append(objs, fmt.Sprintf("<< /T (f%d) /Subtype /Widget /Rect [0 0 50 20] /P 3 0 R >>", i))
	}

	doc, err := pdfread.Open(buildPDF(objs, false), pdfread.Options{})
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	f := Load(doc, nil)
	if f == nil {
		t.Fatal("Load returned nil")
	}
	totalOpts := 0
	for _, fd := range f.Fields {
		totalOpts += len(fd.Options)
	}
	t.Logf("loaded %d fields with %d total options", len(f.Fields), totalOpts)
	if totalOpts > 50000 {
		t.Errorf("total options %d exceeds aggregate cap 50000", totalOpts)
	}
}

// PDF-C11: Form.aps appearance cache must be bounded in total bytes.
func TestSec4AppearanceCacheBounded(t *testing.T) {
	const numWidgets = 400
	val := strings.Repeat("X", 60000)

	var objs []string
	// 1: Catalog, 2: Pages, 3: Page, 4: AcroForm, 5: big value string
	var annots strings.Builder
	annots.WriteByte('[')
	for i := 0; i < numWidgets; i++ {
		fmt.Fprintf(&annots, "%d 0 R ", 6+i)
	}
	annots.WriteByte(']')
	objs = append(objs,
		"<< /Type /Catalog /Pages 2 0 R /AcroForm 4 0 R >>",
		"<< /Type /Pages /Kids [3 0 R] /Count 1 >>",
		fmt.Sprintf("<< /Type /Page /Parent 2 0 R /MediaBox [0 0 612 792] /Annots %s >>", annots.String()),
		fmt.Sprintf("<< /Fields %s /NeedAppearances true /DA (/Helv 10 Tf 0 g) >>", annots.String()),
		fmt.Sprintf("(%s)", val),
	)
	for i := 0; i < numWidgets; i++ {
		objs = append(objs, fmt.Sprintf("<< /FT /Tx /T (f%d) /V 5 0 R /Subtype /Widget /Rect [0 0 200 200] /P 3 0 R >>", i))
	}

	doc, err := pdfread.Open(buildPDF(objs, false), pdfread.Options{})
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	f := Load(doc, nil)
	if f == nil {
		t.Fatal("Load returned nil")
	}
	for _, w := range f.widgets {
		_ = f.Appearance(w.Ref)
	}
	f.mu.Lock()
	var cached int64
	for _, s := range f.aps {
		if s != nil {
			cached += int64(len(s.Raw()))
		}
	}
	nCached := len(f.aps)
	f.mu.Unlock()
	t.Logf("aps cache holds %d entries, %d MiB", nCached, cached>>20)
	if cached > 16<<20 {
		t.Errorf("aps cache retained %d MiB (> 16 MiB)", cached>>20)
	}
}

func liveHeapBytes() int64 {
	runtime.GC()
	runtime.GC()
	var ms runtime.MemStats
	runtime.ReadMemStats(&ms)
	return int64(ms.HeapAlloc)
}

// Review-3 finding #3: /DA strings must be clipped and /DA, /T names, /TU
// labels, and /MK /CA captions must all be charged against maxTotalFormBytes,
// without clip() pinning huge backing strings.
func TestSec4FormTotalBytesIncludesDAAndNames(t *testing.T) {
	t.Run("shared_64k_DA", func(t *testing.T) {
		const numFields = 1500
		bigDA := "/Helv 10 Tf 0 g " + strings.Repeat(" ", 65500)

		var objs []string
		var refs strings.Builder
		refs.WriteByte('[')
		for i := 0; i < numFields; i++ {
			fmt.Fprintf(&refs, "%d 0 R ", 6+i)
		}
		refs.WriteByte(']')
		objs = append(objs,
			"<< /Type /Catalog /Pages 2 0 R /AcroForm 4 0 R >>",
			"<< /Type /Pages /Kids [3 0 R] /Count 1 >>",
			fmt.Sprintf("<< /Type /Page /Parent 2 0 R /MediaBox [0 0 612 792] /Annots %s >>", refs.String()),
			fmt.Sprintf("<< /Fields %s >>", refs.String()),
			fmt.Sprintf("(%s)", bigDA),
		)
		for i := 0; i < numFields; i++ {
			objs = append(objs, fmt.Sprintf("<< /FT /Tx /T (f%d) /DA 5 0 R /Subtype /Widget /Rect [0 0 50 20] /P 3 0 R >>", i))
		}

		doc, err := pdfread.Open(buildPDF(objs, false), pdfread.Options{})
		if err != nil {
			t.Fatalf("Open: %v", err)
		}
		before := liveHeapBytes()
		f := Load(doc, nil)
		if f == nil {
			t.Fatal("Load returned nil")
		}
		after := liveHeapBytes()

		var sumDA int64
		maxDA := 0
		for _, fd := range f.Fields {
			if len(fd.DA) > maxDA {
				maxDA = len(fd.DA)
			}
			sumDA += int64(len(fd.DA))
		}
		for _, wg := range f.widgets {
			if len(wg.DA) > maxDA {
				maxDA = len(wg.DA)
			}
		}
		runtime.KeepAlive(f)
		runtime.KeepAlive(doc)

		deltaMiB := (after - before) >> 20
		t.Logf("shared_64k_DA: fields=%d, maxDA=%d, sumDA=%d MiB, liveHeapDelta=%d MiB",
			len(f.Fields), maxDA, sumDA>>20, deltaMiB)
		if maxDA > 4096 {
			t.Errorf("unclipped /DA retained %d bytes (> 4096)", maxDA)
		}
		if sumDA > maxTotalFormBytes {
			t.Errorf("sum(len(fd.DA)) = %d MiB (> maxTotalFormBytes %d MiB)", sumDA>>20, maxTotalFormBytes>>20)
		}
		if after-before > 48<<20 {
			t.Errorf("live heap retained %d MiB (> 48 MiB)", deltaMiB)
		}
	})

	t.Run("deep_T_and_distinct_DA_TU_CA", func(t *testing.T) {
		const depth = 24
		const numLeaves = 2000
		part := strings.Repeat("N", 500)
		label := strings.Repeat("L", 1000)
		caption := strings.Repeat("C", 1000)
		daStr := "/Helv 10 Tf " + strings.Repeat(" ", 4000)

		var objs []string
		// 1: Catalog, 2: Pages, 3: Page, 4: AcroForm, 5: part, 6: label, 7: caption, 8: DA
		objs = append(objs,
			"<< /Type /Catalog /Pages 2 0 R /AcroForm 4 0 R >>",
			"<< /Type /Pages /Kids [3 0 R] /Count 1 >>",
			"<< /Type /Page /Parent 2 0 R /MediaBox [0 0 612 792] >>",
			"<< /Fields [9 0 R] >>",
			fmt.Sprintf("(%s)", part),
			fmt.Sprintf("(%s)", label),
			fmt.Sprintf("(%s)", caption),
			fmt.Sprintf("(%s)", daStr),
		)
		// Chain of depth non-terminal nodes: 9 .. 9+depth-1
		for i := 0; i < depth-1; i++ {
			objs = append(objs, fmt.Sprintf("<< /T 5 0 R /Kids [%d 0 R] >>", 10+i))
		}
		leafStart := 9 + depth
		var kids strings.Builder
		kids.WriteByte('[')
		for i := 0; i < numLeaves; i++ {
			fmt.Fprintf(&kids, "%d 0 R ", leafStart+i)
		}
		kids.WriteByte(']')
		objs = append(objs, fmt.Sprintf("<< /FT /Tx /T 5 0 R /Kids %s >>", kids.String()))
		for i := 0; i < numLeaves; i++ {
			objs = append(objs, fmt.Sprintf(
				"<< /T (f%d) /TU 6 0 R /DA 8 0 R /MK << /CA 7 0 R >> /Subtype /Widget /Rect [0 0 50 20] /P 3 0 R >>", i))
		}

		doc, err := pdfread.Open(buildPDF(objs, false), pdfread.Options{})
		if err != nil {
			t.Fatalf("Open: %v", err)
		}
		f := Load(doc, nil)
		if f == nil {
			t.Fatal("Load returned nil")
		}
		var totalStr int64
		for _, fd := range f.Fields {
			totalStr += int64(len(fd.Name) + len(fd.Label) + len(fd.DA))
			for _, wg := range fd.Widgets {
				totalStr += int64(len(wg.Caption))
			}
		}
		t.Logf("deep_T_and_distinct: fields=%d/%d, totalStr=%d MiB", len(f.Fields), numLeaves, totalStr>>20)
		if totalStr > maxTotalFormBytes {
			t.Errorf("retained form strings = %d MiB (> maxTotalFormBytes %d MiB)", totalStr>>20, maxTotalFormBytes>>20)
		}
	})

	t.Run("clip_no_backing_pin", func(t *testing.T) {
		before := liveHeapBytes()
		kept := make([]string, 2000)
		for i := range kept {
			big := strings.Repeat(string(rune('a'+(i%26))), 65536)
			kept[i] = clip(big, 512)
		}
		after := liveHeapBytes()
		runtime.KeepAlive(kept)
		deltaMiB := (after - before) >> 20
		t.Logf("2000 clipped 64 KiB strings retained %d MiB live heap", deltaMiB)
		if after-before > 16<<20 {
			t.Errorf("clip() pinned backing buffers: live heap delta %d MiB (> 16 MiB)", deltaMiB)
		}
	})

	t.Run("separate_widget_DA_bounded", func(t *testing.T) {
		// One terminal field with 5,000 separate widget annotations each
		// specifying a 64 KiB /DA must clip each to 4096 B and cap total bytes.
		const numWidgets = 5000
		bigDA := "/Helv 12 Tf 0 g " + strings.Repeat(" ", 65500)
		var objs []string
		var kids strings.Builder
		kids.WriteByte('[')
		for i := 0; i < numWidgets; i++ {
			fmt.Fprintf(&kids, "%d 0 R ", 7+i)
		}
		kids.WriteByte(']')
		objs = append(objs,
			"<< /Type /Catalog /Pages 2 0 R /AcroForm 4 0 R >>",
			"<< /Type /Pages /Kids [3 0 R] /Count 1 >>",
			"<< /Type /Page /Parent 2 0 R /MediaBox [0 0 612 792] >>",
			"<< /Fields [6 0 R] >>",
			fmt.Sprintf("(%s)", bigDA),
			fmt.Sprintf("<< /FT /Tx /T (multi) /Kids %s >>", kids.String()),
		)
		for i := 0; i < numWidgets; i++ {
			objs = append(objs, "<< /Subtype /Widget /DA 5 0 R /Rect [0 0 50 20] /P 3 0 R >>")
		}
		doc, err := pdfread.Open(buildPDF(objs, false), pdfread.Options{})
		if err != nil {
			t.Fatalf("Open: %v", err)
		}
		f := Load(doc, nil)
		if f == nil {
			t.Fatal("Load returned nil")
		}
		var sumWDA int64
		for _, wg := range f.widgets {
			if len(wg.DA) > 4096 {
				t.Fatalf("widget /DA unclipped: %d bytes", len(wg.DA))
			}
			sumWDA += int64(len(wg.DA))
		}
		t.Logf("separate_widget_DA_bounded: widgets=%d/%d, sumWDA=%d MiB", len(f.widgets), numWidgets, sumWDA>>20)
		if sumWDA > maxTotalFormBytes {
			t.Errorf("widget /DA total = %d MiB (> maxTotalFormBytes %d MiB)", sumWDA>>20, maxTotalFormBytes>>20)
		}
	})
}
