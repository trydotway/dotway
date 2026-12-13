package computer

import (
	"context"
	"errors"
	"fmt"
	"image"
	"math"
	"unicode/utf16"
	"unsafe"

	"golang.org/x/sys/windows"
)

// T1316: one UI Automation cache request per tree fetches every property the
// walk needs in the same cross-process round trip as the navigation, instead
// of about ten separate calls per node. Every scope, ownership, password and
// foreground check still runs; only the transport changes. When the provider
// does not fill the cache, the node falls back to the per-property path.
const (
	uiaElementFromHandleBuildCache = 10 // IUIAutomation
	uiaCreateCacheRequest          = 20 // IUIAutomation
	uiaFirstChildBuildCache        = 10 // IUIAutomationTreeWalker
	uiaNextSiblingBuildCache       = 12 // IUIAutomationTreeWalker
	uiaGetCachedProperty           = 13 // IUIAutomationElement::GetCachedPropertyValueEx
	uiaCacheAddProperty            = 3  // IUIAutomationCacheRequest

	uiaPropRuntimeID    = 30000
	uiaPropRectangle    = 30001
	uiaPropProcessID    = 30002
	uiaPropControlType  = 30003
	uiaPropName         = 30005
	uiaPropAutomationID = 30011
	uiaPropPassword     = 30019
	uiaPropHWND         = 30020
	uiaPropOffscreen    = 30022
	// UIA_IsInvokePatternAvailablePropertyId: read only while the
	// qualification-gated invoker is exposed (T902).
	uiaPropInvokeAvailable = 30031

	uiaVarI4    = 3
	uiaVarR8    = 5
	uiaVarBSTR  = 8
	uiaVarBool  = 11
	uiaVarArray = 0x2000

	// LegacyIAccessible and TextPattern, for the value fallback.
	uiaPatternValue         = 10002
	uiaPatternText          = 10014
	uiaPatternLegacy        = 10018
	uiaLegacyCurrentValue   = 8
	uiaLegacyCurrentState   = 11
	uiaTextDocumentRange    = 7
	uiaRangeGetText         = 12
	uiaLegacyStateProtected = 0x20000000
)

var (
	errUIACacheMiss = errors.New("UI Automation cache does not hold the property")
	uiaCacheProps   = []uintptr{uiaPropRuntimeID, uiaPropRectangle, uiaPropProcessID, uiaPropControlType,
		uiaPropName, uiaPropAutomationID, uiaPropPassword, uiaPropHWND, uiaPropOffscreen}
	uiaLegacyIID = windows.GUID{Data1: 0x828055ad, Data2: 0x355b, Data3: 0x4435, Data4: [8]byte{0x86, 0xd5, 0x3b, 0x51, 0xc1, 0x4a, 0x9b, 0x1b}}
	uiaTextIID   = windows.GUID{Data1: 0x32eba289, Data2: 0x3583, Data3: 0x42c9, Data4: [8]byte{0x9c, 0x59, 0x3b, 0x6d, 0x9a, 0x1e, 0x9b, 0x6a}}
)

// newUIACacheRequest returns nil, without error, when caching is unavailable:
// the walk then uses the per-property path.
func newUIACacheRequest(ctx context.Context, client *uiaObject) *uiaObject {
	request, err := client.interfaceAt(ctx, uiaCreateCacheRequest)
	if err != nil || request == nil {
		request.release()
		return nil
	}
	properties := uiaCacheProps
	if uiaInvokeEnabled() {
		properties = append(properties[:len(properties):len(properties)], uiaPropInvokeAvailable)
	}
	for _, property := range properties {
		if err := request.call(ctx, uiaCacheAddProperty, property); err != nil {
			request.release()
			return nil
		}
	}
	return request
}

// cachedVariant reads one cached property. The VARIANT must have the exact
// type the property is defined with; anything else, including UIA's
// not-supported sentinel, is a cache miss.
func (o *uiaObject) cachedVariant(ctx context.Context, property uintptr, kind uint16, use func(*uiaVariant) error) error {
	var result uiaVariant
	err := o.out(ctx, uiaGetCachedProperty, unsafe.Pointer(&result), property, 1)
	defer uiaVariantClear.Call(uintptr(unsafe.Pointer(&result)))
	if err != nil {
		return fmt.Errorf("%w: %w", errUIACacheMiss, err)
	}
	if result.kind != kind {
		return errUIACacheMiss
	}
	return use(&result)
}

func (o *uiaObject) cachedInt32(ctx context.Context, property uintptr) (int32, error) {
	var out int32
	err := o.cachedVariant(ctx, property, uiaVarI4, func(v *uiaVariant) error { out = int32(v.data[0]); return nil })
	return out, err
}

