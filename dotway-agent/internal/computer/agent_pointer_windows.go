package computer

import (
	"context"
	"fmt"
	"image"
	"image/color"
	"math"
	"runtime"
	"sync"
	"sync/atomic"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

// The windows of the pointers. Each one is a small layered window right above
// the window its agent works in, and not above everything: a program that the
// person puts over that window covers the pointer as well.
//
// One thread owns them all and ends when the last pointer is gone. Showing one
// never waits and never fails a call; the input itself does not depend on it.

type pointerAct uint8

const (
	pointerMoves pointerAct = iota
	pointerClicks
	pointerPresses // the button goes down and stays down
	pointerLifts
)

type pointerOrder struct {
	id     AgentIdentity
	act    pointerAct
	at     image.Point
	anchor uintptr // the window under the point
	base   uintptr // the window of the work, when that one closes
}

type pointerMark struct {
	id      AgentIdentity
	hwnd    uintptr
	ink     color.RGBA
	look    *pointerLook
	anchor  uintptr
	base    uintptr
	origin  image.Point // corner of the anchor when offset was taken
	goal    image.Point
	now     vec
	loose   bool // a drag: the window may move with the pointer
	clicked bool // the ring starts on arrival
	ring    time.Time
	touched time.Time
	placed  image.Point
	drawn   pointerFrame
	shown   bool
}

type pointerBoard struct {
	mu     sync.Mutex
	orders chan pointerOrder // nil while no thread runs
	wipes  atomic.Uint32
	still  sync.RWMutex // held for reading while a picture of the screen is made
}

var agentPointers pointerBoard

const (
	pointerTick  = 10 * time.Millisecond
	pointerWatch = 120 * time.Millisecond
	pointerLeave = 3 * time.Second

	gwHwndNext  = 2
	gwHwndPrev  = 3
	gaRoot      = 2
	gwlExStyle  = ^uintptr(19) // -20
	swpNoSize   = 0x0001
	swpNoMove   = 0x0002
	swpNoZOrder = 0x0004
	swpNoOwner  = 0x0200
	swpQuiet    = 0x0400 // SWP_NOSENDCHANGING
	hwndNormal  = ^uintptr(1)
	peekRemove  = 1
)

var peekMessage = user32.NewProc("PeekMessageW")

// showPointer tells where the agent of this call works. It returns at once.
func showPointer(ctx context.Context, base uintptr, p image.Point, act pointerAct) {
	id := AgentIdentityOf(ctx)
	if id.Key == "" {
		return
	}
	anchor := base
	if WorkWindow(ctx) == "" {
		hwnd, _, _ := windowFromPoint.Call(packPoint(p))
		if root, _, _ := getAncestor.Call(hwnd, gaRoot); root != 0 {
			anchor = root
		}
	}
	if base == 0 {
		base = anchor
	}
	if anchor != 0 {
		agentPointers.send(pointerOrder{id: id, act: act, at: p, anchor: anchor, base: base})
	}
}

// HideAgentPointers takes every pointer away, for Stop and everything else that
// ends the permission.
func HideAgentPointers() { agentPointers.wipes.Add(1) }

func (b *pointerBoard) send(o pointerOrder) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.orders == nil {
		b.orders = make(chan pointerOrder, 256)
		go b.run(b.orders, b.wipes.Load())
	}
	select {
	case b.orders <- o:
	default: // a step of a long way is missing on the screen, nothing more
	}
}

func (b *pointerBoard) run(orders chan pointerOrder, wiped uint32) {
	leave := func() {
		b.mu.Lock()
		if b.orders == orders {
			b.orders = nil
		}
		b.mu.Unlock()
	}
	end, err := beginWindows(context.Background())
	if err != nil {
		leave()
		return
	}
	defer end()
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	if ensureGoldenClass() != nil {
		leave()
		return
	}
	still := !goldenAnimationsEnabled()
	marks := map[string]*pointerMark{}
	last, step := time.Now(), time.Now()
	var message goldenMessage
	for {
		pause := pointerWatch
		for _, m := range marks {
			if m.busy(time.Now()) {
				pause = pointerTick
			}
		}
		timer := time.NewTimer(pause)
		select {
		case o := <-orders:
			b.take(marks, o)
			last = time.Now()
		case <-timer.C:
		}
		timer.Stop()
		for more := true; more; {
			select {
			case o := <-orders:
				b.take(marks, o)
				last = time.Now()
			default:
				more = false
			}
		}
		for {
			if got, _, _ := peekMessage.Call(uintptr(unsafe.Pointer(&message)), 0, 0, 0, peekRemove); got == 0 {
				break
			}
			goldenTranslateMessage.Call(uintptr(unsafe.Pointer(&message)))
			goldenDispatchMessage.Call(uintptr(unsafe.Pointer(&message)))
		}
		if now := b.wipes.Load(); now != wiped {
			wiped = now
			for key, m := range marks {
				m.close()
				delete(marks, key)
			}
		}
		// While the Agent takes a picture nothing moves; see captureWindows.
		if b.still.TryLock() {
			now := time.Now()
			for key, m := range marks {
				if !m.step(now, now.Sub(step), still) {
					m.close()
					delete(marks, key)
				}
			}
			step = now
			b.still.Unlock()
		}
		if len(marks) == 0 && time.Since(last) > pointerLeave {
			b.mu.Lock()
			if len(orders) == 0 {
				b.orders = nil
				b.mu.Unlock()
				return
			}
			b.mu.Unlock()
		}
	}
}

