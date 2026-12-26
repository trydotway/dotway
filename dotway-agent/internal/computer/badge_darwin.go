package computer

import (
	"bytes"
	"context"
	"encoding/json"
	"image"
	"image/png"
	"io"
	"os"
	"os/exec"
	"runtime"
	"strconv"
	"strings"
	"time"

	"github.com/ebitengine/purego/objc"
)

func (d quartzDesktop) BeginControl(ctx context.Context, r ControlIndicatorRequest) (ControlLease, error) {
	return beginBadge(ctx, d, r, runPanelHelper)
}

// AX metadata only, without asking for the title or a screen capture.
func (quartzDesktop) badgeForeground(ctx context.Context) (Window, error) {
	q, err := beginQuartz(ctx)
	if err != nil {
		return Window{}, err
	}
	if !q.axTrusted() {
		return Window{}, ErrUnavailable
	}
	system := q.makeAXSystem()
	if system == 0 {
		return Window{}, ErrUnavailable
	}
	defer q.release(system)
	app := q.attribute(system, "AXFocusedApplication")
	if app == 0 {
		return Window{}, ErrUnavailable
	}
	defer q.release(app)
	win := q.attribute(app, "AXFocusedWindow")
	if win == 0 {
		return Window{}, ErrUnavailable
	}
	defer q.release(win)
	var pid, wpid int32
	if q.axPID(app, &pid) != 0 || pid <= 0 || q.axPID(win, &wpid) != 0 || wpid != pid {
		return Window{}, ErrUnavailable
	}
	path := q.processPath(pid)
	bundle, e := q.runningAppBundleID(pid)
	b, err := q.axBounds(win)
	hash := q.cfHash(win)
	if e != nil || err != nil || b.Empty() || path == "" || hash == 0 {
		return Window{}, ErrUnavailable
	}
	return Window{Bounds: BoundsOf(b), PID: int(pid), ScopeID: DarwinAppScopeID(bundle),
		WindowID:     windowIdentity("badge", strconv.Itoa(int(pid)), strconv.FormatUint(uint64(hash), 10)),
		RootOwnerID:  windowIdentity("darwin-app", strconv.Itoa(int(pid)), path, strings.ToLower(bundle)),
		Controllable: pid != int32(os.Getpid()) && !protectedDarwinProcess(path)}, nil
}

// AppKit must run on the process's initial thread. Run the same signed
// executable in a presentation-only role with inherited anonymous pipes.
// No network, app title, grant, service startup or input injection in this role.
const panelArg = "--internal-dotway-panel-v2"

type panelCommand struct {
	English   bool
	Mode      ControlMode
	TaskTitle string
	Monitors  []Display
}

func init() {
	if len(os.Args) != 2 || os.Args[1] != panelArg {
		return
	}
	runtime.LockOSThread()
	stat, e := os.Stdin.Stat()
	if e != nil || stat.Mode()&os.ModeNamedPipe == 0 {
		os.Exit(2)
	}
	if panelMain() != nil {
		os.Exit(1)
	}
	os.Exit(0)
}
func runPanelHelper(l *nativeBadge, mode ControlMode, ready chan<- error) error {
	path, err := os.Executable()
	if err != nil {
		return err
	}
	cmd := exec.Command(path, panelArg)
	input, err := cmd.StdinPipe()
	if err != nil {
		return err
	}
	output, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	if err = cmd.Start(); err != nil {
		return err
	}
	defer func() {
		input.Close()
		finished := make(chan struct{})
		go func() { _ = cmd.Wait(); close(finished) }()
		select {
		case <-finished:
		case <-time.After(400 * time.Millisecond):
			_ = cmd.Process.Kill()
			<-finished
		}
	}()
	signal := make(chan byte, 3)
	go func() {
		defer close(signal)
		var b [1]byte
		for {
			if _, e := io.ReadFull(output, b[:]); e != nil {
				return
			}
			if b[0] == 'S' {
				l.fence()
				return
			}
			select {
			case signal <- b[0]:
			case <-l.quit:
				return
			}
		}
	}()
	enc := json.NewEncoder(input)
	taskTitle := l.taskTitle
	update := func(m ControlMode, d []Display) error {
		if e := enc.Encode(panelCommand{Mode: m, English: l.vietnamese != nil && !l.vietnamese.Load(), TaskTitle: taskTitle, Monitors: d}); e != nil {
			return e
		}
		select {
		case v := <-signal:
			if v == 'V' {
				return nil
			}
		case <-l.quit:
			return context.Canceled
		case <-time.After(3 * time.Second):
		}
		return ErrUnavailable
	}
	if err = update(mode, l.displays); err != nil {
		return err
	}
	ready <- nil
	for {
		select {
		case <-l.quit:
			return nil
		case <-signal:
			return ErrUnavailable
		case u := <-l.changes:
			if u.mode != "" {
				mode = u.mode
			}
			if u.title != nil {
				taskTitle = *u.title
			}
			e := update(mode, nil)
			u.ack <- e
			if e != nil {
				return e
			}
		}
	}
}