func (o *uiaObject) cachedBool(ctx context.Context, property uintptr) (bool, error) {
	var out bool
	err := o.cachedVariant(ctx, property, uiaVarBool, func(v *uiaVariant) error { out = int16(v.data[0]) != 0; return nil })
	return out, err
}

func (o *uiaObject) cachedString(ctx context.Context, property uintptr, maxBytes int) (string, error) {
	var out string
	err := o.cachedVariant(ctx, property, uiaVarBSTR, func(v *uiaVariant) error {
		var err error
		out, err = bstrString(*(**uint16)(unsafe.Pointer(&v.data[0])), maxBytes)
		return err
	})
	return out, err
}

func bstrString(ptr *uint16, maxBytes int) (string, error) {
	if ptr == nil {
		return "", nil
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

// safeArrayElements copies a one-dimensional SAFEARRAY of fixed-size
// elements, refusing unexpected shapes. The caller keeps ownership.
func safeArrayElements(array uintptr, elemSize uintptr, maxCount int) ([]byte, error) {
	if array == 0 {
		return nil, ErrUnavailable
	}
	dims, _, _ := uiaArrayDimensions.Call(array)
	size, _, _ := uiaArrayElementSize.Call(array)
	if dims != 1 || size != elemSize {
		return nil, ErrUnavailable
	}
	var lower, upper int32
	if status, _, _ := uiaArrayLower.Call(array, 1, uintptr(unsafe.Pointer(&lower))); int32(status) < 0 {
		return nil, uiaHRESULT("SafeArrayGetLBound", status)
	}
	if status, _, _ := uiaArrayUpper.Call(array, 1, uintptr(unsafe.Pointer(&upper))); int32(status) < 0 {
		return nil, uiaHRESULT("SafeArrayGetUBound", status)
	}
	count := int64(upper) - int64(lower) + 1
	if count < 1 || count > int64(maxCount) {
		return nil, ErrUnavailable
	}
	var data *byte
	if status, _, _ := uiaArrayAccess.Call(array, uintptr(unsafe.Pointer(&data))); int32(status) < 0 {
		return nil, uiaHRESULT("SafeArrayAccessData", status)
	}
	defer uiaArrayUnaccess.Call(array)
	if data == nil {
		return nil, ErrUnavailable
	}
	return append([]byte(nil), unsafe.Slice(data, int(count)*int(elemSize))...), nil
}

func (o *uiaObject) cachedRuntimeID(ctx context.Context) (string, error) {
	var out string
	err := o.cachedVariant(ctx, uiaPropRuntimeID, uiaVarArray|uiaVarI4, func(v *uiaVariant) error {
		raw, err := safeArrayElements(v.data[0], 4, 32)
		if err == nil {
			out = encodeRuntimeID(raw)
		}
		return err
	})
	return out, err
}

func (o *uiaObject) cachedRect(ctx context.Context) (image.Rectangle, error) {
	var out image.Rectangle
	err := o.cachedVariant(ctx, uiaPropRectangle, uiaVarArray|uiaVarR8, func(v *uiaVariant) error {
		raw, err := safeArrayElements(v.data[0], 8, 4)
		if err != nil || len(raw) != 32 {
			return ErrUnavailable
		}
		var f [4]float64
		for i := range f {
			f[i] = math.Float64frombits(uint64(raw[8*i]) | uint64(raw[8*i+1])<<8 | uint64(raw[8*i+2])<<16 | uint64(raw[8*i+3])<<24 |
				uint64(raw[8*i+4])<<32 | uint64(raw[8*i+5])<<40 | uint64(raw[8*i+6])<<48 | uint64(raw[8*i+7])<<56)
			if math.IsNaN(f[i]) || math.IsInf(f[i], 0) || math.Abs(f[i]) > 1<<24 {
				return ErrUnavailable
			}
		}
		// UIA rectangles are left, top, width, height.
		out = image.Rect(int(f[0]), int(f[1]), int(f[0]+f[2]), int(f[1]+f[3]))
		if f[2] <= 0 || f[3] <= 0 {
			out = image.Rectangle{}
		}
		return nil
	})
	return out, err
}

// describeCached is describe() over cached properties. It returns
// errUIACacheMiss when any property is missing so the caller can fall back.
func (n uiaNode) describeCached(ctx context.Context) (SemanticElement, bool, error) {
	var element SemanticElement
	o := n.object
	rect, err := o.cachedRect(ctx)
	if err != nil {
		return element, false, err
	}
	owner := n.tree.expected
	viewport := image.Rect(owner.X, owner.Y, owner.X+owner.Width, owner.Y+owner.Height)
	if rect.Empty() || !rect.In(viewport) {
		return element, false, nil
	}
	offscreen, err := o.cachedBool(ctx, uiaPropOffscreen)
	if err != nil || offscreen {
		return element, false, err
	}
	pid, err := o.cachedInt32(ctx, uiaPropProcessID)
	if err != nil {
		return element, false, err
	}
	hwnd, err := o.cachedInt32(ctx, uiaPropHWND)
	if err != nil {
		return element, false, err
	}
	if allowed, err := n.ownedBy(uint32(pid), uintptr(uint32(hwnd))); err != nil || !allowed {
		return element, false, err
	}
	// IsPassword must be present and false; the not-supported sentinel is
	// a cache miss, so it never counts as proof.
	password, err := o.cachedBool(ctx, uiaPropPassword)
	if err != nil || password {
		return element, false, err
	}
	controlType, err := o.cachedInt32(ctx, uiaPropControlType)
	if err != nil {
		return element, false, err
	}
	name, err := o.cachedString(ctx, uiaPropName, SemanticMaxLabelBytes)
	if err != nil {
		return element, false, cacheLabelErr(err)
	}
	id, err := o.cachedString(ctx, uiaPropAutomationID, SemanticMaxLabelBytes)
	if err != nil {
		return element, false, cacheLabelErr(err)
	}
	nativeID, err := o.cachedRuntimeID(ctx)
	if err != nil {
		return element, false, err
	}
	current, err := n.tree.window(ctx)
	if err != nil {
		return element, false, err
	}
	element = SemanticElement{Owner: current, NativeID: nativeID, Role: uiaRole(controlType),
		Name: name, AutomationID: id, Bounds: rect}
	if uiaInvokeEnabled() {
		// A missing value only hides the capability; it never fails the read.
		if invocable, err := o.cachedBool(ctx, uiaPropInvokeAvailable); err == nil {
			element.CanInvoke = invocable
		}
	}
	return element, true, nil
}

// cacheLabelErr keeps describe()'s behaviour of hiding over-long labels.
func cacheLabelErr(err error) error {
	if errors.Is(err, errUIAStringLimit) {
		return nil
	}
	return err
}

// valueSources reads, in order, ValuePattern, LegacyIAccessible (refusing
// elements marked protected) and the TextPattern document range.
func (n uiaNode) valueSources(ctx context.Context) []semanticValueSource {
	return []semanticValueSource{
		{name: "value", read: func() (string, bool, error) {
			pattern, err := n.object.interfaceAt(ctx, uiaGetCurrentPatternAs, uiaPatternValue, uintptr(unsafe.Pointer(&uiaValueIID)))
			if err != nil || pattern == nil {
				return "", false, err
			}
			defer pattern.release()
			value, err := pattern.stringAt(ctx, uiaCurrentValue, SemanticMaxValueBytes)
			return value, err == nil, err
		}},
		{name: "legacy", read: func() (string, bool, error) {
			pattern, err := n.object.interfaceAt(ctx, uiaGetCurrentPatternAs, uiaPatternLegacy, uintptr(unsafe.Pointer(&uiaLegacyIID)))
			if err != nil || pattern == nil {
				return "", false, err
			}
			defer pattern.release()
			var state uint32
			if err := pattern.out(ctx, uiaLegacyCurrentState, unsafe.Pointer(&state)); err != nil {
				return "", false, err
			}
			if state&uiaLegacyStateProtected != 0 {
				return "", false, ErrScopeDenied
			}
			value, err := pattern.stringAt(ctx, uiaLegacyCurrentValue, SemanticMaxValueBytes)
			return value, err == nil, err
		}},
		{name: "text", read: func() (string, bool, error) {
			pattern, err := n.object.interfaceAt(ctx, uiaGetCurrentPatternAs, uiaPatternText, uintptr(unsafe.Pointer(&uiaTextIID)))
			if err != nil || pattern == nil {
				return "", false, err
			}
			defer pattern.release()
			document, err := pattern.interfaceAt(ctx, uiaTextDocumentRange)
			if err != nil || document == nil {
				return "", false, err
			}
			defer document.release()
			// GetText(maxLength) bounds the provider's work as well as ours.
			value, err := document.stringAt2(ctx, uiaRangeGetText, SemanticMaxValueBytes)
			return value, err == nil, err
		}},
	}
}

// stringAt2 calls a BSTR-returning method that takes one int argument before
// the out pointer, such as ITextRange::GetText(maxLength, &text).
func (o *uiaObject) stringAt2(ctx context.Context, method, maxBytes int) (string, error) {
	var ptr *uint16
	err := o.out(ctx, method, unsafe.Pointer(&ptr), uintptr(maxBytes))
	if ptr != nil {
		defer uiaSysFreeString.Call(uintptr(unsafe.Pointer(ptr)))
	}
	if err != nil || ptr == nil {
		return "", err
	}
	return bstrString(ptr, maxBytes)
}
