//go:build linux && cgo && w12libwebp

package tools

/*
#cgo pkg-config: libwebp
#include <stdlib.h>
#include <stdint.h>
#include <webp/encode.h>

static int w12_encode_rgba(const uint8_t* rgba, int width, int height, int stride,
                           float quality, int method, uint8_t** out, size_t* out_size) {
	WebPConfig config;
	if (!WebPConfigInit(&config)) return 0;
	config.lossless = 0;
	config.quality = quality;
	config.method = method;
	config.thread_level = 1;
	if (!WebPValidateConfig(&config)) return 0;

	WebPPicture pic;
	if (!WebPPictureInit(&pic)) return 0;
	pic.width = width;
	pic.height = height;
	if (!WebPPictureImportRGBA(&pic, rgba, stride)) {
		WebPPictureFree(&pic);
		return 0;
	}

	WebPMemoryWriter writer;
	WebPMemoryWriterInit(&writer);
	pic.writer = WebPMemoryWrite;
	pic.custom_ptr = &writer;
	int ok = WebPEncode(&config, &pic);
	WebPPictureFree(&pic);
	if (!ok) {
		WebPMemoryWriterClear(&writer);
		return 0;
	}
	*out = writer.mem;
	*out_size = writer.size;
	return 1;
}

static int w12_encode_rgba_near_lossless(const uint8_t* rgba, int width, int height, int stride,
                                         int near_lossless, int method, uint8_t** out, size_t* out_size) {
	WebPConfig config;
	if (!WebPConfigInit(&config)) return 0;
	config.lossless = 1;
	config.quality = 75.0f;
	config.method = method;
	config.near_lossless = near_lossless;
	config.thread_level = 1;
	if (!WebPValidateConfig(&config)) return 0;

	WebPPicture pic;
	if (!WebPPictureInit(&pic)) return 0;
	pic.width = width;
	pic.height = height;
	if (!WebPPictureImportRGBA(&pic, rgba, stride)) {
		WebPPictureFree(&pic);
		return 0;
	}

	WebPMemoryWriter writer;
	WebPMemoryWriterInit(&writer);
	pic.writer = WebPMemoryWrite;
	pic.custom_ptr = &writer;
	int ok = WebPEncode(&config, &pic);
	WebPPictureFree(&pic);
	if (!ok) {
		WebPMemoryWriterClear(&writer);
		return 0;
	}
	*out = writer.mem;
	*out_size = writer.size;
	return 1;
}

static void w12_webp_free(void* p) {
	WebPFree(p);
}
*/
import "C"

import (
	"fmt"
	"image"
	"unsafe"
)

func encodeW12CGOLibWebP(img image.Image, quality, method int) ([]byte, error) {
	rgba := toRGBA(img)
	if len(rgba.Pix) == 0 {
		return nil, fmt.Errorf("empty RGBA")
	}
	var out *C.uint8_t
	var size C.size_t
	ok := C.w12_encode_rgba(
		(*C.uint8_t)(unsafe.Pointer(&rgba.Pix[0])),
		C.int(rgba.Rect.Dx()), C.int(rgba.Rect.Dy()), C.int(rgba.Stride),
		C.float(quality), C.int(method), &out, &size,
	)
	if ok == 0 || out == nil || size == 0 {
		return nil, fmt.Errorf("libwebp method=%d encode failed", method)
	}
	defer C.w12_webp_free(unsafe.Pointer(out))
	return C.GoBytes(unsafe.Pointer(out), C.int(size)), nil
}

func encodeW12CGOLibWebPNearLossless(img image.Image, nearLossless, method int) ([]byte, error) {
	rgba := toRGBA(img)
	if len(rgba.Pix) == 0 {
		return nil, fmt.Errorf("empty RGBA")
	}
	var out *C.uint8_t
	var size C.size_t
	ok := C.w12_encode_rgba_near_lossless(
		(*C.uint8_t)(unsafe.Pointer(&rgba.Pix[0])),
		C.int(rgba.Rect.Dx()), C.int(rgba.Rect.Dy()), C.int(rgba.Stride),
		C.int(nearLossless), C.int(method), &out, &size,
	)
	if ok == 0 || out == nil || size == 0 {
		return nil, fmt.Errorf("libwebp near-lossless=%d method=%d encode failed", nearLossless, method)
	}
	defer C.w12_webp_free(unsafe.Pointer(out))
	return C.GoBytes(unsafe.Pointer(out), C.int(size)), nil
}
