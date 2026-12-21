package tools

import (
	"bytes"
	"encoding/base64"
	"errors"
	"fmt"
	"image"
	"image/jpeg"
	"os"
	"runtime"
	"strings"
	"syscall"
	"testing"
	"time"
	"unicode/utf16"
	"unsafe"

	"golang.org/x/sys/windows"

	"dotway.dev/agent/internal/computer"
)

// T409 / FR-033 legibility: a 2560x1440 ribbon-like reference frame with
// Segoe UI 11 pt labels goes through the production observation pipeline
// (area downscale to a 1456 px long edge, JPEG quality 80), then Windows OCR
// (Windows.Media.Ocr, part of Windows 10/11) must still read the labels. The
// same frame at full resolution is the OCR control. Opt-in, read-only:
//
//	DOTWAY_NATIVE_OCR_QA=1 go test -run TestNativeOCRLegibility -v ./internal/tools/
//
// DOTWAY_NATIVE_OCR_EXCEL=1 additionally OCRs a real 1456 px observation of
// the foreground Excel window (no input); DOTWAY_NATIVE_OCR_LABELS overrides
// the expected ribbon labels for a non-English Excel.
const (
	nativeOCRQA        = "DOTWAY_NATIVE_OCR_QA"
	nativeOCRExcel     = "DOTWAY_NATIVE_OCR_EXCEL"
	nativeOCRLabelsEnv = "DOTWAY_NATIVE_OCR_LABELS"
	ocrRecallThreshold = 0.90
	ocrJPEGBudget      = 250_000
	ocrReferenceWidth  = 2560
	ocrReferenceHeight = 1440
	ocrObservationEdge = 1456
)

var ocrRibbonLabels = []string{
	"File", "Home", "Insert", "Draw", "Page Layout", "Formulas", "Data", "Review", "View", "Help",
	"Paste", "Clipboard", "Font", "Alignment", "Number", "Styles", "Cells", "Editing",
	"Conditional Formatting", "Format as Table", "Cell Styles", "Delete", "Format", "AutoSum",
	"Sort & Filter", "Find & Select", "Wrap Text", "Merge & Center", "General", "Accounting",
}

var ocrExcelTabs = []string{"File", "Home", "Insert", "Formulas", "Data", "Review", "View"}

// ---- GDI reference rendering ----

var (
	ocrGDI32 = windows.NewLazySystemDLL("gdi32.dll")

	ocrCreateDC     = ocrGDI32.NewProc("CreateCompatibleDC")
	ocrDeleteDC     = ocrGDI32.NewProc("DeleteDC")
	ocrCreateDIB    = ocrGDI32.NewProc("CreateDIBSection")
	ocrSelectObject = ocrGDI32.NewProc("SelectObject")
	ocrDeleteObject = ocrGDI32.NewProc("DeleteObject")
	ocrCreateFont   = ocrGDI32.NewProc("CreateFontW")
	ocrSetBkMode    = ocrGDI32.NewProc("SetBkMode")
	ocrSetTextColor = ocrGDI32.NewProc("SetTextColor")
	ocrTextOut      = ocrGDI32.NewProc("TextOutW")
	ocrPatBlt       = ocrGDI32.NewProc("PatBlt")
	ocrGdiFlush     = ocrGDI32.NewProc("GdiFlush")
	ocrTextExtent   = ocrGDI32.NewProc("GetTextExtentPoint32W")
)

type ocrBitmapHeader struct {
	size                  uint32
	width, height         int32
	planes, bits          uint16
	compression, sizeData uint32
	xPerMeter, yPerMeter  int32
	used, important       uint32
}

