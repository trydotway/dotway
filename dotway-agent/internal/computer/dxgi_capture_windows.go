package computer

import (
	"context"
	"errors"
	"fmt"
	"image"
	"os"
	"sync"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

const (
	// Native routing remains disabled until a qualification on Windows proves the
	// exact display/rotation/device-loss matrix in T011-040..050.
	dxgiCaptureQualified = false
)

var dxgiTexture2DIID = windows.GUID{
	Data1: 0x6f15aaf2, Data2: 0xd208, Data3: 0x4e89,
	Data4: [8]byte{0x9a, 0xb4, 0x48, 0x95, 0x35, 0xd3, 0x4f, 0x9c},
}

func dxgiCaptureEnabled() bool {
	return dxgiCaptureQualified || os.Getenv("DOTWAY_NATIVE_FIXTURE_DXGI_CAPTURE") == "1"
}

// DisplayCaptureBackend reports the native display/region route without
// acquiring pixels. DXGI is the preferred high-speed path once its explicit
// qualification gate is enabled; GDI remains the same-session compatibility
// fallback. Neither route launches an external screenshot process.
func (winDesktop) DisplayCaptureBackend(ctx context.Context) string {
	if ctx.Err() != nil {
		return "none"
	}
	if dxgiCaptureEnabled() && dxgiRuntimeAvailable() {
		return "dxgi_desktop_duplication"
	}
	return "gdi"
}

type dxgiCaptureSession struct {
	adapter     *dxgiCOM
	output      *dxgiCOM
	device      *dxgiCOM
	context     *dxgiCOM
	duplication *dxgiCOM
	desc        dxgiOutputDesc
	refresh     time.Duration
	closed      bool
	// protected reports whether the latest present masked protected content.
	protected bool
}

func (s *dxgiCaptureSession) Close() {
	if s == nil || s.closed {
		return
	}
	s.closed = true
	if s.duplication != nil {
		s.duplication.release()
		s.duplication = nil
	}
	if s.context != nil {
		s.context.release()
		s.context = nil
	}
	if s.device != nil {
		s.device.release()
		s.device = nil
	}
	if s.output != nil {
		s.output.release()
		s.output = nil
	}
	if s.adapter != nil {
		s.adapter.release()
		s.adapter = nil
	}
}

const (
	// dxgiColdFrameWait bounds how long a newly opened session waits for its
	// first desktop-present frame. An unchanged desktop may never present one.
	dxgiColdFrameWait = 120 * time.Millisecond
	// dxgiSessionIdle bounds how long an unused duplication session stays open.
	dxgiSessionIdle = 10 * time.Second
	// dxgiPresentSlack is added to two refresh intervals: the time by which a
	// change made before the request is composed, presented and delivered.
	dxgiPresentSlack = 4 * time.Millisecond

	dxgiDupGetDesc = 7
)

var (
	queryPerformanceCounter   = kernel.NewProc("QueryPerformanceCounter")
	queryPerformanceFrequency = kernel.NewProc("QueryPerformanceFrequency")
)

func windowsPerformanceCounter() int64 {
	var value int64
	queryPerformanceCounter.Call(uintptr(unsafe.Pointer(&value)))
	return value
}

func windowsPerformanceTicks(d time.Duration) int64 {
	var frequency int64
	queryPerformanceFrequency.Call(uintptr(unsafe.Pointer(&frequency)))
	return int64(d) * frequency / int64(time.Second)
}

// dxgiDuplicationDesc is DXGI_OUTDUPL_DESC.
type dxgiDuplicationDesc struct {
	Width, Height              uint32
	RefreshNumerator           uint32
	RefreshDenominator         uint32
	Format, Scanline, Scaling  uint32
	Rotation                   uint32
	DesktopImageInSystemMemory int32
}

// dxgiOpenOutput reuses one Desktop Duplication session between requests. It
// owns native handles only: no pixels are kept after a request returns.
type dxgiOpenOutput struct {
	session    *dxgiCaptureSession
	outputRect image.Rectangle
	lastUse    time.Time
	// settled is set after the first acquisition attempt.
	settled bool
}

var dxgiCaptureSessions struct {
	sync.Mutex
	entries []*dxgiOpenOutput
	reaper  *time.Timer
}

func dropDXGIOutputLocked(entry *dxgiOpenOutput) {
	for i, existing := range dxgiCaptureSessions.entries {
		if existing == entry {
			dxgiCaptureSessions.entries = append(dxgiCaptureSessions.entries[:i], dxgiCaptureSessions.entries[i+1:]...)
			break
		}
	}
	entry.session.Close()
}

func resetDXGICaptureSessions() {
	dxgiCaptureSessions.Lock()
	defer dxgiCaptureSessions.Unlock()
	for _, entry := range dxgiCaptureSessions.entries {
		entry.session.Close()
	}
	dxgiCaptureSessions.entries = nil
	if dxgiCaptureSessions.reaper != nil {
		dxgiCaptureSessions.reaper.Stop()
		dxgiCaptureSessions.reaper = nil
	}
}

func reapIdleDXGISessions() {
	dxgiCaptureSessions.Lock()
	defer dxgiCaptureSessions.Unlock()
	kept := dxgiCaptureSessions.entries[:0]
	for _, entry := range dxgiCaptureSessions.entries {
		if time.Since(entry.lastUse) >= dxgiSessionIdle {
			entry.session.Close()
			continue
		}
		kept = append(kept, entry)
	}
	dxgiCaptureSessions.entries = kept
	dxgiCaptureSessions.reaper = nil
	if len(kept) > 0 {
		dxgiCaptureSessions.reaper = time.AfterFunc(dxgiSessionIdle, reapIdleDXGISessions)
	}
}

func openDXGISessionCount() int {
	dxgiCaptureSessions.Lock()
	defer dxgiCaptureSessions.Unlock()
	return len(dxgiCaptureSessions.entries)
}

// CloseNativeCapture releases every process-local Desktop Duplication session.
// The capture worker calls it on reset and shutdown.
func (winDesktop) CloseNativeCapture() { resetDXGICaptureSessions() }

func openDXGIOutputLocked(rect image.Rectangle) (*dxgiOpenOutput, error) {
	var selected *dxgiOpenOutput
	for _, entry := range dxgiCaptureSessions.entries {
		if !rect.In(entry.outputRect) {
			continue
		}
		if selected != nil {
			return nil, fmt.Errorf("%w: open DXGI output selection is ambiguous", ErrUnavailable)
		}
		selected = entry
	}
	if selected != nil {
		return selected, nil
	}
	candidate, err := findDXGIOutputForRegion(rect)
	if err != nil {
		return nil, err
	}
	session, err := openDXGICaptureSession(candidate)
	if err != nil {
		candidate.output.release()
		candidate.adapter.release()
		return nil, err
	}
	selected = &dxgiOpenOutput{session: session, outputRect: session.desc.DesktopCoordinates.image()}
	dxgiCaptureSessions.entries = append(dxgiCaptureSessions.entries, selected)
	return selected, nil
}

// captureWindowsDXGI returns exactly the requested physical region of one
// output. The caller holds a beginWindows session for the whole call.
func captureWindowsDXGI(ctx context.Context, rect image.Rectangle) (*image.RGBA, error) {
	if rect.Empty() || int64(rect.Dx())*int64(rect.Dy()) > MaxCapturePixels {
		return nil, fmt.Errorf("%w: DXGI capture region is outside supported desktop bounds", ErrUnavailable)
	}
	dxgiCaptureSessions.Lock()
	defer dxgiCaptureSessions.Unlock()
	requested := windowsPerformanceCounter()
	entry, err := openDXGIOutputLocked(rect)
	if err != nil {
		return nil, err
	}
	entry.lastUse = time.Now()
	if dxgiCaptureSessions.reaper == nil {
		dxgiCaptureSessions.reaper = time.AfterFunc(dxgiSessionIdle, reapIdleDXGISessions)
	}

	wait := dxgiColdFrameWait
	if entry.settled {
		wait = 2*entry.session.refresh + dxgiPresentSlack
	}
	entry.settled = true
	frame, err := entry.session.captureRegion(ctx, rect.Sub(entry.outputRect.Min), requested, wait)
	if err != nil && !errors.Is(err, errNoNewPresent) && !errors.Is(err, ErrProtectedSurface) {
		// Any other failure, including cancellation, may have consumed a
		// present without delivering it. Drop the session so that the next
		// request starts from a fresh acquisition.
		dropDXGIOutputLocked(entry)
	}
	if err != nil {
		return nil, err
	}
	return frame, nil
}

func dxgiProtectedError() error {
	return fmt.Errorf("%w: %w: DXGI reports protected content masked on the selected output", ErrUnavailable, ErrProtectedSurface)
}

func findDXGIOutputForRegion(region image.Rectangle) (dxgiOutputCandidate, error) {
	var factory *dxgiCOM
	status, _, _ := dxgiCreateFactory1.Call(
		uintptr(unsafe.Pointer(&dxgiFactory1IID)),
		uintptr(unsafe.Pointer(&factory)),
	)
	if dxgiFailed(status) || factory == nil {
		return dxgiOutputCandidate{}, dxgiError("CreateDXGIFactory1", status)
	}
	defer factory.release()

	var selected dxgiOutputCandidate
	found := false
	for adapterIndex := uint32(0); adapterIndex < 32; adapterIndex++ {
		var adapter *dxgiCOM
		status = factory.call(dxgiFactoryEnumAdapters, uintptr(adapterIndex), uintptr(unsafe.Pointer(&adapter)))
		if dxgiStatus(status, dxgiErrorNotFound) {
			break
		}
		if dxgiFailed(status) || adapter == nil {
			continue
		}
		for outputIndex := uint32(0); outputIndex < 32; outputIndex++ {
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
			if !region.In(desc.DesktopCoordinates.image()) {
				output.release()
				continue
			}
			if found {
				output.release()
				adapter.release()
				selected.output.release()
				selected.adapter.release()
				return dxgiOutputCandidate{}, fmt.Errorf("%w: DXGI output selection is ambiguous", ErrUnavailable)
			}
			adapter.call(1) // selected candidate owns an adapter reference
			selected = dxgiOutputCandidate{adapter: adapter, output: output, desc: desc}
			found = true
		}
		adapter.release()
	}
	if !found {
		return dxgiOutputCandidate{}, fmt.Errorf("%w: %w", ErrUnavailable, errCaptureOutput)
	}
	return selected, nil
}

func openDXGICaptureSession(candidate dxgiOutputCandidate) (*dxgiCaptureSession, error) {
	output1, err := candidate.output.query(&dxgiOutput1IID)
	if err != nil {
		return nil, err
	}

	var device, immediate *dxgiCOM
	status, _, _ := d3d11CreateDevice.Call(
		uintptr(unsafe.Pointer(candidate.adapter)),
		d3dDriverTypeUnknown,
		0,
		d3d11CreateBGRASupport,
		0,
		0,
		d3d11SDKVersion,
		uintptr(unsafe.Pointer(&device)),
		0,
		uintptr(unsafe.Pointer(&immediate)),
	)
	if dxgiFailed(status) || device == nil || immediate == nil {
		output1.release()
		if device != nil {
			device.release()
		}
		if immediate != nil {
			immediate.release()
		}
		return nil, dxgiError("D3D11CreateDevice(DXGI capture)", status)
	}
	var duplication *dxgiCOM
	status = output1.call(dxgiOutput1DuplicateOutput, uintptr(unsafe.Pointer(device)), uintptr(unsafe.Pointer(&duplication)))
	if dxgiFailed(status) || duplication == nil {
		immediate.release()
		device.release()
		output1.release()
		return nil, dxgiError("IDXGIOutput1::DuplicateOutput(capture)", status)
	}
	// Ownership transfers only after every fallible open step succeeds.
	// QueryInterface gave output1 its own reference, so the original output
	// candidate can now be released while the session keeps output1.
	candidate.output.release()
	refresh := time.Second / 60
	var mode dxgiDuplicationDesc
	_ = duplication.call(dxgiDupGetDesc, uintptr(unsafe.Pointer(&mode)))
	if hz := float64(mode.RefreshNumerator) / float64(max(mode.RefreshDenominator, 1)); hz >= 20 && hz <= 1000 {
		refresh = time.Duration(float64(time.Second) / hz)
	}
	return &dxgiCaptureSession{
		adapter: candidate.adapter, output: output1, device: device,
		context: immediate, duplication: duplication, desc: candidate.desc, refresh: refresh,
	}, nil
}

// captureRegion returns the output-local region of the first frame that was
// composed after requested (performance counter ticks). The duplication queue
// can still hold earlier frames, and a frame is composed one refresh before it
// is presented; returning either would show a stale image.
// When nothing newer is presented within wait, the display is unchanged and
// the caller reads it through another route.
func (s *dxgiCaptureSession) captureRegion(ctx context.Context, local image.Rectangle, requested int64, wait time.Duration) (*image.RGBA, error) {
	if s == nil || s.closed || s.duplication == nil {
		return nil, ErrUnavailable
	}
	deadline := time.Now().Add(wait)
	current := requested + windowsPerformanceTicks(s.refresh)
	var resource *dxgiCOM
	for {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		remaining := time.Until(deadline)
		status := uintptr(dxgiErrorWaitTimeout)
		var info dxgiFrameInfo
		resource = nil
		if remaining > 0 {
			status = s.duplication.acquireNextFrame(uint32(max(remaining.Milliseconds(), 1)), &info, &resource)
		}
		if dxgiStatus(status, dxgiErrorWaitTimeout) {
			if s.protected {
				return nil, dxgiProtectedError()
			}
			return nil, fmt.Errorf("%w: %w", ErrUnavailable, errNoNewPresent)
		}
		if dxgiStatus(status, dxgiErrorAccessLost) {
			return nil, fmt.Errorf("%w: DXGI desktop duplication access was lost", ErrWindowChanging)
		}
		if dxgiFailed(status) {
			return nil, dxgiError("IDXGIOutputDuplication::AcquireNextFrame(capture)", status)
		}
		if resource == nil {
			return nil, fmt.Errorf("%w: IDXGIOutputDuplication::AcquireNextFrame returned no resource", ErrUnavailable)
		}
		// LastPresentTime is zero for a pointer-only update, which has no new
		// desktop bitmap; reading it can yield an all-black image.
		if info.LastPresentTime != 0 {
			s.protected = info.ProtectedContentMaskedOut != 0
			if info.LastPresentTime >= current {
				break
			}
		}
		resource.release()
		if status := s.duplication.call(dxgiDupReleaseFrame); dxgiFailed(status) {
			return nil, dxgiError("IDXGIOutputDuplication::ReleaseFrame(earlier frame)", status)
		}
	}
	defer resource.release()
	defer s.duplication.call(dxgiDupReleaseFrame)

	if s.protected {
		return nil, dxgiProtectedError()
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	texture, err := resource.query(&dxgiTexture2DIID)
	if err != nil {
		return nil, err
	}
	defer texture.release()

	size := s.desc.DesktopCoordinates.image().Size()
	if s.desc.Rotation == dxgiRotation90 || s.desc.Rotation == dxgiRotation270 {
		size.X, size.Y = size.Y, size.X
	}
	region, ok := dxgiTextureRegion(local, size, s.desc.Rotation)
	if !ok {
		return nil, fmt.Errorf("%w: DXGI output does not cover the requested region", ErrUnavailable)
	}
	raw, err := readDXGITexture(ctx, s.device, s.context, texture, s.desc, region)
	if err != nil {
		return nil, err
	}
	out, err := normalizeDXGIFrame(raw, s.desc.Rotation)
	if out != raw {
		clear(raw.Pix)
	}
	return out, err
}

// d3d11Box is D3D11_BOX.
type d3d11Box struct{ left, top, front, right, bottom, back uint32 }

const d3d11ContextCopySubresourceRegion = 46

// readDXGITexture copies region, in texture pixels, into CPU memory as RGBA.
func readDXGITexture(ctx context.Context, device, immediate, texture *dxgiCOM, output dxgiOutputDesc, region image.Rectangle) (*image.RGBA, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	var desc d3d11Texture2DDesc
	_ = texture.call(d3d11Texture2DGetDesc, uintptr(unsafe.Pointer(&desc)))
	if desc.Width == 0 || desc.Height == 0 || desc.Format != wgcPixelFormatBGRA8 ||
		desc.Sample.Count != 1 || desc.ArraySize != 1 || desc.MipLevels != 1 {
		return nil, fmt.Errorf("%w: unexpected DXGI duplication texture description", ErrUnavailable)
	}
	outRect := output.DesktopCoordinates.image()
	wantW, wantH := outRect.Dx(), outRect.Dy()
	if output.Rotation == dxgiRotation90 || output.Rotation == dxgiRotation270 {
		wantW, wantH = wantH, wantW
	}
	if int(desc.Width) != wantW || int(desc.Height) != wantH {
		return nil, fmt.Errorf("%w: DXGI texture %dx%d does not match output/rotation %dx%d", ErrUnavailable, desc.Width, desc.Height, wantW, wantH)
	}
	if uint64(desc.Width)*uint64(desc.Height) > uint64(MaxCapturePixels) {
		return nil, fmt.Errorf("%w: DXGI texture exceeds pixel cap", ErrUnavailable)
	}
	whole := image.Rect(0, 0, int(desc.Width), int(desc.Height))
	if region.Empty() || !region.In(whole) {
		return nil, fmt.Errorf("%w: DXGI region is outside the texture", ErrUnavailable)
	}
	stagingDesc := desc
	stagingDesc.Width, stagingDesc.Height = uint32(region.Dx()), uint32(region.Dy())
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
		return nil, dxgiError("ID3D11Device::CreateTexture2D(DXGI staging)", status)
	}
	defer staging.release()

	if region == whole {
		_ = immediate.call(d3d11ContextCopyResource, uintptr(unsafe.Pointer(staging)), uintptr(unsafe.Pointer(texture)))
	} else {
		box := d3d11Box{
			left: uint32(region.Min.X), top: uint32(region.Min.Y), front: 0,
			right: uint32(region.Max.X), bottom: uint32(region.Max.Y), back: 1,
		}
		_ = immediate.call(
			d3d11ContextCopySubresourceRegion,
			uintptr(unsafe.Pointer(staging)), 0, 0, 0, 0,
			uintptr(unsafe.Pointer(texture)), 0,
			uintptr(unsafe.Pointer(&box)),
		)
	}
	var mapped d3d11MappedSubresource
	status = immediate.call(
		d3d11ContextMap,
		uintptr(unsafe.Pointer(staging)),
		0,
		d3d11MapRead,
		0,
		uintptr(unsafe.Pointer(&mapped)),
	)
	if dxgiFailed(status) || mapped.Data == nil || mapped.RowPitch < stagingDesc.Width*4 {
		return nil, dxgiError("ID3D11DeviceContext::Map(DXGI)", status)
	}
	defer immediate.call(d3d11ContextUnmap, uintptr(unsafe.Pointer(staging)), 0)

	total := uint64(mapped.RowPitch) * uint64(stagingDesc.Height)
	if total == 0 || total > uint64(MaxCapturePixels)*8 {
		return nil, fmt.Errorf("%w: mapped DXGI frame exceeds bounded readback limit", ErrUnavailable)
	}
	src := unsafe.Slice((*byte)(mapped.Data), int(total))
	out := image.NewRGBA(image.Rect(0, 0, region.Dx(), region.Dy()))
	rowBytes := region.Dx() * 4
	for y := 0; y < region.Dy(); y++ {
		if err := ctx.Err(); err != nil {
			clear(out.Pix)
			return nil, err
		}
		at := y * int(mapped.RowPitch)
		copyBGRAOpaque(out.Pix[y*out.Stride:][:rowBytes], src[at:at+rowBytes])
	}
	return out, nil
}
