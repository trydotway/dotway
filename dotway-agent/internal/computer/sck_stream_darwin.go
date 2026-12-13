package computer

import (
	"context"
	"errors"
	"image"
	"os"
	"sync"
	"time"
	"unsafe"

	"github.com/ebitengine/purego"
	"github.com/ebitengine/purego/objc"
)

const (
	// Keep the native stream-status fast path fail-closed until a physical
	// macOS qualification proves startup latency and callback semantics.
	sckStreamStatusQualified = false
	scStreamOutputTypeScreen = int64(0)
	scFrameStatusComplete    = int64(0)
	scFrameStatusIdle        = int64(1)
	scFrameStatusBlank       = int64(2)
	scFrameStatusSuspended   = int64(3)
	scFrameStatusStarted     = int64(4)
	scFrameStatusStopped     = int64(5)
	sckStreamStartBound      = 900 * time.Millisecond
	sckStreamStopBound       = 900 * time.Millisecond
)

type sckStreamRuntime struct {
	sampleAttachments func(unsafe.Pointer, bool) uintptr
	statusKey         uintptr
}

var (
	sckOutputEvents sync.Map // uintptr(output objc.ID) -> chan int64
	loadSCKStream   = sync.OnceValues(func() (*sckStreamRuntime, error) {
		_, err := purego.Dlopen(
			"/System/Library/Frameworks/ScreenCaptureKit.framework/ScreenCaptureKit",
			purego.RTLD_LAZY|purego.RTLD_GLOBAL,
		)
		if err != nil {
			return nil, ErrUnavailable
		}
		streamClass := objc.ID(objc.GetClass("SCStream"))
		if streamClass == 0 ||
			!objc.Send[bool](streamClass, objc.RegisterName("instancesRespondToSelector:"),
				objc.RegisterName("initWithFilter:configuration:delegate:")) ||
			!objc.Send[bool](streamClass, objc.RegisterName("instancesRespondToSelector:"),
				objc.RegisterName("addStreamOutput:type:sampleHandlerQueue:error:")) ||
			!objc.Send[bool](streamClass, objc.RegisterName("instancesRespondToSelector:"),
				objc.RegisterName("startCaptureWithCompletionHandler:")) ||
			!objc.Send[bool](streamClass, objc.RegisterName("instancesRespondToSelector:"),
				objc.RegisterName("stopCaptureWithCompletionHandler:")) {
			return nil, ErrUnavailable
		}

		coreMedia, err := purego.Dlopen(
			"/System/Library/Frameworks/CoreMedia.framework/CoreMedia",
			purego.RTLD_LAZY|purego.RTLD_LOCAL,
		)
		if err != nil {
			return nil, ErrUnavailable
		}
		sampleSymbol, err := purego.Dlsym(coreMedia, "CMSampleBufferGetSampleAttachmentsArray")
		if err != nil {
			return nil, ErrUnavailable
		}
		var sampleAttachments func(unsafe.Pointer, bool) uintptr
		purego.RegisterFunc(&sampleAttachments, sampleSymbol)

		q, err := loadQuartz()
		if err != nil {
			return nil, err
		}
		// SCStreamFrameInfo is an NSString typed-enum key. Build an equal
		// CFString key by value instead of dereferencing an extern data
		// symbol through uintptr/unsafe.Pointer (which Darwin vet rejects).
		// This process-lifetime key is intentionally retained by the runtime.
		statusKey := q.cfString("SCStreamFrameInfoStatus")
		if statusKey == 0 {
			return nil, ErrUnavailable
		}
		return &sckStreamRuntime{
			sampleAttachments: sampleAttachments,
			statusKey:         statusKey,
		}, nil
	})
	loadSCKOutputClass = sync.OnceValues(func() (objc.Class, error) {
		if _, err := loadSCKStream(); err != nil {
			return 0, err
		}
		protocol := objc.GetProtocol("SCStreamOutput")
		if protocol == nil {
			return 0, ErrUnavailable
		}
		if existing := objc.GetClass("DotwaySCStreamOutputV1"); existing != 0 {
			return existing, nil
		}
		return objc.RegisterClass(
			"DotwaySCStreamOutputV1",
			objc.GetClass("NSObject"),
			[]*objc.Protocol{protocol},
			nil,
			[]objc.MethodDef{{
				Cmd: objc.RegisterName("stream:didOutputSampleBuffer:ofType:"),
				Fn:  sckDidOutputSample,
			}},
		)
	})
)

func sckStreamStatusEnabled() bool {
	return sckStreamStatusQualified || os.Getenv("DOTWAY_NATIVE_FIXTURE_SCK_STATUS") == "1"
}