// renderOCRReference draws the labels with Segoe UI at the given pixel height
// (11 pt is 15 px at 100 % and 18 px at 125 %) on a light ribbon background.
func renderOCRReference(labels []string, pixelHeight int) (*image.RGBA, error) {
	dc, _, err := ocrCreateDC.Call(0)
	if dc == 0 {
		return nil, fmt.Errorf("CreateCompatibleDC: %v", err)
	}
	defer ocrDeleteDC.Call(dc)
	header := ocrBitmapHeader{width: ocrReferenceWidth, height: -ocrReferenceHeight, planes: 1, bits: 32}
	header.size = uint32(unsafe.Sizeof(header))
	var bits *byte
	bitmap, _, err := ocrCreateDIB.Call(dc, uintptr(unsafe.Pointer(&header)), 0, uintptr(unsafe.Pointer(&bits)), 0, 0)
	if bitmap == 0 || bits == nil {
		return nil, fmt.Errorf("CreateDIBSection: %v", err)
	}
	defer ocrDeleteObject.Call(bitmap)
	previous, _, _ := ocrSelectObject.Call(dc, bitmap)
	defer ocrSelectObject.Call(dc, previous)
	ocrPatBlt.Call(dc, 0, 0, ocrReferenceWidth, ocrReferenceHeight, 0x00FF0062) // WHITENESS
	face, _ := windows.UTF16PtrFromString("Segoe UI")
	const cleartype, normalWeight = 5, 400
	font, _, err := ocrCreateFont.Call(uintptr(-pixelHeight), 0, 0, 0, normalWeight, 0, 0, 0, 1, 0, 0, cleartype, 0, uintptr(unsafe.Pointer(face)))
	if font == 0 {
		return nil, fmt.Errorf("CreateFontW: %v", err)
	}
	defer ocrDeleteObject.Call(font)
	oldFont, _, _ := ocrSelectObject.Call(dc, font)
	defer ocrSelectObject.Call(dc, oldFont)
	ocrSetBkMode.Call(dc, 1)             // TRANSPARENT
	ocrSetTextColor.Call(dc, 0x00262626) // ribbon label grey
	x, y := 24, 16
	for _, label := range labels {
		text := utf16.Encode([]rune(label))
		var size struct{ CX, CY int32 }
		ocrTextExtent.Call(dc, uintptr(unsafe.Pointer(&text[0])), uintptr(len(text)), uintptr(unsafe.Pointer(&size)))
		if x+int(size.CX) > ocrReferenceWidth-24 {
			x, y = 24, y+pixelHeight*3
		}
		ocrTextOut.Call(dc, uintptr(x), uintptr(y), uintptr(unsafe.Pointer(&text[0])), uintptr(len(text)))
		x += int(size.CX) + 4*pixelHeight
	}
	ocrGdiFlush.Call()
	src := unsafe.Slice(bits, ocrReferenceWidth*ocrReferenceHeight*4)
	out := image.NewRGBA(image.Rect(0, 0, ocrReferenceWidth, ocrReferenceHeight))
	for i := 0; i < len(src); i += 4 {
		out.Pix[i], out.Pix[i+1], out.Pix[i+2], out.Pix[i+3] = src[i+2], src[i+1], src[i], 255
	}
	return out, nil
}

// ---- Windows.Media.Ocr through WinRT (no CGO) ----

