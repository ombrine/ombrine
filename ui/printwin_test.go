package ui

import (
	"context"
	"testing"

	"browser/engine"
	"browser/internal/winprint"
)

func TestWinDestination(t *testing.T) {
	p := winprint.Printer{Name: `\\srv\Laser`, Duplex: true, Color: true, Collate: true, MaxCopies: 20,
		Papers:       []winprint.Paper{{Name: "Letter", ID: 1, W: 215.9, H: 279.4}, {Name: "A4", ID: 9, W: 210, H: 297}},
		DefaultPaper: 9, Resolutions: []int{300, 600, 1200}, Bins: []winprint.Bin{{Name: "Auto", ID: 15}, {Name: "Tray 2", ID: 3}}}
	var got winprint.JobOptions
	var gotName string
	d := winDestination(p, func(_ context.Context, name string, _ []byte, o winprint.JobOptions) error {
		gotName, got = name, o
		return nil
	})
	if d.ID != `win:\\srv\Laser` || d.DefaultPaper != "A4" || len(d.Papers) != 2 || d.Papers[1].ID != "9" ||
		d.Papers[0].W != 816 || len(d.Qualities) != 3 || len(d.Sources) != 2 || !d.Collate || d.MaxCopies != 20 {
		t.Fatalf("destination %+v", d)
	}
	job := PrintJob{Title: "T", Copies: 2, TwoSided: true, ShortEdge: true, Color: false, PaperID: "9", Uncollate: true,
		Quality: "high", Source: "Tray 2", Settings: engine.PrintSettings{Landscape: true, PaperWidth: 793.7, PaperHeight: 1122.5}}
	if err := d.Send(context.Background(), []byte("%PDF"), job); err != nil {
		t.Fatal(err)
	}
	want := winprint.JobOptions{Title: "T", Copies: 2, Uncollate: true, PaperID: 9, Landscape: true, Duplex: winprint.DuplexShort,
		SetColor: true, Color: false, DPI: 1200, Bin: 3}
	got.PaperW, got.PaperH = 0, 0
	if gotName != p.Name || got != want {
		t.Fatalf("job %+v\nwant %+v", got, want)
	}
	// unknown paper ids, sources and a printer without duplex/colour
	q := winprint.Printer{Name: "Plain"}
	o := winJobOptions(q, PrintJob{PaperID: "9", Source: "x", TwoSided: true, Color: true, Uncollate: true, Quality: "draft"})
	if o.PaperID != 0 || o.Bin != 0 || o.Duplex != -1 || o.SetColor || o.Uncollate || o.DPI != 0 {
		t.Fatalf("plain %+v", o)
	}
}
