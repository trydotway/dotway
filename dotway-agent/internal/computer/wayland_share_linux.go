//go:build linux && !android

package computer

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"os"
	"path/filepath"
	"regexp"
	"sync"
	"syscall"
	"time"

	"github.com/godbus/dbus/v5"
)

const (
	screenShareSchema = 1
	screenShareScope  = "one-monitor-pictures"
	// controlShareScope is the consent of the RemoteDesktop dialog: pictures of one
	// display, and the devices that the person allowed there, or none.
	controlShareScope = "one-monitor-control"
	windowShareScope  = "one-window-pictures"
	// waylandShareLimit bounds one picture with a remembered consent. No person
	// has to answer then.
	waylandShareLimit = 15 * time.Second
)

var _ ScreenShares = x11{}

// The portal of xdg-desktop-portal hands out random UUIDs.
var portalToken = regexp.MustCompile(`^[0-9a-fA-F-]{8,64}$`)

// screenShareRecord is the remembered consent. The token opens the chosen
// monitor without a dialog, so the file is private to the local user, and the
// token appears in no answer, log or error.
type screenShareRecord struct {
	Schema      int       `json:"schema"`
	Scope       string    `json:"scope"`
	Device      string    `json:"device"`
	Actor       string    `json:"actor"`
	UID         int       `json:"uid"`
	ComputerUse int64     `json:"computer_use"`
	Enrollment  string    `json:"enrollment,omitempty"`
	Since       time.Time `json:"since"`
	Used        time.Time `json:"used"`
	Token       string    `json:"token"`

	// Only of a consent for input.
	Devices   uint32 `json:"devices,omitempty"`
	Clipboard bool   `json:"clipboard,omitempty"`
}

func screenScope(o ScreenShareOwner) string {
	if o.Window {
		return windowShareScope
	}
	return screenShareScope
}

func (r screenShareRecord) belongsTo(o ScreenShareOwner) bool {
	return r.of(o, screenScope(o)) || !o.Window && r.showsDisplay(o)
}

func (r screenShareRecord) showsDisplay(o ScreenShareOwner) bool {
	return r.of(o, controlShareScope) && InputDevices(r.Devices)&^inputDevices == 0
}

func (r screenShareRecord) of(o ScreenShareOwner, scope string) bool {
	return r.Schema == screenShareSchema && r.Scope == scope && r.UID == os.Getuid() &&
		o.Device != "" && r.Device == o.Device && o.Actor != "" && r.Actor == o.Actor &&
		r.ComputerUse == o.ComputerUse && r.Enrollment == o.Enrollment && portalToken.MatchString(r.Token)
}

// readScreenShare accepts only a regular file that nobody else can read or
// could have written.
func readScreenShare(path string) (screenShareRecord, error) {
	var record screenShareRecord
	file, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_CLOEXEC, 0)
	if err != nil {
		return record, err
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return record, err
	}
	owner, ok := info.Sys().(*syscall.Stat_t)
	if !ok || !info.Mode().IsRegular() || info.Mode().Perm() != 0o600 || int(owner.Uid) != os.Getuid() || info.Size() > 4096 {
		return record, errors.New("the stored screen permission is not private")
	}
	if err := json.NewDecoder(file).Decode(&record); err != nil {
		return screenShareRecord{}, errors.New("the stored screen permission is not readable")
	}
	return record, nil
}

func writeScreenShare(path string, record screenShareRecord) error {
	return writePrivateJSON(path, record)
}

func writePrivateJSON(path string, value any) error {
	raw, err := json.Marshal(value)
	if err != nil {
		return err
	}
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".screen-share-*.tmp") // mode 0600
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if _, err = tmp.Write(append(raw, '\n')); err == nil {
		err = tmp.Sync()
	}
	if closeErr := tmp.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
}

func (x11) ScreenShareRoute(ctx context.Context) bool {
	return waylandSession() && waylandShareRoute(ctx)
}

func (x11) RememberedScreenShare(owner ScreenShareOwner) (time.Time, bool) {
	record, err := readScreenShare(owner.File)
	return record.Since, err == nil && record.belongsTo(owner)
}

// AskScreenShare opens the screen share dialog of GNOME. The person chooses the
// monitor there, and with a tick box whether GNOME remembers it.
func (x11) AskScreenShare(ctx context.Context, owner ScreenShareOwner) (HeldScreenShare, error) {
	if !waylandSession() || !waylandShareRoute(ctx) || os.Geteuid() == 0 {
		return nil, fmt.Errorf("%w: this desktop has no screen share dialog for Dotway", ErrUnavailable)
	}
	conn, err := dbus.SessionBus()
	if err != nil {
		return nil, fmt.Errorf("%w: Wayland session D-Bus is unavailable", ErrUnavailable)
	}
	return askWaylandShare(ctx, conn, owner, waylandUnlocked)
}