var (
	ocrCombase       = windows.NewLazySystemDLL("combase.dll")
	ocrRoInitialize  = ocrCombase.NewProc("RoInitialize")
	ocrRoUninit      = ocrCombase.NewProc("RoUninitialize")
	ocrCreateString  = ocrCombase.NewProc("WindowsCreateString")
	ocrDeleteString  = ocrCombase.NewProc("WindowsDeleteString")
	ocrStringBuffer  = ocrCombase.NewProc("WindowsGetStringRawBuffer")
	ocrGetFactory    = ocrCombase.NewProc("RoGetActivationFactory")
	ocrEngineStatics = windows.GUID{Data1: 0x5bffa85a, Data2: 0x3384, Data3: 0x3540, Data4: [8]byte{0x99, 0x40, 0x69, 0x91, 0x20, 0xd4, 0x28, 0xa8}}
	ocrLanguageMaker = windows.GUID{Data1: 0x9b0252ac, Data2: 0x0c27, Data3: 0x44f8, Data4: [8]byte{0xb7, 0x92, 0x97, 0x93, 0xfb, 0x66, 0xc6, 0x3e}}
	ocrBitmapStatics = windows.GUID{Data1: 0xdf0385db, Data2: 0x672f, Data3: 0x4a9d, Data4: [8]byte{0x80, 0x6e, 0xc2, 0x44, 0x2f, 0x34, 0x3e, 0x86}}
	ocrBufferStatics = windows.GUID{Data1: 0x320b7e22, Data2: 0x3cb0, Data3: 0x4cdf, Data4: [8]byte{0x86, 0x63, 0x1d, 0x28, 0x91, 0x00, 0x65, 0xeb}}
	ocrAsyncInfo     = windows.GUID{Data1: 0x00000036, Data2: 0x0000, Data3: 0x0000, Data4: [8]byte{0xc0, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x46}}
)

const (
	ocrStaticsIsLanguageSupported = 8
	ocrStaticsFromLanguage        = 9
	ocrStaticsFromUserProfile     = 10
	ocrLanguageCreate             = 6
	ocrEngineRecognize            = 6
	ocrResultText                 = 8
	ocrBitmapCopyFromBuffer       = 9 // ISoftwareBitmapStatics::CreateCopyFromBuffer
	ocrBufferFromByteArray        = 9 // ICryptographicBufferStatics::CreateFromByteArray
	ocrAsyncStatus                = 7
	ocrAsyncErrorCode             = 8
	ocrAsyncGetResults            = 8
	ocrPixelGray8                 = 62
)

type ocrObject struct{ vtable *[32]uintptr }

func (o *ocrObject) call(method int, args ...uintptr) uintptr {
	status, _, _ := syscall.SyscallN(o.vtable[method], append([]uintptr{uintptr(unsafe.Pointer(o))}, args...)...)
	return status
}

func (o *ocrObject) release() {
	if o != nil {
		o.call(2)
	}
}

func (o *ocrObject) query(iid *windows.GUID) (*ocrObject, error) {
	var out *ocrObject
	if status := o.call(0, uintptr(unsafe.Pointer(iid)), uintptr(unsafe.Pointer(&out))); int32(status) < 0 || out == nil {
		return nil, fmt.Errorf("QueryInterface %v: 0x%08x", iid, uint32(status))
	}
	return out, nil
}

func ocrHString(value string) (uintptr, func(), error) {
	text := utf16.Encode([]rune(value))
	var handle uintptr
	if status, _, _ := ocrCreateString.Call(uintptr(unsafe.Pointer(&text[0])), uintptr(len(text)), uintptr(unsafe.Pointer(&handle))); int32(status) < 0 {
		return 0, func() {}, fmt.Errorf("WindowsCreateString: 0x%08x", uint32(status))
	}
	return handle, func() { ocrDeleteString.Call(handle) }, nil
}

func ocrGoString(handle uintptr) string {
	if handle == 0 {
		return ""
	}
	var length uint32
	raw, _, _ := ocrStringBuffer.Call(handle, uintptr(unsafe.Pointer(&length)))
	if raw == 0 || length == 0 {
		return ""
	}
	first := *(**uint16)(unsafe.Pointer(&raw))
	return string(utf16.Decode(unsafe.Slice(first, length)))
}

func ocrFactory(class string, iid *windows.GUID) (*ocrObject, error) {
	name, release, err := ocrHString(class)
	if err != nil {
		return nil, err
	}
	defer release()
	var factory *ocrObject
	if status, _, _ := ocrGetFactory.Call(name, uintptr(unsafe.Pointer(iid)), uintptr(unsafe.Pointer(&factory))); int32(status) < 0 || factory == nil {
		return nil, fmt.Errorf("RoGetActivationFactory %s: 0x%08x", class, uint32(status))
	}
	return factory, nil
}

