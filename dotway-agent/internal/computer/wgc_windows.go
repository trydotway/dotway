package computer

import (
	"context"
	"fmt"
	"image"
	"image/color"
	"image/draw"
	"os"
	"runtime"
	"sync"
	"time"
	"unicode/utf16"
	"unsafe"

	"golang.org/x/sys/windows"
)

const (
	wgcQualified = false

	wgcPixelFormatBGRA8 = 87

	wgcItemGetSize         = 7
	wgcInteropCreateWindow = 3
	wgcFramePoolCreateFree = 6
	wgcFramePoolTryNext    = 7
	wgcFramePoolNewSession = 10
	wgcSessionStart        = 6
	wgcSession2SetCursor   = 7
	wgcFrameGetSurface     = 6
	wgcFrameGetContentSize = 8
	wgcDXGIGetInterface    = 3
	wgcClosableClose       = 6

	d3d11DeviceCreateTexture2D = 5
	d3d11Texture2DGetDesc      = 10
	d3d11ContextMap            = 14
	d3d11ContextUnmap          = 15
	d3d11ContextCopyResource   = 47

	d3d11DriverHardware    = 1
	d3d11CreateBGRASupport = 0x20
	d3d11UsageStaging      = 3
	d3d11CPUAccessRead     = 0x20000
	d3d11MapRead           = 1

	wgcFrameTimeout = 700 * time.Millisecond
)

var (
	wgcCombase                = windows.NewLazySystemDLL("combase.dll")
	wgcCoIncrementMTAUsage    = wgcCombase.NewProc("CoIncrementMTAUsage")
	wgcWindowsCreateString    = wgcCombase.NewProc("WindowsCreateString")
	wgcWindowsDeleteString    = wgcCombase.NewProc("WindowsDeleteString")
	wgcRoGetActivationFactory = wgcCombase.NewProc("RoGetActivationFactory")
	wgcCreateDirect3DDevice   = d3d11DLL.NewProc("CreateDirect3D11DeviceFromDXGIDevice")

	wgcCaptureItemInteropIID  = windows.GUID{Data1: 0x3628e81b, Data2: 0x3cac, Data3: 0x4c60, Data4: [8]byte{0xb7, 0xf4, 0x23, 0xce, 0x0e, 0x0c, 0x33, 0x56}}
	wgcCaptureItemIID         = windows.GUID{Data1: 0x79c3f95b, Data2: 0x31f7, Data3: 0x4ec2, Data4: [8]byte{0xa4, 0x64, 0x63, 0x2e, 0xf5, 0xd3, 0x07, 0x60}}
	wgcFramePoolStatics2IID   = windows.GUID{Data1: 0x589b103f, Data2: 0x6bbc, Data3: 0x5df5, Data4: [8]byte{0xa9, 0x91, 0x02, 0xe2, 0x8b, 0x3b, 0x66, 0xd5}}
	wgcDirect3DDeviceIID      = windows.GUID{Data1: 0xa37624ab, Data2: 0x8d5f, Data3: 0x4650, Data4: [8]byte{0x9d, 0x3e, 0x9e, 0xae, 0x3d, 0x9b, 0xc6, 0x70}}
	wgcDXGIDeviceIID          = windows.GUID{Data1: 0x54ec77fa, Data2: 0x1377, Data3: 0x44e6, Data4: [8]byte{0x8c, 0x32, 0x88, 0xfd, 0x5f, 0x44, 0xc8, 0x4c}}
	wgcDXGIInterfaceAccessIID = windows.GUID{Data1: 0xa9b3d012, Data2: 0x3df2, Data3: 0x4ee3, Data4: [8]byte{0xb8, 0xd1, 0x86, 0x95, 0xf4, 0x57, 0xd3, 0xc1}}
	wgcTexture2DIID           = windows.GUID{Data1: 0x6f15aaf2, Data2: 0xd208, Data3: 0x4e89, Data4: [8]byte{0x9a, 0xb4, 0x48, 0x95, 0x35, 0xd3, 0x4f, 0x9c}}
	wgcSession2IID            = windows.GUID{Data1: 0x2c39ae40, Data2: 0x7d2e, Data3: 0x5044, Data4: [8]byte{0x80, 0x4e, 0x8b, 0x67, 0x99, 0xd4, 0xcf, 0x9e}}
	wgcClosableIID            = windows.GUID{Data1: 0x30d5a829, Data2: 0x7fa4, Data3: 0x4026, Data4: [8]byte{0x83, 0xbb, 0xd7, 0x5b, 0xae, 0x4e, 0xa9, 0x9e}}
)