func (b *pointerBoard) take(marks map[string]*pointerMark, o pointerOrder) {
	m := marks[o.id.Key]
	if m == nil {
		var taken []color.RGBA
		for _, other := range marks {
			taken = append(taken, other.ink)
		}
		m = &pointerMark{ink: agentColor(o.id, taken), now: vec{float64(o.at.X), float64(o.at.Y)}}
		marks[o.id.Key] = m
	}
	if m.id.Name != o.id.Name {
		m.look = nil
	}
	m.id, m.anchor, m.base = o.id, o.anchor, o.base
	m.origin, m.goal, m.touched = goldenBounds(o.anchor).Min, o.at, time.Now()
	switch o.act {
	case pointerClicks:
		m.clicked, m.loose = true, false
	case pointerPresses:
		m.loose = true
	case pointerLifts:
		m.loose = false
	}
}

func (m *pointerMark) busy(now time.Time) bool {
	idle := now.Sub(m.touched)
	fading := func(from time.Duration) bool { return idle > from && idle < from+pointerFade+pointerTick }
	return !m.shown || m.clicked || !m.ring.IsZero() || m.now != (vec{float64(m.goal.X), float64(m.goal.Y)}) ||
		m.loose || fading(pointerRest) || fading(m.id.Stay)
}

// step brings the picture up to date. It is false when the pointer is over:
// its time has passed or its window is gone, minimized or on another desktop.
func (m *pointerMark) step(now time.Time, passed time.Duration, still bool) bool {
	idle := now.Sub(m.touched)
	if idle > m.id.Stay+pointerFade {
		return false
	}
	if !pointerHome(m.anchor) {
		if m.anchor == m.base || !pointerHome(m.base) {
			return false
		}
		m.anchor, m.origin = m.base, goldenBounds(m.base).Min
	}
	if at := goldenBounds(m.anchor).Min; at != m.origin {
		if moved := at.Sub(m.origin); !m.loose {
			m.goal = m.goal.Add(moved)
			m.now = vec{m.now.x + float64(moved.X), m.now.y + float64(moved.Y)}
		}
		m.origin = at
	}
	third, there := pointerGlide, false
	if m.loose {
		third = pointerDrag
	}
	if still {
		passed = time.Hour
	}
	m.now, there = closer(m.now, vec{float64(m.goal.X), float64(m.goal.Y)}, passed, third)
	if there && m.clicked {
		m.clicked = false
		if !still {
			m.ring = now
		}
	}
	frame := pointerFrame{alpha: pointerAlpha(idle, m.id.Stay), down: m.loose}
	if !m.ring.IsZero() {
		if age := now.Sub(m.ring); age < pointerRing {
			frame.ring = uint8(1 + 254*float64(age)/float64(pointerRing))
		} else {
			m.ring = time.Time{}
		}
	}
	return m.draw(frame) == nil
}

func pointerHome(hwnd uintptr) bool {
	visible, _, _ := goldenVisible.Call(hwnd)
	if visible == 0 {
		return false
	}
	minimized, _, _ := isIconic.Call(hwnd)
	return minimized == 0 && !cloaked(hwnd)
}

func (m *pointerMark) draw(frame pointerFrame) error {
	at := image.Pt(int(math.Round(m.now.x)), int(math.Round(m.now.y)))
	if m.hwnd == 0 {
		if err := m.open(at); err != nil {
			return err
		}
	}
	for range 2 {
		dpi, _, _ := goldenGetDPIForWindow.Call(m.hwnd)
		fresh := m.look == nil || m.look.dpi != int(dpi)
		if fresh {
			if dpi < 72 || dpi > 768 {
				return ErrUnavailable
			}
			look, err := newPointerLook(int(dpi), m.ink, m.id.Name)
			if err != nil {
				return err
			}
			m.look = look
		}
		corner := at.Sub(m.look.tip)
		switch {
		case fresh || !m.shown || frame != m.drawn:
			if err := updateLayered(m.hwnd, m.look.at(frame), &corner); err != nil {
				return err
			}
		case at != m.placed:
			goldenSetWindowPos.Call(m.hwnd, 0, uintptr(corner.X), uintptr(corner.Y), 0, 0, swpNoSize|swpNoZOrder|swpNoOwner|swpQuiet|goldenSWP_NOACTIVATE)
		}
		m.placed, m.drawn = at, frame
		// On another display the picture may need another size.
		if now, _, _ := goldenGetDPIForWindow.Call(m.hwnd); int(now) == m.look.dpi {
			break
		}
	}
	m.raise()
	if !m.shown {
		goldenSetWindowPos.Call(m.hwnd, 0, 0, 0, 0, 0, swpNoSize|swpNoMove|swpNoZOrder|swpNoOwner|swpQuiet|goldenSWP_NOACTIVATE|goldenSWP_SHOWWINDOW)
		m.shown = true
	}
	return nil
}

