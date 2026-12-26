package computer

import (
	"context"
	"errors"
	"fmt"
	"image"
	"os"
	"syscall"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

const (
	dxgiDirtyQualified = false

	dxgiFactoryEnumAdapters    = 7
	dxgiAdapterEnumOutputs     = 7
	dxgiOutputGetDesc          = 7
	dxgiOutput1DuplicateOutput = 22

	dxgiDupAcquireNextFrame = 8
	dxgiDupGetDirtyRects    = 9
	dxgiDupGetMoveRects     = 10
	dxgiDupReleaseFrame     = 14

	d3dDriverTypeUnknown = 0
	d3d11SDKVersion      = 7

	dxgiErrorNotFound    = uint32(0x887a0002)
	dxgiErrorMoreData    = uint32(0x887a0003)
	dxgiErrorAccessLost  = uint32(0x887a0026)
	dxgiErrorWaitTimeout = uint32(0x887a0027)

	dxgiMetadataLimit = 4 << 20
)

var (
	dxgiDLL            = windows.NewLazySystemDLL("dxgi.dll")
	dxgiCreateFactory1 = dxgiDLL.NewProc("CreateDXGIFactory1")
	d3d11DLL           = windows.NewLazySystemDLL("d3d11.dll")
	d3d11CreateDevice  = d3d11DLL.NewProc("D3D11CreateDevice")
	dxgiFactory1IID    = windows.GUID{Data1: 0x770aae78, Data2: 0xf26f, Data3: 0x4dba, Data4: [8]byte{0xa8, 0x29, 0x25, 0x3c, 0x83, 0xd1, 0xb3, 0x87}}
	dxgiOutput1IID     = windows.GUID{Data1: 0x00cddea8, Data2: 0x939b, Data3: 0x4b83, Data4: [8]byte{0xa3, 0x40, 0xa6, 0x85, 0x22, 0x66, 0x66, 0xcc}}
)

type dxgiCOM struct {
	vtable *[64]uintptr
}

func (o *dxgiCOM) release() {
	if o != nil && o.vtable != nil {
		syscall.SyscallN(o.vtable[2], uintptr(unsafe.Pointer(o)))
	}
}

// call invokes one COM method. Callers convert pointers to Go variables inside
// the argument list; uintptrescapes keeps those variables on the heap and
// alive for the call. Without it a stack move during the call leaves the
// native side writing through a stale address.
//
//go:uintptrescapes
func (o *dxgiCOM) call(method int, args ...uintptr) uintptr {
	if o == nil || o.vtable == nil || method < 0 || method >= len(o.vtable) || o.vtable[method] == 0 {
		return uintptr(0x80004005) // E_FAIL
	}
	status, _, _ := syscall.SyscallN(o.vtable[method], append([]uintptr{uintptr(unsafe.Pointer(o))}, args...)...)
	return status
}

func (o *dxgiCOM) query(iid *windows.GUID) (*dxgiCOM, error) {
	if o == nil || iid == nil {
		return nil, ErrUnavailable
	}
	var out *dxgiCOM
	status := o.call(0, uintptr(unsafe.Pointer(iid)), uintptr(unsafe.Pointer(&out)))
	if dxgiFailed(status) || out == nil {
		return nil, dxgiError("QueryInterface", status)
	}
	return out, nil
}

func (o *dxgiCOM) acquireNextFrame(timeout uint32, info *dxgiFrameInfo, resource **dxgiCOM) uintptr {
	return o.call(
		dxgiDupAcquireNextFrame,
		uintptr(timeout),
		uintptr(unsafe.Pointer(info)),
		uintptr(unsafe.Pointer(resource)),
	)
}

func dxgiFailed(status uintptr) bool { return int32(status) < 0 }

func dxgiError(operation string, status uintptr) error {
	return fmt.Errorf("%w: %s returned HRESULT 0x%08x", ErrUnavailable, operation, uint32(status))
}

func dxgiStatus(status uintptr, want uint32) bool { return uint32(status) == want }

type dxgiOutputDesc struct {
	DeviceName         [32]uint16
	DesktopCoordinates winRect
	AttachedToDesktop  int32
	Rotation           uint32
	Monitor            windows.Handle
}

type dxgiPointerPosition struct {
	Position struct {
		X, Y int32
	}
	Visible int32
}

type dxgiFrameInfo struct {
	LastPresentTime           int64
	LastMouseUpdateTime       int64
	AccumulatedFrames         uint32
	RectsCoalesced            int32
	ProtectedContentMaskedOut int32
	PointerPosition           dxgiPointerPosition
	TotalMetadataBufferSize   uint32
	PointerShapeBufferSize    uint32
}

type dxgiMoveRect struct {
	SourcePoint struct {
		X, Y int32
	}
	DestinationRect winRect
}

type dxgiDamageWatch struct {
	adapter     *dxgiCOM
	output      *dxgiCOM
	device      *dxgiCOM
	context     *dxgiCOM
	duplication *dxgiCOM
	outputRect  image.Rectangle
	windowRect  image.Rectangle
	closed      bool
}

func dxgiDirtyEnabled() bool {
	return dxgiDirtyQualified || os.Getenv("DOTWAY_NATIVE_FIXTURE_DXGI_DIRTY") == "1"
}

func dxgiRuntimeAvailable() bool {
	return dxgiCreateFactory1.Find() == nil && d3d11CreateDevice.Find() == nil
}

func (winDesktop) CaptureFeatures(ctx context.Context) (string, string) {
	if ctx.Err() != nil {
		return "none", "none"
	}
	damage := "hash"
	if dxgiDirtyEnabled() && dxgiRuntimeAvailable() {
		damage = "dxgi_dirty"
	}
	capture := "printwindow"
	if wgcEnabled() && wgcRuntimeAvailable() {
		capture = "wgc"
	}
	return capture, damage
}

func (winDesktop) StartDamageWatch(ctx context.Context, expected Window) (DamageWatch, error) {
	if !dxgiDirtyEnabled() || !dxgiRuntimeAvailable() {
		return nil, ErrUnavailable
	}
	if expected.WindowID == "" || expected.ScopeID == "" || expected.PID <= 0 || !expected.Controllable || expected.Bounds.Width <= 0 || expected.Bounds.Height <= 0 {
		return nil, ErrScopeDenied
	}
	current, err := (winDesktop{}).ActiveWindow(ctx)
	if err != nil || !SameSemanticWindow(expected, current) {
		return nil, errors.Join(ErrScopeDenied, err)
	}
	end, err := beginWindows(ctx)
	if err != nil {
		return nil, err
	}
	defer end()
	return openDXGIDamageWatch(expected)
}

type dxgiOutputCandidate struct {
	adapter, output *dxgiCOM
	desc            dxgiOutputDesc
}

// openDXGIDamageWatch duplicates every attached output the window lies on
// (at most dxgiMaxWatchedOutputs). A window partly off the outputs, or on
// ambiguous overlapping outputs, stays on hash settle (ErrUnavailable).
func openDXGIDamageWatch(expected Window) (DamageWatch, error) {
	var factory *dxgiCOM
	status, _, _ := dxgiCreateFactory1.Call(
		uintptr(unsafe.Pointer(&dxgiFactory1IID)),
		uintptr(unsafe.Pointer(&factory)),
	)
	if dxgiFailed(status) || factory == nil {
		return nil, dxgiError("CreateDXGIFactory1", status)
	}
	defer factory.release()

	windowRect := image.Rect(expected.X, expected.Y, expected.X+expected.Width, expected.Y+expected.Height)
	var candidates []dxgiOutputCandidate
	defer func() {
		for _, candidate := range candidates {
			candidate.output.release()
			candidate.adapter.release()
		}
	}()
	for adapterIndex := uint32(0); adapterIndex < 32; adapterIndex++ {
		var adapter *dxgiCOM
		status = factory.call(dxgiFactoryEnumAdapters, uintptr(adapterIndex), uintptr(unsafe.Pointer(&adapter)))
		if dxgiStatus(status, dxgiErrorNotFound) {
			break
		}
		if dxgiFailed(status) || adapter == nil {
			continue
		}
		for outputIndex := uint32(0); outputIndex < 32 && len(candidates) < 64; outputIndex++ {
			var output *dxgiCOM
			status = adapter.call(dxgiAdapterEnumOutputs, uintptr(outputIndex), uintptr(unsafe.Pointer(&output)))
			if dxgiStatus(status, dxgiErrorNotFound) {
				break
			}
			if dxgiFailed(status) || output == nil {
				continue
			}
			var desc dxgiOutputDesc
			status = output.call(dxgiOutputGetDesc, uintptr(unsafe.Pointer(&desc)))
			if dxgiFailed(status) || desc.AttachedToDesktop == 0 {
				output.release()
				continue
			}
			adapter.call(1) // AddRef: each candidate owns one adapter reference
			candidates = append(candidates, dxgiOutputCandidate{adapter: adapter, output: output, desc: desc})
		}
		adapter.release()
	}
	rects := make([]image.Rectangle, len(candidates))
	for i, candidate := range candidates {
		rects[i] = candidate.desc.DesktopCoordinates.image()
	}
	picked, ok := dxgiSelectOutputs(windowRect, rects, dxgiMaxWatchedOutputs)
	if !ok {
		return nil, fmt.Errorf("%w: the active window is not entirely on DXGI outputs that can be watched", ErrUnavailable)
	}
	parts := make([]*dxgiDamageWatch, 0, len(picked))
	for _, i := range picked {
		part, err := openDXGIOutputWatch(candidates[i], windowRect)
		if err != nil {
			for _, open := range parts {
				_ = open.Close()
			}
			return nil, err
		}
		parts = append(parts, part)
	}
	if len(parts) == 1 {
		return parts[0], nil
	}
	return &dxgiMultiWatch{parts: parts}, nil
}

// openDXGIOutputWatch takes its own references; the candidate keeps its own.
func openDXGIOutputWatch(candidate dxgiOutputCandidate, windowRect image.Rectangle) (*dxgiDamageWatch, error) {
	output1, err := candidate.output.query(&dxgiOutput1IID)
	if err != nil {
		return nil, err
	}
	adapter := candidate.adapter
	adapter.call(1) // AddRef for this watch

	var device, immediate *dxgiCOM
	status, _, _ := d3d11CreateDevice.Call(
		uintptr(unsafe.Pointer(adapter)),
		d3dDriverTypeUnknown,
		0,
		0,
		0,
		0,
		d3d11SDKVersion,
		uintptr(unsafe.Pointer(&device)),
		0,
		uintptr(unsafe.Pointer(&immediate)),
	)
	if dxgiFailed(status) || device == nil || immediate == nil {
		output1.release()
		adapter.release()
		if device != nil {
			device.release()
		}
		if immediate != nil {
			immediate.release()
		}
		return nil, dxgiError("D3D11CreateDevice", status)
	}

	var duplication *dxgiCOM
	status = output1.call(dxgiOutput1DuplicateOutput, uintptr(unsafe.Pointer(device)), uintptr(unsafe.Pointer(&duplication)))
	if dxgiFailed(status) || duplication == nil {
		immediate.release()
		device.release()
		output1.release()
		adapter.release()
		return nil, dxgiError("IDXGIOutput1::DuplicateOutput", status)
	}

	return &dxgiDamageWatch{
		adapter: adapter, output: output1, device: device, context: immediate, duplication: duplication,
		outputRect: candidate.desc.DesktopCoordinates.image(), windowRect: windowRect,
	}, nil
}

// dxgiMultiWatch wakes when any duplicated output reports damage over the
// window. Outputs are polled in short slices; frames that arrive on one
// output while another is polled accumulate and are read on its next turn.
type dxgiMultiWatch struct {
	parts  []*dxgiDamageWatch
	closed bool
}

const dxgiMultiSlice = 8 * time.Millisecond

func (m *dxgiMultiWatch) Signal() string { return "dxgi_dirty" }

func (m *dxgiMultiWatch) Wait(ctx context.Context, wait time.Duration) (bool, error) {
	if m == nil || m.closed || len(m.parts) == 0 {
		return false, ErrUnavailable
	}
	deadline := time.Now().Add(max(wait, time.Millisecond))
	for {
		for _, part := range m.parts {
			slice := min(max(time.Until(deadline)/time.Duration(len(m.parts)), time.Millisecond), dxgiMultiSlice)
			changed, err := part.Wait(ctx, slice)
			if err != nil || changed {
				return changed, err
			}
		}
		if !time.Now().Before(deadline) {
			return false, nil
		}
	}
}

func (m *dxgiMultiWatch) Close() error {
	if m == nil || m.closed {
		return nil
	}
	m.closed = true
	for _, part := range m.parts {
		_ = part.Close()
	}
	return nil
}

var _ DamageWatch = (*dxgiMultiWatch)(nil)

func (w *dxgiDamageWatch) Signal() string { return "dxgi_dirty" }

func (w *dxgiDamageWatch) Wait(ctx context.Context, wait time.Duration) (bool, error) {
	if w == nil || w.closed || w.duplication == nil {
		return false, ErrUnavailable
	}
	if err := ctx.Err(); err != nil {
		return false, err
	}
	timeout := uint32(max(wait.Milliseconds(), 1))
	if timeout > 250 {
		timeout = 250
	}
	var info dxgiFrameInfo
	var resource *dxgiCOM
	status := w.duplication.acquireNextFrame(timeout, &info, &resource)
	if dxgiStatus(status, dxgiErrorWaitTimeout) {
		return false, nil
	}
	if dxgiStatus(status, dxgiErrorAccessLost) {
		return false, fmt.Errorf("%w: DXGI desktop duplication access was lost; recreate the watcher", ErrWindowChanging)
	}
	if dxgiFailed(status) {
		return false, dxgiError("IDXGIOutputDuplication::AcquireNextFrame", status)
	}
	if resource != nil {
		defer resource.release()
	}
	defer w.duplication.call(dxgiDupReleaseFrame)

	if info.LastPresentTime == 0 {
		return false, nil // pointer-only update
	}
	if info.TotalMetadataBufferSize > dxgiMetadataLimit {
		return false, fmt.Errorf("%w: DXGI metadata exceeds the bounded limit", ErrUnavailable)
	}

	moved, err := w.moveRectsIntersect()
	if err != nil {
		return false, err
	}
	if moved {
		return true, nil
	}
	return w.dirtyRectsIntersect()
}

func (w *dxgiDamageWatch) dirtyRectsIntersect() (bool, error) {
	var required uint32
	status := w.duplication.call(dxgiDupGetDirtyRects, 0, 0, uintptr(unsafe.Pointer(&required)))
	if required == 0 && !dxgiFailed(status) {
		return false, nil
	}
	if required > dxgiMetadataLimit || required%uint32(unsafe.Sizeof(winRect{})) != 0 {
		return false, fmt.Errorf("%w: invalid DXGI dirty-rect metadata size", ErrUnavailable)
	}
	if !dxgiStatus(status, dxgiErrorMoreData) && dxgiFailed(status) {
		return false, dxgiError("IDXGIOutputDuplication::GetFrameDirtyRects(size)", status)
	}
	rects := make([]winRect, int(required)/int(unsafe.Sizeof(winRect{})))
	var used uint32
	status = w.duplication.call(
		dxgiDupGetDirtyRects,
		uintptr(required),
		uintptr(unsafe.Pointer(&rects[0])),
		uintptr(unsafe.Pointer(&used)),
	)
	if dxgiFailed(status) {
		return false, dxgiError("IDXGIOutputDuplication::GetFrameDirtyRects", status)
	}
	count := min(len(rects), int(used)/int(unsafe.Sizeof(winRect{})))
	for _, rect := range rects[:count] {
		if w.outputLocalRect(rect).Overlaps(w.windowRect) {
			return true, nil
		}
	}
	return false, nil
}

func (w *dxgiDamageWatch) moveRectsIntersect() (bool, error) {
	var required uint32
	status := w.duplication.call(dxgiDupGetMoveRects, 0, 0, uintptr(unsafe.Pointer(&required)))
	if required == 0 && !dxgiFailed(status) {
		return false, nil
	}
	size := uint32(unsafe.Sizeof(dxgiMoveRect{}))
	if required > dxgiMetadataLimit || required%size != 0 {
		return false, fmt.Errorf("%w: invalid DXGI move-rect metadata size", ErrUnavailable)
	}
	if !dxgiStatus(status, dxgiErrorMoreData) && dxgiFailed(status) {
		return false, dxgiError("IDXGIOutputDuplication::GetFrameMoveRects(size)", status)
	}
	rects := make([]dxgiMoveRect, int(required/size))
	var used uint32
	status = w.duplication.call(
		dxgiDupGetMoveRects,
		uintptr(required),
		uintptr(unsafe.Pointer(&rects[0])),
		uintptr(unsafe.Pointer(&used)),
	)
	if dxgiFailed(status) {
		return false, dxgiError("IDXGIOutputDuplication::GetFrameMoveRects", status)
	}
	count := min(len(rects), int(used/size))
	for _, move := range rects[:count] {
		dst := w.outputLocalRect(move.DestinationRect)
		src := image.Rect(
			int(move.SourcePoint.X)+w.outputRect.Min.X,
			int(move.SourcePoint.Y)+w.outputRect.Min.Y,
			int(move.SourcePoint.X)+w.outputRect.Min.X+dst.Dx(),
			int(move.SourcePoint.Y)+w.outputRect.Min.Y+dst.Dy(),
		)
		if dst.Overlaps(w.windowRect) || src.Overlaps(w.windowRect) {
			return true, nil
		}
	}
	return false, nil
}

func (w *dxgiDamageWatch) outputLocalRect(rect winRect) image.Rectangle {
	local := rect.image()
	return local.Add(w.outputRect.Min)
}

func (w *dxgiDamageWatch) Close() error {
	if w == nil || w.closed {
		return nil
	}
	w.closed = true
	if w.duplication != nil {
		w.duplication.release()
		w.duplication = nil
	}
	if w.context != nil {
		w.context.release()
		w.context = nil
	}
	if w.device != nil {
		w.device.release()
		w.device = nil
	}
	if w.output != nil {
		w.output.release()
		w.output = nil
	}
	if w.adapter != nil {
		w.adapter.release()
		w.adapter = nil
	}
	return nil
}

var _ DamageWatchProvider = winDesktop{}
var _ DamageWatch = (*dxgiDamageWatch)(nil)
var _ CaptureFeatureReporter = winDesktop{}
