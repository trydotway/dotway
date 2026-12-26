//go:build linux && !android

package computer

import (
	"context"
	"errors"
	"fmt"
	"image"
	"net"
	"time"

	"github.com/jezek/xgb/damage"
	"github.com/jezek/xgb/shm"
	"github.com/jezek/xgb/xproto"
	"golang.org/x/sys/unix"
)

var errX11ShmUnavailable = errors.New("MIT-SHM capture unavailable")

type x11ImageReply struct {
	depth  byte
	visual xproto.Visualid
	data   []byte
}

func (x *xClient) x11ShmSupported() bool {
	if shm.Init(x.conn) != nil {
		return false
	}
	reply, err := shm.QueryVersion(x.conn).Reply()
	return err == nil && reply != nil
}

func (x *xClient) x11DamageSupported() bool {
	if damage.Init(x.conn) != nil {
		return false
	}
	reply, err := damage.QueryVersion(x.conn, 1, 1).Reply()
	return err == nil && reply != nil && reply.MajorVersion >= 1
}

// x11ShmImage transfers one image through a private SysV shared-memory
// segment. The segment is mode 0600, attached to the X server only after the
// extension handshake succeeds, marked for deletion immediately afterwards,
// and copied before either side detaches.
func (x *xClient) x11ShmImage(ctx context.Context, drawable xproto.Drawable, rect image.Rectangle) (x11ImageReply, error) {
	if err := ctx.Err(); err != nil {
		return x11ImageReply{}, err
	}
	if rect.Empty() || rect.Min.X < -32768 || rect.Min.X > 32767 || rect.Min.Y < -32768 || rect.Min.Y > 32767 ||
		rect.Dx() > 65535 || rect.Dy() > 65535 || int64(rect.Dx())*int64(rect.Dy()) > MaxCapturePixels {
		return x11ImageReply{}, errX11ShmUnavailable
	}
	if !x.x11ShmSupported() {
		return x11ImageReply{}, errX11ShmUnavailable
	}
	// Four bytes per pixel is a safe upper bound for the supported TrueColor
	// formats (16/24/32 bpp, scanline padding <= 32).
	size64 := int64(rect.Dx()) * int64(rect.Dy()) * 4
	if size64 <= 0 || size64 > int64(^uint(0)>>1) {
		return x11ImageReply{}, errX11ShmUnavailable
	}
	shmid, err := unix.SysvShmGet(unix.IPC_PRIVATE, int(size64), unix.IPC_CREAT|unix.IPC_EXCL|0600)
	if err != nil {
		return x11ImageReply{}, errX11ShmUnavailable
	}
	removed := false
	defer func() {
		if !removed {
			_, _ = unix.SysvShmCtl(shmid, unix.IPC_RMID, nil)
		}
	}()
	data, err := unix.SysvShmAttach(shmid, 0, 0)
	if err != nil {
		return x11ImageReply{}, fmt.Errorf("%w: shmat: %v", errX11ShmUnavailable, err)
	}
	defer unix.SysvShmDetach(data)

	seg, err := shm.NewSegId(x.conn)
	if err != nil {
		return x11ImageReply{}, errX11ShmUnavailable
	}
	if err := shm.AttachChecked(x.conn, seg, uint32(shmid), false).Check(); err != nil {
		return x11ImageReply{}, fmt.Errorf("%w: XShmAttach: %v", errX11ShmUnavailable, err)
	}
	defer func() { _ = shm.DetachChecked(x.conn, seg).Check() }()
	if _, err := unix.SysvShmCtl(shmid, unix.IPC_RMID, nil); err != nil {
		return x11ImageReply{}, fmt.Errorf("%w: IPC_RMID: %v", errX11ShmUnavailable, err)
	}
	removed = true

	reply, err := shm.GetImage(x.conn, drawable, int16(rect.Min.X), int16(rect.Min.Y),
		uint16(rect.Dx()), uint16(rect.Dy()), ^uint32(0), xproto.ImageFormatZPixmap, seg, 0).Reply()
	if err != nil || reply == nil || int(reply.Size) > len(data) {
		return x11ImageReply{}, fmt.Errorf("%w: XShmGetImage err=%v size=%d buffer=%d", errX11ShmUnavailable, err, func() uint32 {
			if reply != nil {
				return reply.Size
			}
			return 0
		}(), len(data))
	}
	if err := ctx.Err(); err != nil {
		return x11ImageReply{}, err
	}
	raw := append([]byte(nil), data[:reply.Size]...)
	return x11ImageReply{depth: reply.Depth, visual: reply.Visual, data: raw}, nil
}

