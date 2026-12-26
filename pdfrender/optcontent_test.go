package pdfrender

import (
	"fmt"
	"strings"
	"testing"
)

func TestOptionalContentVE(t *testing.T) {
	// OCG 5 is ON, OCG 6 is OFF.
	// MD1 (7): /VE [/And 5 0 R [/Not 6 0 R]] -> true (paints red at (10,10))
	// MD2 (8): /VE [/Or 6 0 R [/Not 5 0 R]]  -> false (must NOT paint blue at (30,10))
	// MD3 (9): /VE [/Not 5 0 R] with /OCGs [5 0 R] /P /AllOn -> /VE takes precedence -> false (must NOT paint green at (50,10))
	// MD4 (10): /VE [/Or 6 0 R 11 0 R] where 11 is indirect array [/And 5 0 R [/Not 6 0 R]] -> true (paints red at (70,10))
	objs := []string{
		"<< /Type /Catalog /Pages 2 0 R /OCProperties << /OCGs [5 0 R 6 0 R] /D << /OFF [6 0 R] >> >> >>",
		"<< /Type /Pages /Kids [3 0 R] /Count 1 >>",
		"<< /Type /Page /Parent 2 0 R /MediaBox [0 0 100 100] /Contents 4 0 R /Resources << /Properties << /M1 7 0 R /M2 8 0 R /M3 9 0 R /M4 10 0 R >> >> >>",
		stream("", ""+
			"/OC /M1 BDC 1 0 0 rg 5 5 15 15 re f EMC "+
			"/OC /M2 BDC 0 0 1 rg 25 5 15 15 re f EMC "+
			"/OC /M3 BDC 0 1 0 rg 45 5 15 15 re f EMC "+
			"/OC /M4 BDC 1 0 0 rg 65 5 15 15 re f EMC"),
		"<< /Type /OCG /Name (on) >>",
		"<< /Type /OCG /Name (off) >>",
		"<< /Type /OCMD /VE [/And 5 0 R [/Not 6 0 R]] >>",
		"<< /Type /OCMD /VE [/Or 6 0 R [/Not 5 0 R]] >>",
		"<< /Type /OCMD /OCGs [5 0 R] /P /AllOn /VE [/Not 5 0 R] >>",
		"<< /Type /OCMD /VE [/Or 6 0 R 11 0 R] >>",
		"[/And 5 0 R [/Not 6 0 R]]",
	}
	img := render(t, buildPDF(objs, ""), 1)
	if p := px(img, 12, 88); !near(p, 255, 0, 0) {
		t.Errorf("M1 (/And on (/Not off)) should paint red, got %v", p)
	}
	if p := px(img, 32, 88); !near(p, 255, 255, 255) {
		t.Errorf("M2 (/Or off (/Not on)) should be hidden, got %v", p)
	}
	if p := px(img, 52, 88); !near(p, 255, 255, 255) {
		t.Errorf("M3 (/VE overrides /OCGs+/P) should be hidden, got %v", p)
	}
	if p := px(img, 72, 88); !near(p, 255, 0, 0) {
		t.Errorf("M4 (indirect sub-array) should paint red, got %v", p)
	}
}

func TestOptionalContentOCMDAllOn(t *testing.T) {
	// Every OCG is ON (ocOff is empty). An OCMD with /P /AllOff, /P /AnyOff,
	// or /VE [/Not 5 0 R] must still hide content.
	objs := []string{
		"<< /Type /Catalog /Pages 2 0 R /OCProperties << /OCGs [5 0 R] /D << /BaseState /ON >> >> >>",
		"<< /Type /Pages /Kids [3 0 R] /Count 1 >>",
		"<< /Type /Page /Parent 2 0 R /MediaBox [0 0 100 100] /Contents 4 0 R /Resources << /Properties << /AllOff 6 0 R /AnyOff 7 0 R /NotOn 8 0 R >> >> >>",
		stream("", ""+
			"/OC /AllOff BDC 1 0 0 rg 5 5 20 20 re f EMC "+
			"/OC /AnyOff BDC 0 1 0 rg 35 5 20 20 re f EMC "+
			"/OC /NotOn  BDC 0 0 1 rg 65 5 20 20 re f EMC"),
		"<< /Type /OCG /Name (on) >>",
		"<< /Type /OCMD /OCGs [5 0 R] /P /AllOff >>",
		"<< /Type /OCMD /OCGs [5 0 R] /P /AnyOff >>",
		"<< /Type /OCMD /VE [/Not 5 0 R] >>",
	}
	img := render(t, buildPDF(objs, ""), 1)
	if p := px(img, 15, 85); !near(p, 255, 255, 255) {
		t.Errorf("AllOff with all OCGs on should be hidden, got %v", p)
	}
	if p := px(img, 45, 85); !near(p, 255, 255, 255) {
		t.Errorf("AnyOff with all OCGs on should be hidden, got %v", p)
	}
	if p := px(img, 75, 85); !near(p, 255, 255, 255) {
		t.Errorf("VE [/Not on] with all OCGs on should be hidden, got %v", p)
	}
}