// ocrEngine prefers English; otherwise the first OCR language of the user
// profile. It reports which language was used.
func ocrEngine() (*ocrObject, string, error) {
	statics, err := ocrFactory("Windows.Media.Ocr.OcrEngine", &ocrEngineStatics)
	if err != nil {
		return nil, "", err
	}
	defer statics.release()
	if languages, err := ocrFactory("Windows.Globalization.Language", &ocrLanguageMaker); err == nil {
		defer languages.release()
		tag, release, err := ocrHString("en-US")
		if err == nil {
			defer release()
			var language *ocrObject
			if status := languages.call(ocrLanguageCreate, tag, uintptr(unsafe.Pointer(&language))); int32(status) >= 0 && language != nil {
				defer language.release()
				var supported uint8
				statics.call(ocrStaticsIsLanguageSupported, uintptr(unsafe.Pointer(language)), uintptr(unsafe.Pointer(&supported)))
				var engine *ocrObject
				if supported != 0 {
					if status := statics.call(ocrStaticsFromLanguage, uintptr(unsafe.Pointer(language)), uintptr(unsafe.Pointer(&engine))); int32(status) >= 0 && engine != nil {
						return engine, "en-US", nil
					}
				}
			}
		}
	}
	var engine *ocrObject
	if status := statics.call(ocrStaticsFromUserProfile, uintptr(unsafe.Pointer(&engine))); int32(status) < 0 || engine == nil {
		return nil, "", errors.New("no Windows OCR language is installed for this user")
	}
	return engine, "user-profile", nil
}

// ocrRecognize returns the text Windows OCR reads in img.
func ocrRecognize(img image.Image) (string, string, error) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	status, _, _ := ocrRoInitialize.Call(1) // RO_INIT_MULTITHREADED
	if int32(status) >= 0 {
		defer ocrRoUninit.Call()
	} else if uint32(status) != 0x80010106 { // RPC_E_CHANGED_MODE
		return "", "", fmt.Errorf("RoInitialize: 0x%08x", uint32(status))
	}
	engine, language, err := ocrEngine()
	if err != nil {
		return "", "", err
	}
	defer engine.release()

	bitmap, err := ocrBitmap(img)
	if err != nil {
		return "", language, err
	}
	defer bitmap.release()

	var operation *ocrObject
	if status := engine.call(ocrEngineRecognize, uintptr(unsafe.Pointer(bitmap)), uintptr(unsafe.Pointer(&operation))); int32(status) < 0 || operation == nil {
		return "", language, fmt.Errorf("OcrEngine.RecognizeAsync: 0x%08x", uint32(status))
	}
	defer operation.release()
	info, err := operation.query(&ocrAsyncInfo)
	if err != nil {
		return "", language, err
	}
	defer info.release()
	deadline := time.Now().Add(15 * time.Second)
	for {
		var state int32
		info.call(ocrAsyncStatus, uintptr(unsafe.Pointer(&state)))
		if state == 1 { // Completed
			break
		}
		if state == 2 || state == 3 { // Canceled / Error
			var code int32
			info.call(ocrAsyncErrorCode, uintptr(unsafe.Pointer(&code)))
			return "", language, fmt.Errorf("OCR operation ended with status %d, HRESULT 0x%08x", state, uint32(code))
		}
		if time.Now().After(deadline) {
			return "", language, errors.New("OCR did not complete within 15 s")
		}
		time.Sleep(10 * time.Millisecond)
	}
	var result *ocrObject
	if status := operation.call(ocrAsyncGetResults, uintptr(unsafe.Pointer(&result))); int32(status) < 0 || result == nil {
		return "", language, fmt.Errorf("IAsyncOperation.GetResults: 0x%08x", uint32(status))
	}
	defer result.release()
	var text uintptr
	if status := result.call(ocrResultText, uintptr(unsafe.Pointer(&text))); int32(status) < 0 {
		return "", language, fmt.Errorf("OcrResult.Text: 0x%08x", uint32(status))
	}
	defer ocrDeleteString.Call(text)
	return ocrGoString(text), language, nil
}