func askWaylandShare(ctx context.Context, conn *dbus.Conn, owner ScreenShareOwner, unlocked func(context.Context) error) (*waylandHeldShare, error) {
	if err := unlocked(ctx); err != nil {
		return nil, err
	}
	forgetWaylandShare(ctx, conn, owner.File)
	grant, err := newWaylandScreenCastClient(conn).openSource(ctx, "", sourceOf(owner), &portalRemember{renewed: keepScreenShare(owner, time.Now())})
	if err == nil {
		// The person can lock the screen while the dialog is open.
		if err = unlocked(ctx); err == nil {
			return &waylandHeldShare{grant: grant}, nil
		}
		_ = (&waylandHeldShare{grant: grant}).Close()
	}
	// A consent that came too late counts for nothing, here and in GNOME.
	forgetWaylandShare(context.WithoutCancel(ctx), conn, owner.File)
	return nil, err
}

type waylandHeldShare struct {
	grant *waylandScreenCastGrant
	used  bool
}

// Remembered is false if the person took the tick away, or the desktop cannot
// remember.
func (h *waylandHeldShare) Remembered() bool { return h.grant.Restore != "" }

func (h *waylandHeldShare) Close() error {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	return h.grant.Close(ctx)
}

// keepScreenShare stores the next token at once: the desktop has already
// forgotten the one before.
func keepScreenShare(owner ScreenShareOwner, since time.Time) func(string) error {
	return func(token string) error {
		record := screenShareRecord{
			Schema: screenShareSchema, Scope: screenScope(owner), Device: owner.Device, Actor: owner.Actor, UID: os.Getuid(),
			ComputerUse: owner.ComputerUse, Enrollment: owner.Enrollment, Since: since.UTC(), Used: time.Now().UTC(), Token: token,
		}
		if !record.belongsTo(owner) {
			return fmt.Errorf("%w: the screen permission has no owner", ErrUnavailable)
		}
		if err := writeScreenShare(owner.File, record); err != nil {
			return fmt.Errorf("%w: the screen permission could not be stored", ErrUnavailable)
		}
		return nil
	}
}

type windowStreamKey struct{}

// withWindowStream marks the stream of one window. Its picture is cut out of a
// buffer as large as a display.
func withWindowStream(ctx context.Context) context.Context {
	return context.WithValue(ctx, windowStreamKey{}, true)
}

func windowStream(ctx context.Context) bool {
	marked, _ := ctx.Value(windowStreamKey{}).(bool)
	return marked
}

func sourceOf(o ScreenShareOwner) uint32 {
	if o.Window {
		return waylandSourceWindow
	}
	return waylandSourceMonitor
}

// waylandShareExchange keeps two calls from using the same token: it is good
// for one of them, and the next one is on file only after that.
var waylandShareExchange sync.Mutex

// captureWaylandShare takes one picture in a session of its own, which ends
// with it. There is no stream between two pictures.
func captureWaylandShare(ctx context.Context, conn *dbus.Conn, source waylandPipeWireFrameSource, unlocked func(context.Context) error, region *image.Rectangle) (image.Image, error) {
	call, ok := requestedScreenShare(ctx)
	curtain := requestedCurtain(ctx)
	if !ok || curtain == nil {
		return nil, fmt.Errorf("%w: this picture has no consent or no badge", ErrUnavailable)
	}
	if given, ok := call.held.(*waylandHeldInput); ok && given != nil {
		return captureWaylandControl(ctx, conn, source, unlocked, region, call.owner, given)
	}
	if record, err := readScreenShare(call.owner.File); call.held == nil && err == nil && !call.owner.Window && record.showsDisplay(call.owner) {
		return captureWaylandControl(ctx, conn, source, unlocked, region, call.owner, nil)
	}
	held, _ := call.held.(*waylandHeldShare)
	if held != nil && !screenShareKept(ctx) {
		defer held.Close()
	}
	if err := unlocked(ctx); err != nil {
		return nil, err
	}
	if call.owner.Window {
		ctx = withWindowStream(ctx)
	}
	if held != nil {
		if held.used {
			if err := held.grant.renewRemote(ctx); err != nil {
				return nil, err
			}
		}
		held.used = true
	}
	bounded, cancel := context.WithTimeout(ctx, waylandShareLimit)
	defer cancel()
	if held == nil {
		var err error
		if held, err = restoreWaylandShare(bounded, conn, call.owner); err != nil {
			return nil, err
		}
		defer held.Close()
	}
	defer curtain.Reveal()
	img, err := held.grant.Capture(bounded, curtainSource{waylandBoundedSource{source, waylandFrameLimit}, curtain})
	if err == nil {
		if err = unlocked(bounded); err == nil {
			err = bounded.Err()
		}
	}
	if err == nil && img == nil {
		err = fmt.Errorf("%w: Wayland portal returned no frame", ErrUnavailable)
	}
	if err == nil && !call.owner.Window {
		img, err = shownDisplay(ctx, img, held.grant.Streams, region)
	}
	if err != nil {
		clearFrame(img)
		if signalledClosed(held.grant) && ctx.Err() == nil {
			// GNOME's own stop button, next to the clock: the person took the
			// consent back, not only this picture.
			forgetWaylandShare(context.WithoutCancel(ctx), conn, call.owner.File)
		}
		return nil, err
	}
	return img, nil
}

