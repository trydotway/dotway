//go:build linux && !android && cgo && pipewire

package computer

import (
	"bytes"
	"testing"

	"github.com/godbus/dbus/v5"
)

func TestW12PipeWireTargetPrefersPortalSerial(t *testing.T) {
	target, err := waylandPipeWireTarget(waylandScreenCastStream{
		NodeID: 77,
		Properties: map[string]dbus.Variant{
			"pipewire-serial": dbus.MakeVariant(uint64(9001)),
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if target != "9001" {
		t.Fatalf("target=%q want portal serial 9001", target)
	}

	target, err = waylandPipeWireTarget(waylandScreenCastStream{NodeID: 77})
	if err != nil {
		t.Fatal(err)
	}
	if target != "77" {
		t.Fatalf("legacy target=%q want node id 77", target)
	}
}

func TestW12PipeWirePixelConversion(t *testing.T) {
	tests := []struct {
		format string
		src    []byte
		want   []byte
	}{
		{"RGBA", []byte{1, 2, 3, 4, 5, 6, 7, 8}, []byte{1, 2, 3, 255, 5, 6, 7, 255}},
		{"RGBx", []byte{1, 2, 3, 99, 5, 6, 7, 88}, []byte{1, 2, 3, 255, 5, 6, 7, 255}},
		{"BGRA", []byte{3, 2, 1, 4, 7, 6, 5, 8}, []byte{1, 2, 3, 255, 5, 6, 7, 255}},
		{"BGRx", []byte{3, 2, 1, 99, 7, 6, 5, 88}, []byte{1, 2, 3, 255, 5, 6, 7, 255}},
	}
	for _, tc := range tests {
		t.Run(tc.format, func(t *testing.T) {
			got, err := pipeWireConvertFixture(tc.format, tc.src, 2, 1, 8)
			if err != nil {
				t.Fatal(err)
			}
			if !bytes.Equal(got, tc.want) {
				t.Fatalf("got=%v want=%v", got, tc.want)
			}
		})
	}
}

func TestW12PipeWirePixelConversionHonorsStride(t *testing.T) {
	src := []byte{
		3, 2, 1, 0, 7, 6, 5, 0, 9, 9, 9, 9,
		13, 12, 11, 0, 17, 16, 15, 0, 8, 8, 8, 8,
	}
	got, err := pipeWireConvertFixture("BGRx", src, 2, 2, 12)
	if err != nil {
		t.Fatal(err)
	}
	want := []byte{
		1, 2, 3, 255, 5, 6, 7, 255,
		11, 12, 13, 255, 15, 16, 17, 255,
	}
	if !bytes.Equal(got, want) {
		t.Fatalf("got=%v want=%v", got, want)
	}
}

func TestW12PipeWireBuildTagEnablesReader(t *testing.T) {
	if !waylandPipeWireAvailable() || newWaylandPipeWireFrameSource() == nil {
		t.Fatal("pipewire-tagged build did not enable frame reader")
	}
}