type wgcSize struct {
	Width, Height int32
}

type d3d11SampleDesc struct {
	Count, Quality uint32
}

type d3d11Texture2DDesc struct {
	Width, Height        uint32
	MipLevels, ArraySize uint32
	Format               uint32
	Sample               d3d11SampleDesc
	Usage                uint32
	BindFlags            uint32
	CPUAccessFlags       uint32
	MiscFlags            uint32
}

type d3d11MappedSubresource struct {
	Data       unsafe.Pointer
	RowPitch   uint32
	DepthPitch uint32
}

func wgcEnabled() bool {
	return wgcQualified || os.Getenv("DOTWAY_NATIVE_FIXTURE_WGC") == "1"
}

func wgcRuntimeAvailable() bool {
	return wgcCoIncrementMTAUsage.Find() == nil &&
		wgcWindowsCreateString.Find() == nil &&
		wgcWindowsDeleteString.Find() == nil &&
		wgcRoGetActivationFactory.Find() == nil &&
		wgcCreateDirect3DDevice.Find() == nil &&
		d3d11CreateDevice.Find() == nil
}

// wgcKeepRuntime keeps the process-wide multithreaded apartment alive. The
// free-threaded frame pool finishes on Windows threads after Close returns; if
// the last RoUninitialize unloads the runtime first, those threads crash the
// process with an access violation.
var wgcKeepRuntime = sync.OnceValue(func() error {
	var cookie uintptr
	status, _, _ := wgcCoIncrementMTAUsage.Call(uintptr(unsafe.Pointer(&cookie)))
	if dxgiFailed(status) {
		return wgcHRESULT("CoIncrementMTAUsage", status)
	}
	return nil
})

func wgcHRESULT(operation string, status uintptr) error {
	return fmt.Errorf("%w: %s returned HRESULT 0x%08x", ErrUnavailable, operation, uint32(status))
}

func wgcHString(value string) (uintptr, func(), error) {
	runes := utf16.Encode([]rune(value))
	var source *uint16
	if len(runes) > 0 {
		source = &runes[0]
	}
	var handle uintptr
	status, _, _ := wgcWindowsCreateString.Call(
		uintptr(unsafe.Pointer(source)),
		uintptr(uint32(len(runes))),
		uintptr(unsafe.Pointer(&handle)),
	)
	if dxgiFailed(status) || handle == 0 {
		return 0, func() {}, wgcHRESULT("WindowsCreateString", status)
	}
	return handle, func() { wgcWindowsDeleteString.Call(handle) }, nil
}

func wgcActivationFactory(class string, iid *windows.GUID) (*dxgiCOM, error) {
	name, release, err := wgcHString(class)
	if err != nil {
		return nil, err
	}
	defer release()
	var factory *dxgiCOM
	status, _, _ := wgcRoGetActivationFactory.Call(
		name,
		uintptr(unsafe.Pointer(iid)),
		uintptr(unsafe.Pointer(&factory)),
	)
	if dxgiFailed(status) || factory == nil {
		return nil, wgcHRESULT("RoGetActivationFactory "+class, status)
	}
	return factory, nil
}

func wgcClose(object *dxgiCOM) {
	if object == nil {
		return
	}
	closable, err := object.query(&wgcClosableIID)
	if err == nil {
		_ = closable.call(wgcClosableClose)
		closable.release()
	}
}