// shownDisplay tells the caller which part of the desktop the picture shows,
// and cuts the wanted part out. The rest is wiped, never returned.
func shownDisplay(ctx context.Context, img image.Image, streams []waylandScreenCastStream, region *image.Rectangle) (image.Image, error) {
	target, err := waylandPortalTarget(streams)
	if err != nil {
		if region == nil {
			return img, nil // a whole picture needs no place
		}
		return img, err
	}
	b, size := target.Bounds, img.Bounds()
	display := image.Rect(b.X, b.Y, b.X+b.Width, b.Y+b.Height)
	if region == nil {
		reportCaptureDisplay(ctx, display)
		return img, nil
	}
	if region.Empty() || !region.In(display) {
		return img, fmt.Errorf("%w (%d, %d, %d x %d)", ErrOutsideShare, b.X, b.Y, b.Width, b.Height)
	}
	rgba, ok := img.(*image.RGBA)
	if !ok {
		return img, fmt.Errorf("%w: unexpected picture format", ErrUnavailable)
	}
	// Pixels and places differ on a scaled display.
	at := func(n, from, logical, pixels int) int { return (n - from) * pixels / logical }
	cut := image.Rect(at(region.Min.X, b.X, b.Width, size.Dx()), at(region.Min.Y, b.Y, b.Height, size.Dy()),
		at(region.Max.X, b.X, b.Width, size.Dx()), at(region.Max.Y, b.Y, b.Height, size.Dy()))
	if cut.Empty() {
		return img, fmt.Errorf("%w: the part is too small", ErrUnavailable)
	}
	out := image.NewRGBA(image.Rect(0, 0, cut.Dx(), cut.Dy()))
	for y := range cut.Dy() {
		from := rgba.PixOffset(size.Min.X+cut.Min.X, size.Min.Y+cut.Min.Y+y)
		copy(out.Pix[y*out.Stride:][:4*cut.Dx()], rgba.Pix[from:])
	}
	clear(rgba.Pix)
	reportCaptureDisplay(ctx, display)
	return out, nil
}

func signalledClosed(grant *waylandScreenCastGrant) bool {
	select {
	case <-grant.Closed():
		return true
	default:
		return false
	}
}

func restoreWaylandShare(ctx context.Context, conn *dbus.Conn, owner ScreenShareOwner) (*waylandHeldShare, error) {
	waylandShareExchange.Lock()
	defer waylandShareExchange.Unlock()
	record, err := readScreenShare(owner.File)
	if err != nil || !record.belongsTo(owner) {
		return nil, ErrScreenShareAgain
	}
	grant, err := newWaylandScreenCastClient(conn).openSource(ctx, "", sourceOf(owner), &portalRemember{
		token: record.Token, spend: func() error { return os.Remove(owner.File) }, renewed: keepScreenShare(owner, record.Since),
	})
	if err != nil {
		return nil, err
	}
	return &waylandHeldShare{grant: grant}, nil
}

func (x11) ForgetScreenShare(ctx context.Context, owner ScreenShareOwner) error {
	return ForgetScreenShareFile(ctx, owner.File)
}

// ForgetScreenShareFile deletes the stored consent here and in the desktop.
func ForgetScreenShareFile(ctx context.Context, path string) error {
	if _, err := os.Lstat(path); errors.Is(err, os.ErrNotExist) {
		return nil
	}
	conn, err := dbus.SessionBus()
	if err != nil {
		conn = nil
	}
	forgetWaylandShare(ctx, conn, path)
	if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
		return errors.New("the stored screen permission could not be deleted")
	}
	return nil
}

// ScreenShareFile reports the stored consent without its token.
func ScreenShareFile(path string) (device string, since, used time.Time, ok bool) {
	record, err := readScreenShare(path)
	if err != nil || record.Schema != screenShareSchema || record.UID != os.Getuid() {
		return "", time.Time{}, time.Time{}, false
	}
	return record.Device, record.Since, record.Used, true
}

// The file goes first: without it Dotway cannot use the consent anymore, even
// if the desktop does not answer. Then the desktop is told later, see
// shareLeftoverFile.
func forgetWaylandShare(ctx context.Context, conn *dbus.Conn, path string) {
	waylandShareExchange.Lock()
	defer waylandShareExchange.Unlock()
	record, err := readScreenShare(path)
	_ = os.Remove(path)
	if err != nil || !portalToken.MatchString(record.Token) {
		return
	}
	dropShareToken(ctx, conn, filepath.Dir(path), record)
}

// curtainSource takes the badge off the screen before the first frame.
type curtainSource struct {
	waylandPipeWireFrameSource
	curtain CaptureCurtain
}

func (s curtainSource) ReadFrame(ctx context.Context, remote *os.File, streams []waylandScreenCastStream) (image.Image, error) {
	if err := s.curtain.Conceal(ctx); err != nil {
		return nil, fmt.Errorf("%w: the Dotway badge could not be taken off the picture", ErrUnavailable)
	}
	return s.waylandPipeWireFrameSource.ReadFrame(ctx, remote, streams)
}