func screenCaptureStreamAvailable() bool {
	if _, err := loadSCKStream(); err != nil {
		return false
	}
	_, err := loadSCKOutputClass()
	return err == nil
}

func sckDidOutputSample(self objc.ID, _ objc.SEL, _ objc.ID, sample unsafe.Pointer, outputType int64) {
	if sample == nil || outputType != scStreamOutputTypeScreen {
		return
	}
	status, ok := sckFrameStatus(sample)
	if !ok {
		return
	}
	raw, ok := sckOutputEvents.Load(uintptr(self))
	if !ok {
		return
	}
	events, ok := raw.(chan int64)
	if !ok {
		return
	}
	select {
	case events <- status:
	default:
	}
}

func sckFrameStatus(sample unsafe.Pointer) (int64, bool) {
	api, err := loadSCKStream()
	if err != nil || sample == nil {
		return 0, false
	}
	attachments := api.sampleAttachments(sample, false)
	if attachments == 0 {
		return 0, false
	}
	q, err := loadQuartz()
	if err != nil || q.arrayCount(attachments) < 1 {
		return 0, false
	}
	dictionary := q.arrayValue(attachments, 0)
	if dictionary == 0 {
		return 0, false
	}
	value := q.dictValue(dictionary, api.statusKey)
	if value == 0 || q.cfTypeID(value) != q.numberTypeID() {
		return 0, false
	}
	var status int64
	if !q.numberValue(value, cfNumberSInt64Type, unsafe.Pointer(&status)) {
		return 0, false
	}
	return status, status >= scFrameStatusComplete && status <= scFrameStatusStopped
}

type sckDamageWatch struct {
	stream objc.ID
	output objc.ID
	events chan int64
	primed bool
	mu     sync.Mutex
	closed bool
}

func (quartzDesktop) StartDamageWatch(ctx context.Context, expected Window) (DamageWatch, error) {
	if !sckStreamStatusEnabled() {
		return nil, ErrUnavailable
	}
	if expected.WindowID == "" || expected.ScopeID == "" || expected.PID <= 0 || !expected.Controllable {
		return nil, ErrScopeDenied
	}
	api, err := loadSCKStream()
	if err != nil || api == nil {
		return nil, ErrUnavailable
	}
	q, err := beginQuartz(ctx)
	if err != nil {
		return nil, err
	}
	if err := q.checkScreenCapturePermission(); err != nil {
		return nil, err
	}
	current, err := (quartzDesktop{}).ActiveWindow(ctx)
	if err != nil || !SameSemanticWindow(expected, current) {
		return nil, errors.Join(ErrScopeDenied, err)
	}
	cgWindow, err := q.corroborateAXWindow(ctx, int32(expected.PID), image.Rect(expected.X, expected.Y, expected.X+expected.Width, expected.Y+expected.Height), expected.Title)
	if err != nil {
		return nil, err
	}
	cgIdentity, err := q.windowFromCG(cgWindow)
	if err != nil ||
		cgIdentity.PID != expected.PID ||
		cgIdentity.ScopeID != expected.ScopeID ||
		cgIdentity.RootOwnerID != expected.RootOwnerID ||
		cgIdentity.ProcessName != expected.ProcessName ||
		cgIdentity.Bounds != expected.Bounds {
		return nil, ErrScopeDenied
	}

	startCtx, cancel := context.WithTimeout(ctx, sckStreamStartBound)
	defer cancel()
	filter, err := sckFilterForWindow(startCtx, cgWindow.number)
	if err != nil {
		return nil, err
	}
	defer objc.Send[uintptr](filter, objc.RegisterName("release"))

	configClass := objc.ID(objc.GetClass("SCStreamConfiguration"))
	config := objc.Send[objc.ID](configClass, objc.RegisterName("new"))
	if config == 0 {
		return nil, ErrUnavailable
	}
	defer objc.Send[uintptr](config, objc.RegisterName("release"))
	if !sckConfigureDamage(config) {
		return nil, ErrUnavailable
	}

	streamClass := objc.ID(objc.GetClass("SCStream"))
	stream := objc.Send[objc.ID](streamClass, objc.RegisterName("alloc"))
	if stream == 0 {
		return nil, ErrUnavailable
	}
	stream = objc.Send[objc.ID](
		stream,
		objc.RegisterName("initWithFilter:configuration:delegate:"),
		filter,
		config,
		objc.ID(0),
	)
	if stream == 0 {
		return nil, ErrUnavailable
	}
	cleanupStream := true
	defer func() {
		if cleanupStream {
			objc.Send[uintptr](stream, objc.RegisterName("release"))
		}
	}()

	outputClass, err := loadSCKOutputClass()
	if err != nil {
		return nil, err
	}
	output := objc.Send[objc.ID](objc.ID(outputClass), objc.RegisterName("new"))
	if output == 0 {
		return nil, ErrUnavailable
	}
	cleanupOutput := true
	defer func() {
		if cleanupOutput {
			objc.Send[uintptr](output, objc.RegisterName("release"))
		}
	}()
	events := make(chan int64, 8)
	sckOutputEvents.Store(uintptr(output), events)
	registered := true
	defer func() {
		if registered {
			sckOutputEvents.Delete(uintptr(output))
		}
	}()

	var nativeError objc.ID
	if !objc.Send[bool](
		stream,
		objc.RegisterName("addStreamOutput:type:sampleHandlerQueue:error:"),
		output,
		scStreamOutputTypeScreen,
		objc.ID(0),
		unsafe.Pointer(&nativeError),
	) {
		return nil, ErrUnavailable
	}
	if err := sckCompletion(startCtx, func(block objc.Block) {
		objc.Send[uintptr](stream, objc.RegisterName("startCaptureWithCompletionHandler:"), block)
	}); err != nil {
		return nil, err
	}

	cleanupStream, cleanupOutput, registered = false, false, false
	return &sckDamageWatch{stream: stream, output: output, events: events}, nil
}

