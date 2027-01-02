package computer

import (
	"image"
	"testing"
)

func TestFrontWindowBounds(t *testing.T) {
	editor, menu := image.Rect(141, 62, 742, 553), image.Rect(150, 70, 300, 400)
	list := []darwinCGWindow{
		{pid: 7, layer: 3, bounds: image.Rect(0, 0, 1440, 900)}, // an overlay of a remote control program
		{pid: 5, layer: 101, bounds: menu},                      // a menu of the app in front
		{pid: 9, layer: 0, bounds: image.Rect(0, 0, 500, 500)},  // another app above it
		{pid: 5, layer: 0},
		{pid: 5, layer: 0, bounds: editor},
		{pid: 5, layer: 0, bounds: image.Rect(0, 0, 100, 100)},
	}
	if got, ok := frontWindowBounds(list, 5); !ok || got != editor {
		t.Fatalf("window of the app in front: %v %v", got, ok)
	}
	// Only the overlay is left: the app counts as one without a window.
	if got, ok := frontWindowBounds(list, 7); ok {
		t.Fatalf("overlay taken as a window: %v", got)
	}
	if _, ok := frontWindowBounds(nil, 5); ok {
		t.Fatal("window without a list")
	}
}

// Input for one app must never land on a window above it, whoever owns that.
func TestWindowOfApp(t *testing.T) {
	list := []darwinCGWindow{
		{number: 40, pid: 9, layer: 25, bounds: image.Rect(0, 0, 100, 30)},   // a banner of another app
		{number: 41, pid: 5, layer: 101, bounds: image.Rect(50, 20, 90, 80)}, // a menu of this app
		{number: 42, pid: 5, bounds: image.Rect(0, 0, 100, 100)},
		{number: 43, pid: 7, bounds: image.Rect(0, 0, 300, 300)},
	}
	for name, tc := range map[string]struct {
		p      image.Point
		number uint32
		ok     bool
	}{
		"own window":           {image.Pt(10, 60), 42, true},
		"own menu":             {image.Pt(60, 50), 41, true},
		"banner above it":      {image.Pt(10, 10), 40, false},
		"banner above menu":    {image.Pt(60, 25), 40, false},
		"window behind it":     {image.Pt(200, 200), 43, false},
		"nothing at the point": {image.Pt(900, 900), 0, false},
	} {
		if number, ok := windowOfApp(list, 0, 5, tc.p); ok != tc.ok || number != tc.number {
			t.Errorf("%s: %d %v", name, number, ok)
		}
	}
	if _, ok := windowOfApp([]darwinCGWindow{{pid: 5, bounds: image.Rect(0, 0, 9, 9)}}, 0, 5, image.Pt(1, 1)); ok {
		t.Error("window without a number accepted")
	}
}

func TestQuestionFitsBadge(t *testing.T) {
	options := []PromptOption{{ID: "yes", Label: "Đồng ý", Icon: "circle-check"}, {ID: "no", Label: "Không đồng ý", Icon: "circle-x"}}
	for question, want := range map[string]bool{
		"Cho AI mở TextEdit trống để chụp, bấm và gõ thử? Không lưu, 5 phút.":                true,
		"Cho AI mở TextEdit trống, chụp cửa sổ đó, bấm và gõ thử? Không lưu, khoảng 5 phút.": false, // four lines
	} {
		p := BadgePrompt{Question: question, Icon: "shield-check", Options: options}
		if err := p.Validate(); err != nil {
			t.Fatal(err)
		}
		if got := questionFitsBadge(p); got != want {
			t.Errorf("%q fits: %v", question, got)
		}
	}
}

func TestIsolatedMacWindow(t *testing.T) {
	w := Window{PID: 5, cgNumber: 42, Controllable: true, ScopeID: "safari", RootOwnerID: "owner"}
	r := image.Rect(0, 0, 98, 100)
	target := darwinCGWindow{number: 42, pid: 5, bounds: r, title: "QA"}
	sibling := darwinCGWindow{number: 43, pid: 5, bounds: r, title: "cover"}
	overlay := darwinCGWindow{number: 44, pid: 6, layer: 1, bounds: r}
	if got, err := captureSurface([]darwinCGWindow{overlay, sibling, target}, w); err != nil || got != target {
		t.Fatalf("capture %v %v", got, err)
	}
	if _, err := captureSurface([]darwinCGWindow{sibling, overlay}, w); err == nil {
		t.Fatal("unrelated replacement")
	}
	target.pid = 7
	if _, err := captureSurface([]darwinCGWindow{target}, w); err == nil {
		t.Fatal("reused window number")
	}
	if !SameInputSurface(w, w) {
		t.Fatal("matching window refused")
	}
	hit := w
	hit.cgNumber = 43
	if SameInputSurface(w, hit) {
		t.Fatal("sibling click accepted")
	}
	if got := WithCaptureWindow(t.Context(), w).Value(captureWindowKey{}); got != w {
		t.Fatal("capture lost target")
	}
}
