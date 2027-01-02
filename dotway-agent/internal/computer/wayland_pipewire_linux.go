//go:build linux && !android && cgo && pipewire

package computer

/*
#cgo pkg-config: libpipewire-0.3

#include <errno.h>
#include <stdint.h>
#include <stdio.h>
#include <stdlib.h>
#include <string.h>
#include <unistd.h>

#include <pipewire/pipewire.h>
#include <spa/param/video/format-utils.h>

struct dotway_pw_capture {
	struct pw_main_loop *main_loop;
	struct pw_loop *loop;
	struct pw_context *context;
	struct pw_core *core;
	struct pw_stream *stream;
	struct spa_hook stream_listener;
	struct spa_source *cancel_event;
	struct spa_video_info_raw format;
	int have_format;
	int window; // of one window, not of a display
	int result;
	char error[256];
	uint8_t *frame;
	size_t frame_size;
	uint32_t width;
	uint32_t height;
};

static void dotway_pw_set_error(struct dotway_pw_capture *d, int code, const char *message) {
	if (d == NULL || d->result == 0)
		return;
	d->result = code < 0 ? code : -EIO;
	if (message != NULL && message[0] != 0)
		snprintf(d->error, sizeof(d->error), "%s", message);
	if (d->main_loop != NULL)
		pw_main_loop_quit(d->main_loop);
}

static int dotway_pw_convert_rgba(uint32_t format,
		const uint8_t *src, size_t src_size,
		uint32_t width, uint32_t height, int32_t stride,
		uint8_t *dst, size_t dst_size) {
	if (src == NULL || dst == NULL || width == 0 || height == 0)
		return -EINVAL;
	if (width > 8192 || height > 8192 || (uint64_t)width * (uint64_t)height > (32u << 20))
		return -E2BIG;
	const size_t row_bytes = (size_t)width * 4u;
	if (stride <= 0 || (size_t)stride < row_bytes)
		return -EINVAL;
	const size_t needed = (size_t)(height - 1u) * (size_t)stride + row_bytes;
	if (needed > src_size || row_bytes * (size_t)height > dst_size)
		return -EMSGSIZE;

	switch (format) {
	case SPA_VIDEO_FORMAT_RGBA:
	case SPA_VIDEO_FORMAT_RGBx:
	case SPA_VIDEO_FORMAT_BGRA:
	case SPA_VIDEO_FORMAT_BGRx:
		break;
	default:
		return -ENOTSUP;
	}

	for (uint32_t y = 0; y < height; y++) {
		const uint8_t *row = src + (size_t)y * (size_t)stride;
		uint8_t *out = dst + (size_t)y * row_bytes;
		for (uint32_t x = 0; x < width; x++) {
			const uint8_t *p = row + (size_t)x * 4u;
			uint8_t *q = out + (size_t)x * 4u;
			if (format == SPA_VIDEO_FORMAT_BGRA || format == SPA_VIDEO_FORMAT_BGRx) {
				q[0] = p[2];
				q[1] = p[1];
				q[2] = p[0];
			} else {
				q[0] = p[0];
				q[1] = p[1];
				q[2] = p[2];
			}
			q[3] = 255;
		}
	}
	return 0;
}

static void dotway_pw_on_state_changed(void *userdata,
		enum pw_stream_state old,
		enum pw_stream_state state,
		const char *error) {
	(void)old;
	struct dotway_pw_capture *d = userdata;
	if (state == PW_STREAM_STATE_ERROR)
		dotway_pw_set_error(d, -EIO, error != NULL ? error : "PipeWire stream error");
}

static void dotway_pw_on_param_changed(void *userdata, uint32_t id, const struct spa_pod *param) {
	struct dotway_pw_capture *d = userdata;
	if (d == NULL || param == NULL || id != SPA_PARAM_Format)
		return;
	uint32_t media_type = 0, media_subtype = 0;
	if (spa_format_parse(param, &media_type, &media_subtype) < 0 ||
			media_type != SPA_MEDIA_TYPE_video ||
			media_subtype != SPA_MEDIA_SUBTYPE_raw) {
		dotway_pw_set_error(d, -ENOTSUP, "PipeWire negotiated a non-raw video stream");
		return;
	}
	if (spa_format_video_raw_parse(param, &d->format) < 0) {
		dotway_pw_set_error(d, -EINVAL, "PipeWire returned an invalid raw video format");
		return;
	}
	switch (d->format.format) {
	case SPA_VIDEO_FORMAT_RGBA:
	case SPA_VIDEO_FORMAT_RGBx:
	case SPA_VIDEO_FORMAT_BGRA:
	case SPA_VIDEO_FORMAT_BGRx:
		break;
	default:
		dotway_pw_set_error(d, -ENOTSUP, "PipeWire negotiated an unsupported pixel format");
		return;
	}
	if (d->format.size.width == 0 || d->format.size.height == 0 ||
			d->format.size.width > 8192 || d->format.size.height > 8192 ||
			(uint64_t)d->format.size.width * (uint64_t)d->format.size.height > (32u << 20)) {
		dotway_pw_set_error(d, -E2BIG, "PipeWire frame dimensions are outside Dotway capture bounds");
		return;
	}
	d->have_format = 1;
	if (!d->window)
		return;

	// The stream of one window is as large as a display. The crop says which
	// part of it is the window.
	uint8_t buffer[256];
	struct spa_pod_builder builder = SPA_POD_BUILDER_INIT(buffer, sizeof(buffer));
	const struct spa_pod *params[1];
	params[0] = spa_pod_builder_add_object(&builder,
		SPA_TYPE_OBJECT_ParamMeta, SPA_PARAM_Meta,
		SPA_PARAM_META_type, SPA_POD_Id(SPA_META_VideoCrop),
		SPA_PARAM_META_size, SPA_POD_Int(sizeof(struct spa_meta_region)));
	int rc = pw_stream_update_params(d->stream, params, 1);
	if (rc < 0)
		dotway_pw_set_error(d, rc, "PipeWire refused the crop of the screen stream");
}

static void dotway_pw_on_process(void *userdata) {
	struct dotway_pw_capture *d = userdata;
	if (d == NULL || d->stream == NULL || d->result != -EINPROGRESS)
		return;

	struct pw_buffer *pwbuf = pw_stream_dequeue_buffer(d->stream);
	if (pwbuf == NULL)
		return;
	struct spa_buffer *buf = pwbuf->buffer;
	if (buf == NULL || buf->n_datas == 0 || !d->have_format) {
		pw_stream_queue_buffer(d->stream, pwbuf);
		return;
	}

	struct spa_data *sd = &buf->datas[0];
	// Mutter queues buffers without a picture (size 0, marked corrupted) for
	// example when only the pointer moved. They are not a frame: wait on.
	if (sd->chunk != NULL && (sd->chunk->size == 0 ||
			(sd->chunk->flags & SPA_CHUNK_FLAG_CORRUPTED) != 0)) {
		pw_stream_queue_buffer(d->stream, pwbuf);
		return;
	}
	if (sd->data == NULL || sd->chunk == NULL) {
		pw_stream_queue_buffer(d->stream, pwbuf);
		dotway_pw_set_error(d, -ENOTSUP, "PipeWire supplied an unmapped screen buffer");
		return;
	}
	uint32_t width = d->format.size.width;
	uint32_t height = d->format.size.height;
	size_t row_bytes = (size_t)width * 4u;
	int32_t stride = sd->chunk->stride;
	if (stride == 0)
		stride = (int32_t)row_bytes;
	if (stride <= 0 || (size_t)stride < row_bytes || sd->chunk->offset > sd->maxsize) {
		pw_stream_queue_buffer(d->stream, pwbuf);
		dotway_pw_set_error(d, -EINVAL, "PipeWire screen buffer has invalid stride or offset");
		return;
	}
	const size_t available = (size_t)sd->maxsize - (size_t)sd->chunk->offset;
	const size_t needed = (size_t)(height - 1u) * (size_t)stride + row_bytes;
	if (needed > available || needed > (size_t)sd->chunk->size) {
		pw_stream_queue_buffer(d->stream, pwbuf);
		dotway_pw_set_error(d, -EMSGSIZE, "PipeWire screen buffer is shorter than the negotiated frame");
		return;
	}

	const uint8_t *src = (const uint8_t*)sd->data + sd->chunk->offset;
	size_t left = available;
	const struct spa_meta_region *crop = spa_buffer_find_meta_data(buf, SPA_META_VideoCrop, sizeof(*crop));
	if (crop != NULL && spa_meta_region_is_valid(crop)) {
		const struct spa_region *r = &crop->region;
		if (r->position.x < 0 || r->position.y < 0 || r->size.width > width || r->size.height > height ||
				(uint32_t)r->position.x > width - r->size.width || (uint32_t)r->position.y > height - r->size.height) {
			pw_stream_queue_buffer(d->stream, pwbuf);
			dotway_pw_set_error(d, -EINVAL, "PipeWire screen buffer has an invalid crop");
			return;
		}
		const size_t skip = (size_t)r->position.y * (size_t)stride + (size_t)r->position.x * 4u;
		src += skip;
		left -= skip;
		width = r->size.width;
		height = r->size.height;
		row_bytes = (size_t)width * 4u;
	}

	const size_t frame_size = row_bytes * (size_t)height;
	uint8_t *frame = malloc(frame_size);
	if (frame == NULL) {
		pw_stream_queue_buffer(d->stream, pwbuf);
		dotway_pw_set_error(d, -ENOMEM, "could not allocate PipeWire screen frame");
		return;
	}
	int convert = dotway_pw_convert_rgba(d->format.format, src, left,
		width, height, stride, frame, frame_size);
	if (convert < 0) {
		free(frame);
		pw_stream_queue_buffer(d->stream, pwbuf);
		dotway_pw_set_error(d, convert, "PipeWire screen frame conversion failed");
		return;
	}

	if (d->frame != NULL)
		free(d->frame);
	d->frame = frame;
	d->frame_size = frame_size;
	d->width = width;
	d->height = height;
	d->result = 0;
	pw_stream_queue_buffer(d->stream, pwbuf);
	pw_main_loop_quit(d->main_loop);
}

static void dotway_pw_on_cancel(void *userdata, uint64_t count) {
	(void)count;
	struct dotway_pw_capture *d = userdata;
	if (d != NULL && d->result == -EINPROGRESS) {
		d->result = -ECANCELED;
		snprintf(d->error, sizeof(d->error), "%s", "PipeWire capture canceled");
		pw_main_loop_quit(d->main_loop);
	}
}

static const struct pw_stream_events dotway_pw_stream_events = {
	PW_VERSION_STREAM_EVENTS,
	.state_changed = dotway_pw_on_state_changed,
	.param_changed = dotway_pw_on_param_changed,
	.process = dotway_pw_on_process,
};

static void dotway_pw_init_once(void) {
	pw_init(NULL, NULL);
}

static void dotway_pw_capture_destroy(struct dotway_pw_capture *d);

// serial names the stream by object.serial (portal v6 and later). Without it,
// node is the PipeWire node ID of the portal; target.object does not accept
// node IDs, so it is passed the way the portal documents it.
static struct dotway_pw_capture *dotway_pw_capture_new(int fd, const char *serial, uint32_t node, int window) {
	const int by_serial = serial != NULL && serial[0] != 0;
	if (fd < 0 || (!by_serial && (node == 0 || node == PW_ID_ANY))) {
		if (fd >= 0)
			close(fd);
		errno = EINVAL;
		return NULL;
	}
	struct dotway_pw_capture *d = calloc(1, sizeof(*d));
	if (d == NULL) {
		close(fd);
		return NULL;
	}
	d->result = -EINPROGRESS;
	d->window = window;
	d->main_loop = pw_main_loop_new(NULL);
	if (d->main_loop == NULL) {
		close(fd);
		dotway_pw_capture_destroy(d);
		return NULL;
	}
	d->loop = pw_main_loop_get_loop(d->main_loop);
	d->context = pw_context_new(d->loop, NULL, 0);
	if (d->context == NULL) {
		close(fd);
		dotway_pw_capture_destroy(d);
		return NULL;
	}
	d->core = pw_context_connect_fd(d->context, fd, NULL, 0);
	if (d->core == NULL) {
		dotway_pw_capture_destroy(d);
		return NULL;
	}

	struct pw_properties *props = pw_properties_new(
		PW_KEY_MEDIA_TYPE, "Video",
		PW_KEY_MEDIA_CATEGORY, "Capture",
		PW_KEY_MEDIA_ROLE, "Screen",
		// Never another source: no fallback when the granted one is missing
		// and no move when it goes away.
		PW_KEY_NODE_DONT_RECONNECT, "true",
		"node.dont-fallback", "true",
		NULL);
	if (props == NULL) {
		dotway_pw_set_error(d, -ENOMEM, "could not allocate PipeWire stream properties");
		dotway_pw_capture_destroy(d);
		return NULL;
	}
	if (by_serial)
		pw_properties_set(props, PW_KEY_TARGET_OBJECT, serial);
	d->stream = pw_stream_new(d->core, "dotway-wayland-screen", props);
	if (d->stream == NULL) {
		// pw_stream_new takes ownership of props.
		dotway_pw_capture_destroy(d);
		return NULL;
	}
	pw_stream_add_listener(d->stream, &d->stream_listener, &dotway_pw_stream_events, d);
	d->cancel_event = pw_loop_add_event(d->loop, dotway_pw_on_cancel, d);
	if (d->cancel_event == NULL) {
		dotway_pw_set_error(d, -ENOMEM, "could not allocate PipeWire cancel event");
		dotway_pw_capture_destroy(d);
		return NULL;
	}

	uint8_t buffer[1024];
	struct spa_pod_builder builder = SPA_POD_BUILDER_INIT(buffer, sizeof(buffer));
	const struct spa_pod *params[1];
	params[0] = spa_pod_builder_add_object(&builder,
		SPA_TYPE_OBJECT_Format, SPA_PARAM_EnumFormat,
		SPA_FORMAT_mediaType, SPA_POD_Id(SPA_MEDIA_TYPE_video),
		SPA_FORMAT_mediaSubtype, SPA_POD_Id(SPA_MEDIA_SUBTYPE_raw),
		SPA_FORMAT_VIDEO_format, SPA_POD_CHOICE_ENUM_Id(5,
			SPA_VIDEO_FORMAT_BGRx,
			SPA_VIDEO_FORMAT_BGRx,
			SPA_VIDEO_FORMAT_BGRA,
			SPA_VIDEO_FORMAT_RGBx,
			SPA_VIDEO_FORMAT_RGBA),
		SPA_FORMAT_VIDEO_size, SPA_POD_CHOICE_RANGE_Rectangle(
			&SPA_RECTANGLE(1920, 1080),
			&SPA_RECTANGLE(1, 1),
			&SPA_RECTANGLE(8192, 8192)),
		SPA_FORMAT_VIDEO_framerate, SPA_POD_CHOICE_RANGE_Fraction(
			&SPA_FRACTION(30, 1),
			&SPA_FRACTION(0, 1),
			&SPA_FRACTION(240, 1)));

	int rc = pw_stream_connect(d->stream,
		PW_DIRECTION_INPUT,
		by_serial ? PW_ID_ANY : node,
		PW_STREAM_FLAG_AUTOCONNECT | PW_STREAM_FLAG_MAP_BUFFERS | PW_STREAM_FLAG_DONT_RECONNECT,
		params, 1);
	if (rc < 0) {
		dotway_pw_set_error(d, rc, "could not connect PipeWire screen stream");
		dotway_pw_capture_destroy(d);
		errno = -rc;
		return NULL;
	}
	return d;
}

static int dotway_pw_capture_run(struct dotway_pw_capture *d) {
	if (d == NULL)
		return -EINVAL;
	if (d->result == -EINPROGRESS)
		pw_main_loop_run(d->main_loop);
	return d->result;
}

static void dotway_pw_capture_cancel(struct dotway_pw_capture *d) {
	if (d != NULL && d->loop != NULL && d->cancel_event != NULL)
		pw_loop_signal_event(d->loop, d->cancel_event);
}

static const char *dotway_pw_capture_error(struct dotway_pw_capture *d) {
	if (d == NULL)
		return "PipeWire capture unavailable";
	return d->error;
}

static const uint8_t *dotway_pw_capture_frame(struct dotway_pw_capture *d) {
	return d == NULL ? NULL : d->frame;
}

static size_t dotway_pw_capture_frame_size(struct dotway_pw_capture *d) {
	return d == NULL ? 0 : d->frame_size;
}

static uint32_t dotway_pw_capture_width(struct dotway_pw_capture *d) {
	return d == NULL ? 0 : d->width;
}

static uint32_t dotway_pw_capture_height(struct dotway_pw_capture *d) {
	return d == NULL ? 0 : d->height;
}

static void dotway_pw_capture_destroy(struct dotway_pw_capture *d) {
	if (d == NULL)
		return;
	if (d->stream != NULL) {
		spa_hook_remove(&d->stream_listener);
		pw_stream_destroy(d->stream);
		d->stream = NULL;
	}
	if (d->cancel_event != NULL && d->loop != NULL) {
		pw_loop_destroy_source(d->loop, d->cancel_event);
		d->cancel_event = NULL;
	}
	if (d->core != NULL) {
		pw_core_disconnect(d->core);
		d->core = NULL;
	}
	if (d->context != NULL) {
		pw_context_destroy(d->context);
		d->context = NULL;
	}
	if (d->main_loop != NULL) {
		pw_main_loop_destroy(d->main_loop);
		d->main_loop = NULL;
		d->loop = NULL;
	}
	free(d->frame);
	free(d);
}

static uint32_t dotway_pw_format_rgba(void) { return SPA_VIDEO_FORMAT_RGBA; }
static uint32_t dotway_pw_format_rgbx(void) { return SPA_VIDEO_FORMAT_RGBx; }
static uint32_t dotway_pw_format_bgra(void) { return SPA_VIDEO_FORMAT_BGRA; }
static uint32_t dotway_pw_format_bgrx(void) { return SPA_VIDEO_FORMAT_BGRx; }
*/
import "C"