func TestOptionalContentASView(t *testing.T) {
	// OCG 5: BaseState ON, /AS /Event /View sets it OFF via /Usage /View /ViewState /OFF (e.g. print-only watermark).
	// OCG 6: in /OFF, /AS /Event /View sets it ON via /Usage /View /ViewState /ON (screen-only layer).
	// OCG 7: BaseState ON, /AS /Event /Print only (ViewState absent) -> stays ON when viewing.
	objs := []string{
		"<< /Type /Catalog /Pages 2 0 R /OCProperties << /OCGs [5 0 R 6 0 R 7 0 R] /D << /BaseState /ON /OFF [6 0 R] /AS [" +
			"<< /Event /View /OCGs [5 0 R 6 0 R] /Category [/View] >> " +
			"<< /Event /Print /OCGs [7 0 R] /Category [/Print] >>" +
			"] >> >> >>",
		"<< /Type /Pages /Kids [3 0 R] /Count 1 >>",
		"<< /Type /Page /Parent 2 0 R /MediaBox [0 0 100 100] /Contents 4 0 R /Resources << /Properties << /PrintOnly 5 0 R /ScreenOnly 6 0 R /NoPrint 7 0 R >> >> >>",
		stream("", ""+
			"/OC /PrintOnly  BDC 1 0 0 rg 5 5 20 20 re f EMC "+
			"/OC /ScreenOnly BDC 0 1 0 rg 35 5 20 20 re f EMC "+
			"/OC /NoPrint    BDC 0 0 1 rg 65 5 20 20 re f EMC"),
		"<< /Type /OCG /Name (print-only) /Usage << /View << /ViewState /OFF >> /Print << /PrintState /ON >> >> >>",
		"<< /Type /OCG /Name (screen-only) /Usage << /View << /ViewState /ON >> /Print << /PrintState /OFF >> >> >>",
		"<< /Type /OCG /Name (no-print) /Usage << /Print << /PrintState /OFF >> >> >>",
	}
	img := render(t, buildPDF(objs, ""), 1)
	if p := px(img, 15, 85); !near(p, 255, 255, 255) {
		t.Errorf("PrintOnly layer should be hidden in view mode, got %v", p)
	}
	if p := px(img, 45, 85); !near(p, 0, 255, 0) {
		t.Errorf("ScreenOnly layer should be visible in view mode, got %v", p)
	}
	if p := px(img, 75, 85); !near(p, 0, 0, 255) {
		t.Errorf("NoPrint layer (Event=Print only) should stay visible in view mode, got %v", p)
	}
}

func TestOptionalContentVEHostile(t *testing.T) {
	// Cyclic /VE array (object 6 references itself) and deeply nested /VE array
	// must not panic or hang.
	deep := strings.Repeat("[/Not ", 200) + "5 0 R" + strings.Repeat("]", 200)
	objs := []string{
		"<< /Type /Catalog /Pages 2 0 R /OCProperties << /OCGs [5 0 R] /D << /OFF [5 0 R] >> >> >>",
		"<< /Type /Pages /Kids [3 0 R] /Count 1 >>",
		"<< /Type /Page /Parent 2 0 R /MediaBox [0 0 100 100] /Contents 4 0 R /Resources << /Properties << /Cyc 7 0 R /Deep 8 0 R >> >> >>",
		stream("", "/OC /Cyc BDC 1 0 0 rg 0 0 50 50 re f EMC /OC /Deep BDC 0 0 1 rg 50 0 50 50 re f EMC"),
		"<< /Type /OCG /Name (g) >>",
		"[/And 6 0 R 6 0 R]",
		"<< /Type /OCMD /VE 6 0 R >>",
		fmt.Sprintf("<< /Type /OCMD /VE %s >>", deep),
	}
	// Must complete quickly without panic.
	_ = render(t, buildPDF(objs, ""), 1)
}