// ocrBitmap copies img as 8-bit gray into a new SoftwareBitmap. The bitmap is
// created already filled, so no buffer lock is ever held while OCR reads it
// (holding a LockBuffer reference made RecognizeAsync fail intermittently
// with WINCODEC_ERR_ALREADYLOCKED / E_ACCESSDENIED on the Windows test host).
func ocrBitmap(img image.Image) (*ocrObject, error) {
	bounds := img.Bounds()
	gray := make([]byte, bounds.Dx()*bounds.Dy())
	for y := 0; y < bounds.Dy(); y++ {
		for x := 0; x < bounds.Dx(); x++ {
			r, g, b, _ := img.At(bounds.Min.X+x, bounds.Min.Y+y).RGBA()
			// ITU-R BT.601 luma from 16-bit channels to 8-bit gray.
			gray[y*bounds.Dx()+x] = byte((299*r + 587*g + 114*b) / 1000 >> 8)
		}
	}
	buffers, err := ocrFactory("Windows.Security.Cryptography.CryptographicBuffer", &ocrBufferStatics)
	if err != nil {
		return nil, err
	}
	defer buffers.release()
	var buffer *ocrObject
	if status := buffers.call(ocrBufferFromByteArray, uintptr(len(gray)), uintptr(unsafe.Pointer(&gray[0])), uintptr(unsafe.Pointer(&buffer))); int32(status) < 0 || buffer == nil {
		return nil, fmt.Errorf("CryptographicBuffer.CreateFromByteArray: 0x%08x", uint32(status))
	}
	defer buffer.release()
	bitmaps, err := ocrFactory("Windows.Graphics.Imaging.SoftwareBitmap", &ocrBitmapStatics)
	if err != nil {
		return nil, err
	}
	defer bitmaps.release()
	var bitmap *ocrObject
	if status := bitmaps.call(ocrBitmapCopyFromBuffer, uintptr(unsafe.Pointer(buffer)), ocrPixelGray8,
		uintptr(bounds.Dx()), uintptr(bounds.Dy()), uintptr(unsafe.Pointer(&bitmap))); int32(status) < 0 || bitmap == nil {
		return nil, fmt.Errorf("SoftwareBitmap.CreateCopyFromBuffer: 0x%08x", uint32(status))
	}
	return bitmap, nil
}

func ocrNormalize(text string) string {
	return strings.Join(strings.Fields(strings.ToLower(text)), " ")
}

// ocrRecall is the fraction of expected labels found in the OCR text.
func ocrRecall(text string, labels []string) (float64, []string) {
	normalized := " " + ocrNormalize(text) + " "
	var missing []string
	for _, label := range labels {
		if !strings.Contains(normalized, " "+ocrNormalize(label)+" ") {
			missing = append(missing, label)
		}
	}
	return float64(len(labels)-len(missing)) / float64(len(labels)), missing
}

// ocrUpscale restores the observation to the reference geometry with
// bilinear interpolation. Windows OCR does not read glyphs much below ~10 px,
// although the detail is still in the frame; reading the restored frame
// measures whether the 1456 px observation kept the label detail (FR-033),
// independently of the OCR engine's minimum text size.
func ocrUpscale(src image.Image, width, height int) *image.RGBA {
	b := src.Bounds()
	out := image.NewRGBA(image.Rect(0, 0, width, height))
	sx := float64(b.Dx()) / float64(width)
	sy := float64(b.Dy()) / float64(height)
	at := func(x, y int) [3]float64 {
		r, g, bl, _ := src.At(b.Min.X+min(max(x, 0), b.Dx()-1), b.Min.Y+min(max(y, 0), b.Dy()-1)).RGBA()
		return [3]float64{float64(r >> 8), float64(g >> 8), float64(bl >> 8)}
	}
	for y := 0; y < height; y++ {
		fy := (float64(y)+0.5)*sy - 0.5
		y0 := int(fy)
		if fy < 0 {
			y0 = -1
		}
		wy := fy - float64(y0)
		for x := 0; x < width; x++ {
			fx := (float64(x)+0.5)*sx - 0.5
			x0 := int(fx)
			if fx < 0 {
				x0 = -1
			}
			wx := fx - float64(x0)
			a, c, d, e := at(x0, y0), at(x0+1, y0), at(x0, y0+1), at(x0+1, y0+1)
			i := out.PixOffset(x, y)
			for k := 0; k < 3; k++ {
				top := a[k]*(1-wx) + c[k]*wx
				bottom := d[k]*(1-wx) + e[k]*wx
				out.Pix[i+k] = uint8(top*(1-wy) + bottom*wy + 0.5)
			}
			out.Pix[i+3] = 255
		}
	}
	return out
}