type wgcCaptureRequest struct {
	ctx     context.Context
	hwnd    uintptr
	rect    image.Rectangle
	clipped image.Rectangle
	reply   chan wgcCaptureReply
}

type wgcCaptureReply struct {
	image image.Image
	err   error
}

var (
	wgcWorkerOnce sync.Once
	wgcWorkerCh   chan wgcCaptureRequest
)

// WGC owns WinRT objects that may outlive one frame internally. Repeated
// RoInitialize/RoUninitialize on short-lived Go calls proved unsafe on the
// Windows host (the second RoInitialize faulted after a clean first capture).
// Keep one MTA apartment pinned to one OS thread and serialize WGC requests.
// Scope/identity is still checked immediately before and after this worker by
// captureScopedWindowWGCWithGrant; the worker receives only a bounded HWND and
// verified geometry and retains no pixels after replying.
func captureWGCWindow(ctx context.Context, hwnd uintptr, rect, clipped image.Rectangle) (image.Image, error) {
	if !wgcEnabled() || !wgcRuntimeAvailable() {
		return nil, ErrUnavailable
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if hwnd == 0 || rect.Empty() || int64(rect.Dx())*int64(rect.Dy()) > MaxCapturePixels {
		return nil, ErrScopeDenied
	}
	wgcWorkerOnce.Do(func() {
		wgcWorkerCh = make(chan wgcCaptureRequest)
		go runWGCWorker(wgcWorkerCh)
	})
	reply := make(chan wgcCaptureReply, 1)
	req := wgcCaptureRequest{ctx: ctx, hwnd: hwnd, rect: rect, clipped: clipped, reply: reply}
	select {
	case wgcWorkerCh <- req:
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	select {
	case result := <-reply:
		return result.image, result.err
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func runWGCWorker(requests <-chan wgcCaptureRequest) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	// The process keeps one multithreaded apartment alive. Tearing it down
	// while capture threads run crashed the process.
	initErr := wgcKeepRuntime()
	for req := range requests {
		if initErr != nil {
			req.reply <- wgcCaptureReply{err: initErr}
			continue
		}
		if err := req.ctx.Err(); err != nil {
			req.reply <- wgcCaptureReply{err: err}
			continue
		}
		img, err := captureWGCWindowOnWorker(req.ctx, req.hwnd, req.rect, req.clipped)
		req.reply <- wgcCaptureReply{image: img, err: err}
	}
}

func captureWGCWindowOnWorker(ctx context.Context, hwnd uintptr, rect, clipped image.Rectangle) (image.Image, error) {
	ctx, cancel := context.WithTimeout(ctx, wgcFrameTimeout)
	defer cancel()

	itemFactory, err := wgcActivationFactory("Windows.Graphics.Capture.GraphicsCaptureItem", &wgcCaptureItemInteropIID)
	if err != nil {
		return nil, err
	}
	defer itemFactory.release()
	var item *dxgiCOM
	status := itemFactory.call(
		wgcInteropCreateWindow,
		hwnd,
		uintptr(unsafe.Pointer(&wgcCaptureItemIID)),
		uintptr(unsafe.Pointer(&item)),
	)
	if dxgiFailed(status) || item == nil {
		return nil, wgcHRESULT("IGraphicsCaptureItemInterop::CreateForWindow", status)
	}
	defer item.release()

	var size wgcSize
	status = item.call(wgcItemGetSize, uintptr(unsafe.Pointer(&size)))
	if dxgiFailed(status) || size.Width <= 0 || size.Height <= 0 {
		return nil, wgcHRESULT("IGraphicsCaptureItem::Size", status)
	}
	// Never silently rescale a window capture. The native HWND identity and the
	// frame-pool dimensions must describe the same physical surface.
	if _, err := wgcContentBounds(rect, clipped, size); err != nil {
		return nil, err
	}

	nativeDevice, immediate, winrtDevice, err := newWGCDevice()
	if err != nil {
		return nil, err
	}
	defer nativeDevice.release()
	defer immediate.release()
	defer winrtDevice.release()

	statics, err := wgcActivationFactory("Windows.Graphics.Capture.Direct3D11CaptureFramePool", &wgcFramePoolStatics2IID)
	if err != nil {
		return nil, err
	}
	defer statics.release()
	var pool *dxgiCOM
	packedSize := packWGCSize(size)
	status = statics.call(
		wgcFramePoolCreateFree,
		uintptr(unsafe.Pointer(winrtDevice)),
		wgcPixelFormatBGRA8,
		2,
		packedSize,
		uintptr(unsafe.Pointer(&pool)),
	)
	if dxgiFailed(status) || pool == nil {
		return nil, wgcHRESULT("Direct3D11CaptureFramePool::CreateFreeThreaded", status)
	}
	defer func() {
		wgcClose(pool)
		pool.release()
	}()

	var session *dxgiCOM
	status = pool.call(wgcFramePoolNewSession, uintptr(unsafe.Pointer(item)), uintptr(unsafe.Pointer(&session)))
	if dxgiFailed(status) || session == nil {
		return nil, wgcHRESULT("Direct3D11CaptureFramePool::CreateCaptureSession", status)
	}
	defer func() {
		wgcClose(session)
		session.release()
	}()
	if session2, err := session.query(&wgcSession2IID); err == nil {
		_ = session2.call(wgcSession2SetCursor, 0)
		session2.release()
	}
	status = session.call(wgcSessionStart)
	if dxgiFailed(status) {
		return nil, wgcHRESULT("GraphicsCaptureSession::StartCapture", status)
	}

	frame, err := wgcNextFrame(ctx, pool)
	if err != nil {
		return nil, err
	}
	defer func() {
		wgcClose(frame)
		frame.release()
	}()

	var frameSize wgcSize
	status = frame.call(wgcFrameGetContentSize, uintptr(unsafe.Pointer(&frameSize)))
	if dxgiFailed(status) {
		return nil, wgcHRESULT("Direct3D11CaptureFrame::ContentSize", status)
	}
	if frameSize.Width > size.Width || frameSize.Height > size.Height {
		return nil, fmt.Errorf("%w: WGC content exceeds the frame pool", ErrWindowChanging)
	}
	if _, err := wgcContentBounds(rect, clipped, frameSize); err != nil {
		return nil, err
	}
	var surface *dxgiCOM
	status = frame.call(wgcFrameGetSurface, uintptr(unsafe.Pointer(&surface)))
	if dxgiFailed(status) || surface == nil {
		return nil, wgcHRESULT("Direct3D11CaptureFrame::Surface", status)
	}
	defer surface.release()

	access, err := surface.query(&wgcDXGIInterfaceAccessIID)
	if err != nil {
		return nil, err
	}
	defer access.release()
	var texture *dxgiCOM
	status = access.call(
		wgcDXGIGetInterface,
		uintptr(unsafe.Pointer(&wgcTexture2DIID)),
		uintptr(unsafe.Pointer(&texture)),
	)
	if dxgiFailed(status) || texture == nil {
		return nil, wgcHRESULT("IDirect3DDxgiInterfaceAccess::GetInterface", status)
	}
	defer texture.release()

	return readWGCTexture(ctx, nativeDevice, immediate, texture, size, frameSize)
}

func newWGCDevice() (native, immediate, winrt *dxgiCOM, err error) {
	status, _, _ := d3d11CreateDevice.Call(
		0,
		d3d11DriverHardware,
		0,
		d3d11CreateBGRASupport,
		0,
		0,
		d3d11SDKVersion,
		uintptr(unsafe.Pointer(&native)),
		0,
		uintptr(unsafe.Pointer(&immediate)),
	)
	if dxgiFailed(status) || native == nil || immediate == nil {
		if native != nil {
			native.release()
		}
		if immediate != nil {
			immediate.release()
		}
		return nil, nil, nil, dxgiError("D3D11CreateDevice(WGC)", status)
	}
	dxgiDevice, queryErr := native.query(&wgcDXGIDeviceIID)
	if queryErr != nil {
		native.release()
		immediate.release()
		return nil, nil, nil, queryErr
	}
	defer dxgiDevice.release()

	var inspectable *dxgiCOM
	status, _, _ = wgcCreateDirect3DDevice.Call(
		uintptr(unsafe.Pointer(dxgiDevice)),
		uintptr(unsafe.Pointer(&inspectable)),
	)
	if dxgiFailed(status) || inspectable == nil {
		native.release()
		immediate.release()
		return nil, nil, nil, wgcHRESULT("CreateDirect3D11DeviceFromDXGIDevice", status)
	}
	defer inspectable.release()
	winrt, queryErr = inspectable.query(&wgcDirect3DDeviceIID)
	if queryErr != nil {
		native.release()
		immediate.release()
		return nil, nil, nil, queryErr
	}
	return native, immediate, winrt, nil
}

func packWGCSize(size wgcSize) uintptr {
	return uintptr(uint32(size.Width)) | uintptr(uint64(uint32(size.Height))<<32)
}

func wgcNextFrame(ctx context.Context, pool *dxgiCOM) (*dxgiCOM, error) {
	ticker := time.NewTicker(8 * time.Millisecond)
	defer ticker.Stop()
	for {
		var frame *dxgiCOM
		status := pool.call(wgcFramePoolTryNext, uintptr(unsafe.Pointer(&frame)))
		if !dxgiFailed(status) && frame != nil {
			return frame, nil
		}
		if dxgiFailed(status) {
			return nil, wgcHRESULT("Direct3D11CaptureFramePool::TryGetNextFrame", status)
		}
		select {
		case <-ctx.Done():
			return nil, fmt.Errorf("%w: WGC produced no frame before the bounded deadline", ErrUnavailable)
		case <-ticker.C:
		}
	}
}

func readWGCTexture(ctx context.Context, device, immediate, texture *dxgiCOM, size, content wgcSize) (image.Image, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if content.Width <= 0 || content.Height <= 0 || content.Width > size.Width || content.Height > size.Height {
		return nil, fmt.Errorf("%w: invalid WGC content rectangle", ErrWindowChanging)
	}
	var desc d3d11Texture2DDesc
	_ = texture.call(d3d11Texture2DGetDesc, uintptr(unsafe.Pointer(&desc)))
	if desc.Width != uint32(size.Width) || desc.Height != uint32(size.Height) || desc.Format != wgcPixelFormatBGRA8 ||
		desc.Sample.Count != 1 || desc.ArraySize != 1 || desc.MipLevels != 1 {
		return nil, fmt.Errorf("%w: unexpected WGC D3D11 texture description", ErrUnavailable)
	}
	stagingDesc := desc
	stagingDesc.Usage = d3d11UsageStaging
	stagingDesc.BindFlags = 0
	stagingDesc.CPUAccessFlags = d3d11CPUAccessRead
	stagingDesc.MiscFlags = 0
	var staging *dxgiCOM
	status := device.call(
		d3d11DeviceCreateTexture2D,
		uintptr(unsafe.Pointer(&stagingDesc)),
		0,
		uintptr(unsafe.Pointer(&staging)),
	)
	if dxgiFailed(status) || staging == nil {
		return nil, dxgiError("ID3D11Device::CreateTexture2D(staging)", status)
	}
	defer staging.release()

	_ = immediate.call(d3d11ContextCopyResource, uintptr(unsafe.Pointer(staging)), uintptr(unsafe.Pointer(texture)))
	var mapped d3d11MappedSubresource
	status = immediate.call(
		d3d11ContextMap,
		uintptr(unsafe.Pointer(staging)),
		0,
		d3d11MapRead,
		0,
		uintptr(unsafe.Pointer(&mapped)),
	)
	if dxgiFailed(status) || mapped.Data == nil || mapped.RowPitch < desc.Width*4 {
		return nil, dxgiError("ID3D11DeviceContext::Map", status)
	}
	defer immediate.call(d3d11ContextUnmap, uintptr(unsafe.Pointer(staging)), 0)

	total := uint64(mapped.RowPitch) * uint64(desc.Height)
	if total == 0 || total > uint64(MaxCapturePixels)*8 {
		return nil, fmt.Errorf("%w: mapped WGC frame exceeds the bounded readback limit", ErrUnavailable)
	}
	src := unsafe.Slice((*byte)(mapped.Data), int(total))
	// The GPU texture is frame-pool sized; bytes beyond ContentSize are
	// undefined. Copy only valid content, never scale or expose padding.
	out := image.NewRGBA(image.Rect(0, 0, int(content.Width), int(content.Height)))
	for y := 0; y < int(content.Height); y++ {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		row := src[y*int(mapped.RowPitch):]
		dst := out.Pix[y*out.Stride:]
		for x := 0; x < int(content.Width); x++ {
			i := x * 4
			dst[i], dst[i+1], dst[i+2], dst[i+3] = row[i+2], row[i+1], row[i], 255
		}
	}
	return out, nil
}

func captureScopedWindowWGC(ctx context.Context, item windowsScopeLayer, rect image.Rectangle) (image.Image, error) {
	return captureScopedWindowWGCWithGrant(ctx, item, rect, nil)
}

func captureScopedWindowWGCWithGrant(ctx context.Context, item windowsScopeLayer, rect image.Rectangle, allow func(Window) bool) (image.Image, error) {
	img, _, err := renderScopedWindowWGC(ctx, item, rect, allow)
	return img, err
}

func renderScopedWindowWGC(ctx context.Context, item windowsScopeLayer, rect image.Rectangle, allow func(Window) bool) (image.Image, []image.Rectangle, error) {
	children, err := scopedWindowsChildSnapshot(item, allow)
	if err != nil {
		return nil, nil, err
	}
	// WGC captures the DWM extended frame bounds, which exclude the invisible
	// resize borders that GetWindowRect includes (the Windows test host, 125 %: item
	// 1440x892 for a 1456x900 HWND). Capture exactly the frame bounds and
	// place them in the layer; the invisible borders stay opaque black.
	frame, err := windowsExtendedFrameBounds(item.hwnd)
	if err != nil {
		return nil, nil, err
	}
	if frame.Empty() || !frame.In(rect) {
		return nil, nil, fmt.Errorf("%w: DWM frame bounds %v are outside HWND bounds %v", ErrWindowChanging, frame, rect)
	}
	clipped := wgcMaximizedContentBounds(item.hwnd, frame)
	captured, err := captureWGCWindow(ctx, item.hwnd, frame, clipped)
	if dpiErr := reassertWindowsCaptureDPI(); dpiErr != nil {
		return nil, nil, dpiErr
	}
	if err != nil {
		return nil, nil, err
	}
	framePixels, ok := captured.(*image.RGBA)
	if !ok {
		return nil, nil, fmt.Errorf("%w: WGC returned an unsupported image layout", ErrUnavailable)
	}
	content, err := wgcContentBounds(frame, clipped, wgcSize{Width: int32(framePixels.Bounds().Dx()), Height: int32(framePixels.Bounds().Dy())})
	if err != nil {
		return nil, nil, err
	}
	out := image.NewRGBA(image.Rect(0, 0, rect.Dx(), rect.Dy()))
	draw.Draw(out, out.Bounds(), image.NewUniform(color.Black), image.Point{}, draw.Src)
	draw.Draw(out, content.Sub(rect.Min), framePixels, framePixels.Bounds().Min, draw.Src)
	if after, err := windowsExtendedFrameBounds(item.hwnd); err != nil || after != frame ||
		wgcMaximizedContentBounds(item.hwnd, after) != clipped {
		return nil, nil, fmt.Errorf("%w: DWM frame bounds changed during WGC capture", ErrWindowChanging)
	}
	current, err := describeWindowsWindow(item.hwnd, false)
	if err != nil || current != item.window {
		return nil, nil, fmt.Errorf("%w: window identity changed during WGC capture", ErrWindowChanging)
	}
	after, err := scopedWindowsChildSnapshot(item, allow)
	if err != nil {
		return nil, nil, err
	}
	if err := confirmWindowsChildSnapshot(children, after); err != nil {
		return nil, nil, err
	}
	masks := append(append([]image.Rectangle(nil), children.masked...), after.masked...)
	maskForeignWindows(out, rect, masks)
	return out, masks, nil
}

// Match exact physical geometry only. A maximized Chromium window can have
// DWM bounds extending past the monitor work area. WinRT ContentSize may
// describe exactly the clipped work area rather than the padded pool.
func wgcContentBounds(frame, clipped image.Rectangle, size wgcSize) (image.Rectangle, error) {
	if size.Width <= 0 || size.Height <= 0 {
		return image.Rectangle{}, fmt.Errorf("%w: invalid WGC content size", ErrWindowChanging)
	}
	if !frame.Empty() && int(size.Width) == frame.Dx() && int(size.Height) == frame.Dy() {
		return frame, nil
	}
	if !clipped.Empty() && clipped.In(frame) && int(size.Width) == clipped.Dx() && int(size.Height) == clipped.Dy() {
		return clipped, nil
	}
	return image.Rectangle{}, fmt.Errorf("%w: WGC content size %dx%d does not match verified frame geometry (DWM=%v, work=%v)", ErrWindowChanging, size.Width, size.Height, frame, clipped)
}

type wgcMonitorInfo struct {
	size    uint32
	monitor winRect
	work    winRect
	flags   uint32
}

func wgcMaximizedContentBounds(hwnd uintptr, frame image.Rectangle) image.Rectangle {
	if err := reassertWindowsCaptureDPI(); err != nil {
		return image.Rectangle{}
	}
	if maximized, _, _ := user32.NewProc("IsZoomed").Call(hwnd); maximized == 0 {
		return image.Rectangle{}
	}
	monitor, _, _ := user32.NewProc("MonitorFromWindow").Call(hwnd, 0) // MONITOR_DEFAULTTONULL
	if monitor == 0 {
		return image.Rectangle{}
	}
	if err := reassertWindowsCaptureDPI(); err != nil {
		return image.Rectangle{}
	}
	info := wgcMonitorInfo{size: uint32(unsafe.Sizeof(wgcMonitorInfo{}))}
	if ok, _, _ := getMonitorInfo.Call(monitor, uintptr(unsafe.Pointer(&info))); ok == 0 {
		return image.Rectangle{}
	}
	work := info.work.image()
	if work.Empty() || !work.In(info.monitor.image()) || !work.In(frame) {
		return image.Rectangle{}
	}
	return work
}

var dwmGetWindowAttribute = windows.NewLazySystemDLL("dwmapi.dll").NewProc("DwmGetWindowAttribute")

// windowsExtendedFrameBounds is DWMWA_EXTENDED_FRAME_BOUNDS: the visible
// window frame in physical desktop pixels (not DPI virtualized).
func windowsExtendedFrameBounds(hwnd uintptr) (image.Rectangle, error) {
	const extendedFrameBounds = 9 // DWMWA_EXTENDED_FRAME_BOUNDS
	if err := dwmGetWindowAttribute.Find(); err != nil {
		return image.Rectangle{}, fmt.Errorf("%w: DWM frame bounds are unavailable", ErrUnavailable)
	}
	var bounds winRect
	status, _, _ := dwmGetWindowAttribute.Call(hwnd, extendedFrameBounds, uintptr(unsafe.Pointer(&bounds)), unsafe.Sizeof(bounds))
	if dxgiFailed(status) {
		return image.Rectangle{}, wgcHRESULT("DwmGetWindowAttribute(DWMWA_EXTENDED_FRAME_BOUNDS)", status)
	}
	return bounds.image(), nil
}