import (
	"context"
	"errors"
	"fmt"
	"image"
	"os"
	"strconv"
	"sync"
	"syscall"
	"unsafe"
)

var waylandPipeWireInit sync.Once

type pipeWireFrameSource struct{}

func waylandPipeWireAvailable() bool {
	return true
}

func newWaylandPipeWireFrameSource() waylandPipeWireFrameSource {
	return pipeWireFrameSource{}
}

// waylandPipeWireTarget prefers the serial, which is never reused. Portals
// before version 6 (Ubuntu 24.04 has 5) name the stream by node ID only.
func waylandPipeWireTarget(stream waylandScreenCastStream) (serial string, node uint32, err error) {
	if raw, ok := stream.Properties["pipewire-serial"]; ok {
		switch serial := raw.Value().(type) {
		case uint64:
			if serial != 0 {
				return strconv.FormatUint(serial, 10), 0, nil
			}
		case uint32:
			if serial != 0 {
				return strconv.FormatUint(uint64(serial), 10), 0, nil
			}
		}
	}
	if stream.NodeID == 0 {
		return "", 0, fmt.Errorf("%w: portal ScreenCast stream has no target identity", ErrUnavailable)
	}
	return "", stream.NodeID, nil
}

func (pipeWireFrameSource) ReadFrame(ctx context.Context, remote *os.File, streams []waylandScreenCastStream) (image.Image, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if remote == nil || len(streams) != 1 {
		return nil, fmt.Errorf("%w: expected exactly one portal-granted monitor stream", ErrUnavailable)
	}
	serial, node, err := waylandPipeWireTarget(streams[0])
	if err != nil {
		return nil, err
	}

	dupFD, err := syscall.Dup(int(remote.Fd()))
	if err != nil {
		return nil, fmt.Errorf("%w: duplicate portal PipeWire fd: %v", ErrUnavailable, err)
	}
	waylandPipeWireInit.Do(func() { C.dotway_pw_init_once() })
	cserial := C.CString(serial)
	window := C.int(0)
	if windowStream(ctx) {
		window = 1
	}
	capture := C.dotway_pw_capture_new(C.int(dupFD), cserial, C.uint32_t(node), window)
	C.free(unsafe.Pointer(cserial))
	if capture == nil {
		// dotway_pw_capture_new takes ownership of dupFD on every path.
		return nil, fmt.Errorf("%w: initialize portal PipeWire capture", ErrUnavailable)
	}
	defer C.dotway_pw_capture_destroy(capture)

	done := make(chan struct{})
	var cancelWG sync.WaitGroup
	cancelWG.Add(1)
	go func() {
		defer cancelWG.Done()
		select {
		case <-ctx.Done():
			C.dotway_pw_capture_cancel(capture)
		case <-done:
		}
	}()

	rc := int(C.dotway_pw_capture_run(capture))
	close(done)
	cancelWG.Wait()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if rc != 0 {
		message := C.GoString(C.dotway_pw_capture_error(capture))
		if rc == -int(syscall.ECANCELED) {
			return nil, context.Canceled
		}
		if message == "" {
			message = fmt.Sprintf("PipeWire capture failed (%d)", rc)
		}
		return nil, fmt.Errorf("%w: %s", ErrUnavailable, message)
	}

	width := int(C.dotway_pw_capture_width(capture))
	height := int(C.dotway_pw_capture_height(capture))
	size := int(C.dotway_pw_capture_frame_size(capture))
	frame := C.dotway_pw_capture_frame(capture)
	if width <= 0 || height <= 0 || width > 8192 || height > 8192 ||
		int64(width)*int64(height) > MaxCapturePixels || size != width*height*4 || frame == nil {
		return nil, fmt.Errorf("%w: PipeWire returned invalid frame geometry", ErrCaptureInvalid)
	}
	pixels := C.GoBytes(unsafe.Pointer(frame), C.int(size))
	return &image.RGBA{
		Pix: pixels, Stride: width * 4, Rect: image.Rect(0, 0, width, height),
	}, nil
}

func pipeWireConvertFixture(format string, src []byte, width, height, stride int) ([]byte, error) {
	var f C.uint32_t
	switch format {
	case "RGBA":
		f = C.dotway_pw_format_rgba()
	case "RGBx":
		f = C.dotway_pw_format_rgbx()
	case "BGRA":
		f = C.dotway_pw_format_bgra()
	case "BGRx":
		f = C.dotway_pw_format_bgrx()
	default:
		return nil, errors.New("unknown fixture format")
	}
	if len(src) == 0 || width <= 0 || height <= 0 {
		return nil, errors.New("invalid fixture")
	}
	out := make([]byte, width*height*4)
	rc := C.dotway_pw_convert_rgba(
		f,
		(*C.uint8_t)(unsafe.Pointer(&src[0])), C.size_t(len(src)),
		C.uint32_t(width), C.uint32_t(height), C.int32_t(stride),
		(*C.uint8_t)(unsafe.Pointer(&out[0])), C.size_t(len(out)),
	)
	if rc != 0 {
		return nil, fmt.Errorf("convert fixture: %d", int(rc))
	}
	return out, nil
}