// ocrObservation runs the production downscale + JPEG encoder.
func ocrObservation(t *testing.T, frame image.Image) (image.Image, int) {
	t.Helper()
	b := frame.Bounds()
	w, h := targetSize(b.Dx(), b.Dy(), ocrObservationEdge)
	raw, _, err := encodeDesktopImage(resizeArea(frame, w, h), "jpeg", 80)
	if err != nil {
		t.Fatal(err)
	}
	decoded, err := jpeg.Decode(bytes.NewReader(raw))
	if err != nil {
		t.Fatal(err)
	}
	return decoded, len(raw)
}

func TestNativeOCRLegibility(t *testing.T) {
	if os.Getenv(nativeOCRQA) != "1" {
		t.Skip("set DOTWAY_NATIVE_OCR_QA=1 on Windows 10/11 with an OCR language installed")
	}
	for _, scale := range []struct {
		name   string
		height int
	}{{"100pct_11pt_15px", 15}, {"125pct_11pt_18px", 18}} {
		reference, err := renderOCRReference(ocrRibbonLabels, scale.height)
		if err != nil {
			t.Fatal(err)
		}
		controlText, language, err := ocrRecognize(reference)
		if err != nil {
			t.Fatalf("Windows OCR is unavailable: %v", err)
		}
		controlRecall, controlMissing := ocrRecall(controlText, ocrRibbonLabels)
		observed, jpegBytes := ocrObservation(t, reference)
		text, _, err := ocrRecognize(observed)
		if err != nil {
			t.Fatal(err)
		}
		rawRecall, rawMissing := ocrRecall(text, ocrRibbonLabels)
		restoredText, _, err := ocrRecognize(ocrUpscale(observed, ocrReferenceWidth, ocrReferenceHeight))
		if err != nil {
			t.Fatal(err)
		}
		recall, missing := ocrRecall(restoredText, ocrRibbonLabels)
		// Diagnostic: the same downscale without JPEG separates resampling
		// loss from compression loss.
		lw, lh := targetSize(ocrReferenceWidth, ocrReferenceHeight, ocrObservationEdge)
		losslessText, _, err := ocrRecognize(ocrUpscale(resizeArea(reference, lw, lh), ocrReferenceWidth, ocrReferenceHeight))
		if err != nil {
			t.Fatal(err)
		}
		losslessRecall, _ := ocrRecall(losslessText, ocrRibbonLabels)
		pass := recall >= ocrRecallThreshold && jpegBytes <= ocrJPEGBudget
		nativeSettleEvidence(t, "t409_ocr_legibility_"+scale.name, map[string]any{
			"ocr_language": language, "reference": fmt.Sprintf("%dx%d", ocrReferenceWidth, ocrReferenceHeight),
			"observation": fmt.Sprintf("%dx%d", observed.Bounds().Dx(), observed.Bounds().Dy()), "jpeg_bytes": jpegBytes,
			"jpeg_budget": ocrJPEGBudget, "labels": len(ocrRibbonLabels), "threshold": ocrRecallThreshold,
			"recall": recall, "missing": missing, "raw_1456_recall": rawRecall, "raw_1456_missing": rawMissing,
			"lossless_1456_restored_recall": losslessRecall,
			"control_recall":                controlRecall, "control_missing": controlMissing, "pass": pass,
		})
		if controlRecall < ocrRecallThreshold {
			t.Fatalf("%s: OCR control at full resolution read only %.2f (missing %v); the OCR engine, not the downscale, is the limit",
				scale.name, controlRecall, controlMissing)
		}
		if !pass {
			t.Errorf("%s: 1456 px observation (restored) recall %.2f (threshold %.2f, raw %.2f), JPEG %d bytes; missing %v",
				scale.name, recall, ocrRecallThreshold, rawRecall, jpegBytes, missing)
		}
	}
	// The live Excel frame is measured even when the synthetic reference
	// misses the threshold: both are evidence for FR-033.
	if os.Getenv(nativeOCRExcel) == "1" {
		nativeOCRExcelFrame(t)
	}
}