func (x *xClient) x11Image(ctx context.Context, drawable xproto.Drawable, rect image.Rectangle) (x11ImageReply, string, error) {
	if reply, err := x.x11ShmImage(ctx, drawable, rect); err == nil {
		return reply, "xshm", nil
	}
	reply, err := xproto.GetImage(x.conn, xproto.ImageFormatZPixmap, drawable,
		int16(rect.Min.X), int16(rect.Min.Y), uint16(rect.Dx()), uint16(rect.Dy()), ^uint32(0)).Reply()
	if err != nil || reply == nil {
		return x11ImageReply{}, "", errors.New("X11 image pixels are unavailable")
	}
	return x11ImageReply{depth: reply.Depth, visual: reply.Visual, data: reply.Data}, "xgetimage", nil
}

// CaptureFeatures reports negotiated native extension availability without
// reading any desktop pixels.
func (x11) CaptureFeatures(ctx context.Context) (captureBackend, damageSignal string) {
	x, err := openX(ctx)
	if err != nil {
		return "none", "none"
	}
	defer x.close()
	captureBackend, damageSignal = "xgetimage", "hash"
	if x.x11ShmSupported() {
		captureBackend = "xshm"
	}
	if x.x11DamageSupported() {
		damageSignal = "xdamage"
	}
	return captureBackend, damageSignal
}

// DisplayCaptureBackend mirrors the actual X11 acquisition preference without
// reading pixels: MIT-SHM/XShm first, then same-session XGetImage. Wayland is
// reported separately because its authorized capture route is portal/PipeWire.
func (x11) DisplayCaptureBackend(ctx context.Context) string {
	if ctx.Err() != nil {
		return "none"
	}
	if waylandSession() {
		if waylandCaptureQualified {
			return "wayland_screencast_pipewire"
		}
		return "wayland_portal_unqualified"
	}
	backend, _ := (x11{}).CaptureFeatures(ctx)
	return backend
}

// WaitForDamage uses XDamage only as an early wake signal. A timeout is not
// treated as proof that pixels are stable; the settle engine still captures
// and compares its scoped thumbnail after this returns.
func (x11) WaitForDamage(ctx context.Context, expected Window, wait time.Duration) (bool, error) {
	if wait <= 0 {
		return false, nil
	}
	x, err := openX(ctx)
	if err != nil {
		return false, err
	}
	defer x.close()
	if !x.x11DamageSupported() {
		return false, errX11ShmUnavailable
	}
	active, err := x.activeWindowID()
	if err != nil || active <= 1 || active == x.root {
		return false, ErrWindowChanging
	}
	active = x.x11ClientWindow(active)
	current, err := x.describeWindow(active)
	if err != nil || current.WindowID != expected.WindowID || current.ScopeID != expected.ScopeID || current.PID != expected.PID {
		return false, ErrWindowChanging
	}
	id, err := damage.NewDamageId(x.conn)
	if err != nil {
		return false, err
	}
	if err := damage.CreateChecked(x.conn, id, xproto.Drawable(active), damage.ReportLevelNonEmpty).Check(); err != nil {
		return false, err
	}
	defer func() { _ = damage.DestroyChecked(x.conn, id).Check() }()

	deadline := time.Now().Add(wait)
	if ctxDeadline, ok := ctx.Deadline(); ok && ctxDeadline.Before(deadline) {
		deadline = ctxDeadline
	}
	if err := x.wire.SetReadDeadline(deadline); err != nil {
		return false, err
	}
	for {
		event, err := x.conn.WaitForEvent()
		if err != nil {
			var ne net.Error
			if errors.As(err, &ne) && ne.Timeout() {
				return false, nil
			}
			if ctx.Err() != nil {
				return false, ctx.Err()
			}
			return false, err
		}
		if event == nil {
			return false, nil
		}
		if notify, ok := event.(damage.NotifyEvent); ok && notify.Damage == id {
			return true, nil
		}
	}
}
