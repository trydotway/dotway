package computer

import (
	"os"
	"runtime"
	"testing"
	"unsafe"
)

func TestWGCStaticABILayout(t *testing.T) {
	if got := unsafe.Sizeof(wgcSize{}); got != 8 {
		t.Fatalf("wgcSize ABI changed: %d", got)
	}
	if got := unsafe.Sizeof(d3d11SampleDesc{}); got != 8 {
		t.Fatalf("D3D11_SAMPLE_DESC ABI changed: %d", got)
	}
	if got := unsafe.Sizeof(d3d11Texture2DDesc{}); got != 44 {
		t.Fatalf("D3D11_TEXTURE2D_DESC ABI changed: %d", got)
	}
	if got := unsafe.Sizeof(d3d11MappedSubresource{}); got != 16 {
		t.Fatalf("D3D11_MAPPED_SUBRESOURCE ABI changed: %d", got)
	}
	size := wgcSize{Width: 0x11223344, Height: 0x55667788}
	if got, want := uint64(packWGCSize(size)), uint64(0x5566778811223344); got != want {
		t.Fatalf("SizeInt32 Win64 packing got 0x%x want 0x%x", got, want)
	}
}

func TestNativeWGCRuntimeAvailabilityDiagnostic(t *testing.T) {
	if os.Getenv("DOTWAY_NATIVE_FIXTURE_WGC_DIAGNOSTIC") != "1" {
		t.Skip("set DOTWAY_NATIVE_FIXTURE_WGC_DIAGNOSTIC=1 for the read-only WGC runtime diagnostic")
	}
	if !wgcRuntimeAvailable() {
		t.Fatal("required WGC/D3D11 runtime entry points are unavailable")
	}

	desktop := New()
	before, beforeErr := desktop.ActiveWindow(t.Context())

	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	status, _, _ := wgcRoInitialize.Call(wgcROInitMultithreaded)
	roInitialized := !dxgiFailed(status)
	if dxgiFailed(status) && uint32(status) != wgcRPCChangedMode {
		t.Fatal(wgcHRESULT("RoInitialize", status))
	}
	if roInitialized {
		defer wgcRoUninitialize.Call()
	}

	itemFactory, err := wgcActivationFactory("Windows.Graphics.Capture.GraphicsCaptureItem", &wgcCaptureItemInteropIID)
	if err != nil {
		t.Fatal(err)
	}
	itemFactory.release()

	framePoolFactory, err := wgcActivationFactory("Windows.Graphics.Capture.Direct3D11CaptureFramePool", &wgcFramePoolStatics2IID)
	if err != nil {
		t.Fatal(err)
	}
	framePoolFactory.release()

	native, immediate, winrt, err := newWGCDevice()
	if err != nil {
		t.Fatal(err)
	}
	winrt.release()
	immediate.release()
	native.release()

	after, afterErr := desktop.ActiveWindow(t.Context())
	if beforeErr == nil && afterErr == nil && before.WindowID != after.WindowID {
		t.Fatalf("read-only WGC runtime diagnostic changed foreground window: before=%q after=%q", before.WindowID, after.WindowID)
	}
	t.Logf("WGC runtime factories and D3D11/WinRT device bridge available; foreground_unchanged=%v",
		beforeErr != nil || afterErr != nil || before.WindowID == after.WindowID)
}
