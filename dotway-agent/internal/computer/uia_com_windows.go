package computer

import (
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"syscall"
	"unicode/utf16"
	"unsafe"

	"golang.org/x/sys/windows"
)

// Slots are zero-based from IUnknown in the Windows SDK UIAutomationClient ABI.
const (
	uiaRelease = 2

	// IUIAutomation2, including inherited IUIAutomation methods.
	uiaElementFromHandle     = 6
	uiaRawViewWalker         = 16
	uiaPutAutoSetFocus       = 59
	uiaPutConnectionTimeout  = 61
	uiaPutTransactionTimeout = 63

	// IUIAutomationTreeWalker.
	uiaFirstChild  = 4
	uiaNextSibling = 6

	// IUIAutomationElement.
	uiaSetFocus            = 3
	uiaGetRuntimeID        = 4
	uiaGetCurrentProperty  = 11 // GetCurrentPropertyValueEx
	uiaGetCurrentPatternAs = 14
	uiaCurrentProcessID    = 20
	uiaCurrentControlType  = 21
	uiaCurrentName         = 23
	uiaCurrentAutomationID = 29
	uiaCurrentPassword     = 35
	uiaCurrentHWND         = 36
	uiaCurrentOffscreen    = 38
	uiaCurrentFramework    = 40
	uiaCurrentRectangle    = 43

	// IUIAutomationValuePattern.
	uiaCurrentValue = 4
)

var (
	uiaOle32            = windows.NewLazySystemDLL("ole32.dll")
	uiaCoInitialize     = uiaOle32.NewProc("CoInitializeEx")
	uiaCoUninitialize   = uiaOle32.NewProc("CoUninitialize")
	uiaCoCreate         = uiaOle32.NewProc("CoCreateInstance")
	uiaOleAut           = windows.NewLazySystemDLL("oleaut32.dll")
	uiaVariantClear     = uiaOleAut.NewProc("VariantClear")
	uiaSysStringLen     = uiaOleAut.NewProc("SysStringLen")
	uiaSysFreeString    = uiaOleAut.NewProc("SysFreeString")
	uiaArrayDestroy     = uiaOleAut.NewProc("SafeArrayDestroy")
	uiaArrayDimensions  = uiaOleAut.NewProc("SafeArrayGetDim")
	uiaArrayElementSize = uiaOleAut.NewProc("SafeArrayGetElemsize")
	uiaArrayLower       = uiaOleAut.NewProc("SafeArrayGetLBound")
	uiaArrayUpper       = uiaOleAut.NewProc("SafeArrayGetUBound")
	uiaArrayAccess      = uiaOleAut.NewProc("SafeArrayAccessData")
	uiaArrayUnaccess    = uiaOleAut.NewProc("SafeArrayUnaccessData")
	errUIAStringLimit   = errors.New("UI Automation string exceeds the text limit")
)

type uiaObject struct {
	// 128 covers IUIAutomationElement's cached property getters; only slots
	// that exist in the interface are ever indexed.
	vtable *[128]uintptr
}

func uiaHRESULT(operation string, status uintptr) error {
	if int32(status) >= 0 {
		return nil
	}
	// UIA_E_ELEMENTNOTAVAILABLE. Dynamic browser accessibility trees replace
	// nodes during ordinary navigation/playback. This is a stale object, not
	// proof that password/scope/ownership checks passed.
	if uint32(status) == 0x80040201 {
		return fmt.Errorf("%w: UI Automation %s returned HRESULT 0x%08x", ErrSemanticStale, operation, uint32(status))
	}
	return fmt.Errorf("%w: UI Automation %s returned HRESULT 0x%08x", ErrUnavailable, operation, uint32(status))
}

func (o *uiaObject) release() {
	if o != nil {
		syscall.SyscallN(o.vtable[uiaRelease], uintptr(unsafe.Pointer(o)))
	}
}

//go:uintptrescapes
func (o *uiaObject) call(ctx context.Context, method int, args ...uintptr) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	status, _, _ := syscall.SyscallN(o.vtable[method], append([]uintptr{uintptr(unsafe.Pointer(o))}, args...)...)
	if err := uiaHRESULT(fmt.Sprintf("method at slot %d", method), status); err != nil {
		return err
	}
	return ctx.Err()
}

//go:uintptrescapes
func (o *uiaObject) out(ctx context.Context, method int, output unsafe.Pointer, args ...uintptr) error {
	return o.call(ctx, method, append(args, uintptr(output))...)
}

//go:uintptrescapes
func (o *uiaObject) interfaceAt(ctx context.Context, method int, args ...uintptr) (*uiaObject, error) {
	var result *uiaObject
	if err := o.out(ctx, method, unsafe.Pointer(&result), args...); err != nil {
		result.release()
		return nil, err
	}
	return result, nil
}

func (o *uiaObject) stringAt(ctx context.Context, method, maxBytes int) (string, error) {
	var ptr *uint16
	err := o.out(ctx, method, unsafe.Pointer(&ptr))
	if ptr != nil {
		defer uiaSysFreeString.Call(uintptr(unsafe.Pointer(ptr)))
	}
	if err != nil || ptr == nil {
		return "", err
	}
	length, _, _ := uiaSysStringLen.Call(uintptr(unsafe.Pointer(ptr)))
	if length > uintptr(maxBytes) {
		return "", errUIAStringLimit
	}
	out := string(utf16.Decode(unsafe.Slice(ptr, int(length))))
	if len(out) > maxBytes {
		return "", errUIAStringLimit
	}
	return out, nil
}

// The tagged union contains up to two native pointers (BRECORD). Using the
// pointer width also preserves VARIANT's size on both Windows architectures.
type uiaVariant struct {
	kind     uint16
	reserved [3]uint16
	data     [2]uintptr
}

func (o *uiaObject) provenNonPassword(ctx context.Context) (bool, error) {
	const isPasswordProperty, variantBool = 30019, 11
	var result uiaVariant
	// Ignore UIA's default false. For a missing property UIA returns a
	// sentinel, which does not prove the element is safe to disclose.
	err := o.out(ctx, uiaGetCurrentProperty, unsafe.Pointer(&result), isPasswordProperty, 1)
	defer uiaVariantClear.Call(uintptr(unsafe.Pointer(&result)))
	return result.kind == variantBool && int16(result.data[0]) == 0, err
}

// invokeAvailable reads UIA_IsInvokePatternAvailablePropertyId. Anything but
// an explicit VARIANT_TRUE is reported as not invocable.
func (o *uiaObject) invokeAvailable(ctx context.Context) bool {
	const isInvokeAvailableProperty, variantBool = 30031, 11
	var result uiaVariant
	err := o.out(ctx, uiaGetCurrentProperty, unsafe.Pointer(&result), isInvokeAvailableProperty, 1)
	defer uiaVariantClear.Call(uintptr(unsafe.Pointer(&result)))
	return err == nil && result.kind == variantBool && int16(result.data[0]) != 0
}

func (o *uiaObject) runtimeID(ctx context.Context) (string, error) {
	var array uintptr
	err := o.out(ctx, uiaGetRuntimeID, unsafe.Pointer(&array))
	if array != 0 {
		defer uiaArrayDestroy.Call(array)
	}
	if err != nil {
		return "", err
	}
	if array == 0 {
		return "", ErrUnavailable
	}
	raw, err := safeArrayElements(array, 4, 32)
	if err != nil {
		return "", err
	}
	return encodeRuntimeID(raw), ctx.Err()
}

// encodeRuntimeID renders a runtime id (little-endian int32 elements) as hex.
func encodeRuntimeID(raw []byte) string {
	return hex.EncodeToString(raw)
}