type macBadge struct {
	window, view objc.ID
	g            goldenLayout
	brush        *badgePainter
	at           image.Point
}

func panelSend(o objc.ID, name string, args ...any) objc.ID {
	return objc.Send[objc.ID](o, objc.RegisterName(name), args...)
}
func panelClass(name string) objc.ID { return objc.ID(objc.GetClass(name)) }
func panelPool() func() {
	p := panelSend(panelClass("NSAutoreleasePool"), "new")
	return func() { panelSend(p, "drain") }
}
func (p *macBadge) display(mode ControlMode, taskTitle string, started, waiting time.Time, reduced bool) error {
	im := p.brush.paintTask(mode, time.Since(started), badgeElapsed(waiting), taskTitle, false, reduced)
	var buffer bytes.Buffer
	if e := png.Encode(&buffer, im); e != nil {
		return e
	}
	data := buffer.Bytes()
	raw := panelSend(panelClass("NSData"), "dataWithBytes:length:", &data[0], uintptr(len(data)))
	picture := panelSend(panelSend(panelClass("NSImage"), "alloc"), "initWithData:", raw)
	if picture == 0 {
		return ErrUnavailable
	}
	panelSend(p.view, "setImage:", picture)
	panelSend(picture, "release")
	panelSend(p.window, "display")
	if !objc.Send[bool](p.window, objc.RegisterName("isVisible")) {
		return ErrUnavailable
	}
	return nil
}
func panelMain() error {
	q, e := loadQuartz()
	if e != nil {
		return e
	}
	defer panelPool()()
	app := panelSend(panelClass("NSApplication"), "sharedApplication")
	if app == 0 {
		return ErrUnavailable
	}
	panelSend(app, "setActivationPolicy:", 2)
	panelSend(app, "finishLaunching")
	mainHeight := int(q.displayBounds(q.mainDisplay()).Size.Height)
	modeName := q.cfString("kCFRunLoopDefaultMode")
	defer q.release(modeName)
	reduced := objc.Send[bool](panelSend(panelClass("NSWorkspace"), "sharedWorkspace"), objc.RegisterName("accessibilityDisplayShouldReduceMotion"))
	input := make(chan panelCommand)
	go func() {
		defer close(input)
		dec := json.NewDecoder(os.Stdin)
		for {
			var cmd panelCommand
			if dec.Decode(&cmd) != nil {
				return
			}
			input <- cmd
		}
	}()
	var badges []*macBadge
	var mode ControlMode
	var taskTitle string
	var started, waiting time.Time
	var dragged *macBadge
	var anchor image.Point
	ticker := time.NewTicker(12 * time.Millisecond)
	defer ticker.Stop()
	for {
		cmd, ok, update := panelCommand{}, true, false
		select {
		case cmd, ok = <-input:
			update = true
		case <-ticker.C:
		}
		if !ok {
			return nil
		}
		drain := panelPool()
		if update {
			mode = cmd.Mode
			taskTitle = cmd.TaskTitle
			for _, b := range badges {
				b.brush.forceEnglish = cmd.English
			}
			if mode != ControlStandby && mode != ControlObserving && mode != ControlControlling {
				return ErrUnavailable
			}
			if len(badges) == 0 {
				if len(cmd.Monitors) == 0 || len(cmd.Monitors) > 64 {
					return ErrUnavailable
				}
				for _, d := range cmd.Monitors {
					g, valid := goldenLayoutFor(badgeBounds(d.Bounds), 96)
					if !valid {
						return ErrUnavailable
					}
					origin := g.clamp(g.chip.Min.Add(image.Pt(0, 20)))
					rect := cgRect{cgPoint{float64(origin.X), float64(mainHeight - origin.Y - g.chip.Dy())}, cgSize{float64(g.chip.Dx()), float64(g.chip.Dy())}}
					w := panelSend(panelSend(panelClass("NSPanel"), "alloc"), "initWithContentRect:styleMask:backing:defer:", rect, uintptr(1<<7), uintptr(2), false)
					if w == 0 {
						return ErrUnavailable
					}
					panelSend(w, "setOpaque:", false)
					panelSend(w, "setBackgroundColor:", panelSend(panelClass("NSColor"), "clearColor"))
					panelSend(w, "setLevel:", int64(25))
					panelSend(w, "setHidesOnDeactivate:", false)
					panelSend(w, "setCollectionBehavior:", uintptr(1|16|256))
					panelSend(w, "setHasShadow:", false)
					panelSend(w, "setSharingType:", uintptr(1))
					rect.Origin = cgPoint{}
					v := panelSend(panelSend(panelClass("NSImageView"), "alloc"), "initWithFrame:", rect)
					if v == 0 {
						return ErrUnavailable
					}
					panelSend(v, "setImageScaling:", uintptr(1))
					panelSend(w, "setContentView:", v)
					brush, e := newBadge(192)
					if e != nil {
						return e
					}
					brush.forceEnglish = cmd.English
					panelSend(w, "orderFrontRegardless")
					badges = append(badges, &macBadge{w, v, g, brush, origin})
				}
				started = time.Now()
			}
			waiting = time.Time{}
			if mode == ControlStandby {
				waiting = time.Now()
			}
		}
		if len(badges) > 0 && (update || badgeAnimating(started, waiting, reduced)) {
			for _, p := range badges {
				if e := p.display(mode, taskTitle, started, waiting, reduced); e != nil {
					return e
				}
			}
			if update {
				if _, e := os.Stdout.Write([]byte("V")); e != nil {
					return e
				}
			}
		}
		for i := 0; i < 48; i++ {
			ev := panelSend(app, "nextEventMatchingMask:untilDate:inMode:dequeue:", ^uintptr(0), panelSend(panelClass("NSDate"), "distantPast"), objc.ID(modeName), true)
			if ev == 0 {
				break
			}
			kind := int(panelSend(ev, "type"))
			win := panelSend(ev, "window")
			if kind != 1 && kind != 2 && kind != 6 {
				panelSend(app, "sendEvent:", ev)
				continue
			}
			for _, p := range badges {
				if win != p.window {
					continue
				}
				pt := objc.Send[cgPoint](ev, objc.RegisterName("locationInWindow"))
				local := image.Pt(int(pt.X), p.g.chip.Dy()-1-int(pt.Y))
				switch kind {
				case 1:
					if local.In(p.g.stop) {
						_, _ = os.Stdout.Write([]byte("S"))
						return nil
					}
					if p.g.contains(local) {
						dragged = p
						anchor = local
					}
				case 2:
					dragged = nil
				case 6:
					if dragged == p {
						p.at = p.g.clamp(p.at.Add(local.Sub(anchor)))
						panelSend(p.window, "setFrameOrigin:", cgPoint{float64(p.at.X), float64(mainHeight - p.at.Y - p.g.chip.Dy())})
					}
				}
			}
		}
		drain()
	}
}