// nativeOCRExcelFrame OCRs a real 1456 px observation of the foreground Excel
// window through desktop_use. It sends no input.
func nativeOCRExcelFrame(t *testing.T) {
	labels := ocrExcelTabs
	if custom := strings.TrimSpace(os.Getenv(nativeOCRLabelsEnv)); custom != "" {
		labels = strings.Split(custom, ",")
	}
	v := &visionRuntime{backend: computer.New(), scopes: deviceGrant{}}
	v.calls = make(chan struct{}, 1)
	v.watches = make(map[desktopActor]*desktopWatch)
	raw, err := v.desktopUse(t.Context(), map[string]any{"contract": 2,
		"actions": []any{map[string]any{"type": "verify", "condition": map[string]any{"window_in_scope": true}}},
		"observe": map[string]any{"mode": "window", "max_edge": ocrObservationEdge, "format": "jpeg"}})
	if err != nil {
		t.Fatal(err)
	}
	response := raw.(map[string]any)
	state := response["structuredContent"].(map[string]any)
	scope, _ := state["window_scope"].(map[string]any)
	if title, _ := scope["title"].(string); !strings.Contains(title, "Excel") {
		t.Fatalf("foreground window is not Excel (title %q); bring Excel to the front", title)
	}
	var frame []byte
	for _, block := range response["content"].([]any) {
		if b := block.(map[string]any); b["type"] == "image" {
			frame, _ = base64.StdEncoding.DecodeString(b["data"].(string))
		}
	}
	decoded, err := jpeg.Decode(bytes.NewReader(frame))
	if err != nil {
		t.Fatalf("Excel observation is not a JPEG: %v", err)
	}
	text, language, err := ocrRecognize(decoded)
	if err != nil {
		t.Fatal(err)
	}
	rawRecall, _ := ocrRecall(text, labels)
	window, _ := scope["width"].(int)
	height, _ := scope["height"].(int)
	if window <= decoded.Bounds().Dx() || height <= 0 {
		window, height = decoded.Bounds().Dx(), decoded.Bounds().Dy()
	}
	restored, _, err := ocrRecognize(ocrUpscale(decoded, window, height))
	if err != nil {
		t.Fatal(err)
	}
	recall, missing := ocrRecall(restored, labels)
	pass := recall >= ocrRecallThreshold && len(frame) <= ocrJPEGBudget
	nativeSettleEvidence(t, "t409_ocr_legibility_excel", map[string]any{
		"ocr_language": language, "observation": fmt.Sprintf("%dx%d", decoded.Bounds().Dx(), decoded.Bounds().Dy()),
		"window": fmt.Sprintf("%dx%d", window, height), "jpeg_bytes": len(frame), "labels": labels,
		"recall": recall, "missing": missing, "raw_1456_recall": rawRecall, "pass": pass,
	})
	if !pass {
		t.Errorf("Excel 1456 px observation recall %.2f, JPEG %d bytes; missing %v", recall, len(frame), missing)
	}
}
