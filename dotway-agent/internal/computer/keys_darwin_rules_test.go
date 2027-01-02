package computer

import (
	"image"
	"reflect"
	"testing"
)

// macOS keeps the modifiers of the last event. A chord that does not let them
// go turns the text after it into shortcuts.
func TestAChordLetsItsModifiersGo(t *testing.T) {
	got := chordSteps(45, ModMeta|ModShift)
	want := []keyStep{
		{56, true, ModShift}, {55, true, ModShift | ModMeta},
		{45, true, ModShift | ModMeta}, {45, false, ModShift | ModMeta},
		{55, false, ModShift}, {56, false, 0},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("%v", got)
	}
	if got = chordSteps(53, 0); !reflect.DeepEqual(got, []keyStep{{53, true, 0}, {53, false, 0}}) {
		t.Fatalf("%v", got)
	}
	for mods := Modifier(0); mods <= ModCtrl|ModAlt|ModShift|ModMeta; mods++ {
		steps := chordSteps(0, mods)
		if last := steps[len(steps)-1]; last.mods != 0 && mods != 0 || last.down {
			t.Errorf("%v ends with %v", mods, last)
		}
	}
}

func TestFirstDarwinWindowIsTheFrontOne(t *testing.T) {
	a := image.Rect(0, 25, 1440, 824)
	list := []darwinCGWindow{
		{number: 9, pid: 5, layer: 25, bounds: a},
		{number: 8, pid: 7, bounds: a},
		{number: 7, pid: 5, bounds: image.Rect(0, 0, 1, 1)},
		{number: 6, pid: 5, bounds: a},
		{number: 5, pid: 5, bounds: a},
	}
	if got, ok := firstDarwinWindow(list, 5, a); !ok || got.number != 6 {
		t.Fatalf("%v %t", got, ok)
	}
	if _, ok := firstDarwinWindow(list, 4, a); ok {
		t.Fatal("a window of another app")
	}
}