func (m *pointerMark) open(at image.Point) error {
	ex := uintptr(goldenWS_EX_TOOLWINDOW | goldenWS_EX_NOACTIVATE | goldenWS_EX_LAYERED | goldenWS_EX_TRANSPARENT)
	hwnd, _, err := goldenCreateWindowEx.Call(ex, uintptr(unsafe.Pointer(goldenClassName)), uintptr(unsafe.Pointer(windows.StringToUTF16Ptr("Dotway Agent"))),
		goldenWS_POPUP, uintptr(at.X), uintptr(at.Y), 1, 1, 0, 0, 0, 0)
	if hwnd == 0 {
		return fmt.Errorf("create the pointer of an agent: %w", err)
	}
	pid := windows.GetCurrentProcessId()
	tid, _, _ := goldenGetCurrentThreadID.Call()
	goldenStates.Store(hwnd, &goldenWindowState{pointer: true,
		registration: goldenRegistration{hwnd: hwnd, pid: int(pid), windowID: windowHandleID(hwnd, pid, tid)}})
	m.hwnd = hwnd
	return nil
}

func (m *pointerMark) close() {
	if m.hwnd != 0 {
		goldenStates.Delete(m.hwnd)
		goldenDestroyWindow.Call(m.hwnd)
		m.hwnd = 0
	}
}

func isAgentPointer(hwnd uintptr) bool {
	raw, ok := goldenStates.Load(hwnd)
	return ok && raw.(*goldenWindowState).pointer
}

func isTopmost(hwnd uintptr) bool {
	style, _, _ := getWindowLongPtr.Call(hwnd, gwlExStyle)
	return style&goldenWS_EX_TOPMOST != 0
}

// raise keeps the pointer right above its window in the order of the windows.
func (m *pointerMark) raise() {
	below := func(hwnd uintptr) uintptr {
		for range 64 {
			hwnd, _, _ = getWindowOwner.Call(hwnd, gwHwndNext)
			if hwnd == 0 || hwnd == m.anchor {
				break
			}
			if visible, _, _ := goldenVisible.Call(hwnd); visible != 0 && !isAgentPointer(hwnd) {
				break
			}
		}
		return hwnd
	}
	top := isTopmost(m.anchor)
	if below(m.hwnd) == m.anchor && isTopmost(m.hwnd) == top {
		return
	}
	const flags = swpNoSize | swpNoMove | swpNoOwner | swpQuiet | goldenSWP_NOACTIVATE
	if isTopmost(m.hwnd) != top {
		band := hwndNormal
		if top {
			band = goldenHWND_TOPMOST
		}
		goldenSetWindowPos.Call(m.hwnd, band, 0, 0, 0, 0, flags)
	}
	above := m.anchor
	for range 64 {
		above, _, _ = getWindowOwner.Call(above, gwHwndPrev)
		if above == 0 || !isAgentPointer(above) {
			break
		}
	}
	if above == 0 || isTopmost(above) && !top {
		// The window is the first of its kind, so the pointer becomes that.
		above = 0
		if top {
			above = goldenHWND_TOPMOST
		}
	}
	goldenSetWindowPos.Call(m.hwnd, above, 0, 0, 0, 0, flags)
}

// updateLayered gives a layered window its picture, and a new corner with it.
func updateLayered(hwnd uintptr, im *image.RGBA, corner *image.Point) error {
	w, h := im.Rect.Dx(), im.Rect.Dy()
	dc, _, _ := badgeDC.Call(0)
	if dc == 0 {
		return ErrUnavailable
	}
	defer badgeFreeDC.Call(dc)
	info := goldenBitmapInfo{Header: goldenBitmapInfoHeader{Size: uint32(unsafe.Sizeof(goldenBitmapInfoHeader{})), Width: int32(w), Height: -int32(h), Planes: 1, BitCount: 32}}
	var data unsafe.Pointer
	bitmap, _, _ := badgeDIB.Call(dc, uintptr(unsafe.Pointer(&info)), 0, uintptr(unsafe.Pointer(&data)), 0, 0)
	if bitmap == 0 || data == nil {
		return ErrUnavailable
	}
	defer goldenDeleteObject.Call(bitmap)
	copy(unsafe.Slice((*byte)(data), len(im.Pix)), badgeBGRA(im))
	old, _, _ := selectObject.Call(dc, bitmap)
	if old == 0 {
		return ErrUnavailable
	}
	defer selectObject.Call(dc, old)
	size, origin := goldenPoint{int32(w), int32(h)}, goldenPoint{}
	var place *goldenPoint
	if corner != nil {
		place = &goldenPoint{int32(corner.X), int32(corner.Y)}
	}
	blend := [4]byte{0, 0, 255, 1}
	if ok, _, e := layeredUpdate.Call(hwnd, 0, uintptr(unsafe.Pointer(place)), uintptr(unsafe.Pointer(&size)), dc, uintptr(unsafe.Pointer(&origin)), 0, uintptr(unsafe.Pointer(&blend[0])), 2); ok == 0 {
		return e
	}
	return nil
}
