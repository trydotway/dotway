package computer

import (
	"context"
	"encoding/json"
	"fmt"
	"image"
	"io"
	"math"
	"os"
	"os/exec"
	"runtime"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/ebitengine/purego/objc"
)

func (d quartzDesktop) BeginControl(ctx context.Context, r ControlIndicatorRequest) (ControlLease, error) {
	if r.Prompt != nil && !questionFitsBadge(r.Prompt.prompt) {
		return nil, ErrQuestionTooLong
	}
	return beginBadge(ctx, d, r, runPanelHelper)
}

const nativeBadgeQuestions = true

// AskOwnQuestion shows one question of Dotway itself, such as the permissions
// that macOS still has to give. It reads no window and no pixel, so it works
// before any permission exists, and it stands for no capture and no input.
func AskOwnQuestion(ctx context.Context, title string, vietnamese *atomic.Bool, prompt *PromptDecision) (OwnQuestion, error) {
	if prompt == nil {
		return nil, ErrUnavailable
	}
	q, err := beginQuartz(ctx)
	if err != nil {
		return nil, err
	}
	displays, _, err := q.displays()
	if err != nil {
		return nil, err
	}
	at, known := pointerPosition()
	shown := displays[0]
	for _, d := range displays {
		if d.Primary {
			shown = d
		}
	}
	for _, d := range displays {
		if known && at.In(badgeBounds(d.Bounds)) {
			shown = d
		}
	}
	l := newNativeBadge(quartzDesktop{}, Window{}, []Display{shown}, ControlIndicatorRequest{TaskTitle: title, Vietnamese: vietnamese, Prompt: prompt})
	l.ownQuestion = true
	if l, err = startBadge(ctx, l, ControlStandby, runPanelHelper); err != nil {
		return nil, err
	}
	return l, nil
}

// CollapsePrompt takes an answered question away. The compact badge stays
// until the caller closes it.
func (l *nativeBadge) CollapsePrompt(ctx context.Context) error {
	if l.prompt == nil {
		return ErrUnavailable
	}
	if _, answered := l.prompt.Result(); !answered {
		return ErrUnavailable
	}
	return l.send(ctx, badgeUpdate{mode: ControlStandby, collapse: true})
}

var _ PromptCollapseLease = (*nativeBadge)(nil)

// pointerPosition is in the global coordinates of Quartz, from the top left of
// the main display.
func pointerPosition() (image.Point, bool) {
	q, err := loadQuartz()
	if err != nil {
		return image.Point{}, false
	}
	defer panelPool()()
	at := objc.Send[cgPoint](panelClass("NSEvent"), objc.RegisterName("mouseLocation"))
	return image.Pt(int(math.Floor(at.X)), int(math.Floor(q.displayBounds(q.mainDisplay()).Size.Height-at.Y))), true
}

// The app in front and the place of its window, from the window server alone.
// The badge says that Dotway looks or acts, it allows neither, so it needs no
// Accessibility: a picture is possible with Screen Recording only. Titles and
// pixels stay unread.
func (quartzDesktop) badgeForeground(ctx context.Context) (Window, error) {
	q, err := beginQuartz(ctx)
	if err != nil {
		return Window{}, err
	}
	pid, err := q.frontPID()
	if err != nil {
		return Window{}, err
	}
	items, err := q.cgWindows(ctx, cgWindowListOnScreenOnly|cgWindowListExcludeDesktopElements, false)
	if err != nil {
		return Window{}, fmt.Errorf("%w: the list of windows is unavailable", err)
	}
	w := Window{PID: int(pid), WindowID: windowIdentity("badge", strconv.Itoa(int(pid)))}
	if bounds, ok := frontWindowBounds(items, pid); ok {
		w.Bounds = BoundsOf(bounds)
	} else {
		w.Bounds = BoundsOf(q.displayBounds(q.mainDisplay()).image()) // the one with the menu bar
	}
	path := q.processPath(pid)
	if bundle, err := q.runningAppBundleID(pid); err == nil && path != "" {
		w.ScopeID = DarwinAppScopeID(bundle)
		w.RootOwnerID = windowIdentity("darwin-app", strconv.Itoa(int(pid)), path, strings.ToLower(bundle))
		w.Controllable = pid != int32(os.Getpid()) && !protectedDarwinProcess(path)
	}
	return w, nil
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
	// The question is fixed for the life of the badge.
	Prompt      *BadgePrompt `json:",omitempty"`
	OwnQuestion bool         `json:",omitempty"`
	Collapse    bool         `json:",omitempty"`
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
			if l.prompt != nil && (b[0] == panelDeclined || b[0] >= '0' && b[0] <= '9') {
				if b[0] == panelDeclined {
					l.prompt.DeclineLocal()
				} else {
					l.prompt.SelectLocal(int(b[0] - '0'))
				}
				continue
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
	update := func(m ControlMode, d []Display, collapse bool) error {
		command := panelCommand{Mode: m, English: l.vietnamese != nil && !l.vietnamese.Load(), TaskTitle: taskTitle, Monitors: d, Collapse: collapse}
		if len(d) > 0 && l.prompt != nil {
			command.Prompt, command.OwnQuestion = &l.prompt.prompt, l.ownQuestion
		}
		if e := enc.Encode(command); e != nil {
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
	if err = update(mode, l.displays, false); err != nil {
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
			if u.collapse {
				taskTitle = ""
			}
			e := update(mode, nil, u.collapse)
			u.ack <- e
			if e != nil {
				return e
			}
		}
	}
}