func sckConfigureDamage(config objc.ID) bool {
	if !sckConfigureScreenshot(config, 2, 2) {
		return false
	}
	if objc.Send[bool](config, objc.RegisterName("respondsToSelector:"), objc.RegisterName("setQueueDepth:")) {
		objc.Send[uintptr](config, objc.RegisterName("setQueueDepth:"), uintptr(1))
	}
	return true
}

func sckCompletion(ctx context.Context, invoke func(objc.Block)) error {
	result := make(chan bool, 1)
	block := objc.NewBlock(func(_ objc.Block, failure objc.ID) {
		result <- failure == 0
	})
	invoke(block)
	select {
	case ok := <-result:
		block.Release()
		if !ok {
			return ErrUnavailable
		}
		return nil
	case <-ctx.Done():
		go func() {
			<-result
			block.Release()
		}()
		return ctx.Err()
	}
}

func (w *sckDamageWatch) Signal() string { return "scstream_status" }

func (w *sckDamageWatch) Wait(ctx context.Context, wait time.Duration) (bool, error) {
	w.mu.Lock()
	if w.closed {
		w.mu.Unlock()
		return false, ErrUnavailable
	}
	w.mu.Unlock()
	if wait <= 0 {
		return false, ctx.Err()
	}
	timer := time.NewTimer(wait)
	defer timer.Stop()
	for {
		select {
		case <-ctx.Done():
			return false, ctx.Err()
		case <-timer.C:
			return false, nil
		case status := <-w.events:
			if !w.primed {
				w.primed = true
				continue
			}
			switch status {
			case scFrameStatusComplete:
				return true, nil
			case scFrameStatusIdle, scFrameStatusBlank, scFrameStatusSuspended:
				// These explicitly mean no newly usable frame. Keep the
				// interval bound rather than spinning on idle notifications.
				continue
			case scFrameStatusStarted:
				continue
			case scFrameStatusStopped:
				return false, ErrUnavailable
			}
		}
	}
}

func (w *sckDamageWatch) Close() error {
	w.mu.Lock()
	if w.closed {
		w.mu.Unlock()
		return nil
	}
	w.closed = true
	w.mu.Unlock()

	sckOutputEvents.Delete(uintptr(w.output))
	ctx, cancel := context.WithTimeout(context.Background(), sckStreamStopBound)
	defer cancel()
	stopErr := sckCompletion(ctx, func(block objc.Block) {
		objc.Send[uintptr](w.stream, objc.RegisterName("stopCaptureWithCompletionHandler:"), block)
	})

	var nativeError objc.ID
	if objc.Send[bool](w.stream, objc.RegisterName("respondsToSelector:"),
		objc.RegisterName("removeStreamOutput:type:error:")) {
		_ = objc.Send[bool](
			w.stream,
			objc.RegisterName("removeStreamOutput:type:error:"),
			w.output,
			scStreamOutputTypeScreen,
			unsafe.Pointer(&nativeError),
		)
	}
	objc.Send[uintptr](w.output, objc.RegisterName("release"))
	objc.Send[uintptr](w.stream, objc.RegisterName("release"))
	return stopErr
}

var _ DamageWatchProvider = quartzDesktop{}
var _ DamageWatch = (*sckDamageWatch)(nil)
