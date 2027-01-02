package tools

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"image"
	"strings"
	"sync"
	"time"

	"dotway.dev/agent/internal/chess"
	"dotway.dev/agent/internal/computer"
	"dotway.dev/agent/internal/engine"
)

// A task session is a game in one part of one window, for two players that take
// turns (Spec 014, FR-014-032 to 036). It gives a chat what single calls lack:
// a memory of whose turn it is and of the board as it was, so that a move made
// between two calls is not missed.
//
//   - The person at the computer allows it on the screen, for this window, this
//     part of it and a time. Nobody else can: the question belongs to Dotway,
//     and no tool controls windows of Dotway.
//   - Dotway looks at that part only, and only while a player waits or moves.
//   - It works in the window from behind, so the person can go on working.
//   - The badge stays for the whole session. Its Stop, Computer Use turned off
//     and a lock of the computer end it at once.
//   - Every seat has its own key. A player cannot move for the other one.
//
// Dotway cannot wake a chat. A player that has finished its answer comes back
// only when its client or a person asks it to; the session waits meanwhile.

type sessionState string

const (
	sessionAsking   sessionState = "asking"
	sessionActive   sessionState = "active"
	sessionPaused   sessionState = "paused"
	sessionFinished sessionState = "finished"
	sessionStopped  sessionState = "stopped"
)

const (
	sessionAskLimit = 4 * time.Minute
	sessionWaitMost = 25 * time.Second
	sessionPoll     = 700 * time.Millisecond
	sessionQuiet    = 15 * time.Minute // without any call of a player
	moveSeen        = 4 * time.Second  // for the program to show a move
	maxSessionMoves = 600
)

type sessionSeat struct {
	name   string
	key    string
	person bool   // moves by hand on the screen, not through a tool
	chat   string // short mark of the conversation that took the seat
	joined bool
}

type sessionMove struct {
	By   string    `json:"by"`
	Move string    `json:"move"`
	Chat string    `json:"chat,omitempty"`
	At   time.Time `json:"at"`
}

type taskSession struct {
	id      string
	owner   desktopActor
	window  computer.Window
	area    image.Rectangle // inside the window, so it follows a move
	cols    int
	rows    int
	flipped bool
	until   time.Time

	mu       sync.Mutex
	state    sessionState
	why      string
	seats    [2]sessionSeat
	turn     int
	game     *chess.Game // nil without rules
	split    float64
	look     []cellLook // the board as the players left it
	moves    []sessionMove
	lastCall time.Time
	news     chan struct{} // closed at every change
	lease    computer.ControlLease
	end      context.CancelFunc
	ctx      context.Context
}

type taskSessions struct {
	mu  sync.Mutex
	now *taskSession // one at a time on a computer
}

func (s *taskSession) changed() {
	close(s.news)
	s.news = make(chan struct{})
}

// over tells whether the session has ended for good. The lock is held.
func (s *taskSession) over() bool { return s.state == sessionStopped || s.state == sessionFinished }

// finish ends the session, once. The badge goes with it.
func (s *taskSession) finish(state sessionState, why string) {
	s.mu.Lock()
	leave := s.conclude(state, why)
	s.mu.Unlock()
	leave()
}

// conclude ends the session for everybody who looks at it from now on. The lock
// is held; what it returns takes the badge away and is called without the lock.
func (s *taskSession) conclude(state sessionState, why string) (leave func()) {
	if s.over() {
		return func() {}
	}
	s.state, s.why = state, why
	lease := s.lease
	s.lease = nil
	s.changed()
	return func() {
		s.end()
		computer.HideAgentPointers()
		if lease != nil {
			_ = lease.Close()
		}
	}
}

// endSessions is for everything that takes the permission away.
func (v *visionRuntime) endSessions(why string) {
	v.sessions.mu.Lock()
	s := v.sessions.now
	v.sessions.mu.Unlock()
	if s != nil {
		s.finish(sessionStopped, why)
	}
}

func sessionStep(name string, args map[string]any) map[string]any {
	if name != "desktop.use" {
		return nil
	}
	raw, _ := args["actions"].([]any)
	if len(raw) != 1 {
		return nil
	}
	step, _ := raw[0].(map[string]any)
	if kind, _ := step["type"].(string); kind != "session" {
		return nil
	}
	return step
}

var sessionFields = map[string][]string{
	"start":  {"app", "title", "window_id", "region", "space", "grid", "flipped", "rules", "fen", "me", "other", "first", "minutes", "other_is_person"},
	"join":   {"session", "me"},
	"wait":   {"session", "key", "timeout_ms"},
	"move":   {"session", "key", "move", "cells"},
	"status": {"session", "key"},
	"pause":  {"session", "key"},
	"resume": {"session", "key"},
	"resign": {"session", "key"},
	"stop":   {"session", "key"},
}

type sessionError struct {
	code string
	err  error
}

func (e *sessionError) Error() string { return e.err.Error() }
func (e *sessionError) Unwrap() error { return e.err }

func sessionRefusal(code, format string, args ...any) error {
	return &sessionError{code, fmt.Errorf(format, args...)}
}

// desktopSession answers one session step. It does not hold the slot for
// desktop work while it waits, so the other player can move meanwhile.
func (v *visionRuntime) desktopSession(ctx context.Context, step map[string]any) (any, error) {
	started := time.Now()
	op, _ := step["op"].(string)
	fields, known := sessionFields[op]
	if !known {
		return nil, errors.New("session needs op: start, join, wait, move, status, pause, resume, resign or stop")
	}
	for key := range step {
		if key != "type" && key != "op" && !contains(fields, key) {
			return nil, fmt.Errorf("unexpected field %q for session %s; allowed fields: %s", key, op, strings.Join(fields, ", "))
		}
	}
	ctx = context.WithValue(ctx, desktopV2ScopeKey{}, true)
	var s *taskSession
	seat := -1
	var err error
	extra := map[string]any{}
	switch op {
	case "start":
		s, err = v.startSession(ctx, step)
		seat = 0
	case "join":
		s, seat, err = v.joinSession(ctx, step)
	default:
		if s, seat, err = v.seatOf(ctx, step); err != nil {
			break
		}
		switch op {
		case "wait":
			ms := 0
			if ms, err = v2Int(step, "timeout_ms", int(sessionWaitMost.Milliseconds()), 100, int(sessionWaitMost.Milliseconds())); err == nil {
				err = v.waitTurn(ctx, s, seat, time.Duration(ms)*time.Millisecond)
			}
		case "move":
			err = v.moveInSession(ctx, s, seat, step, extra)
		case "pause":
			err = s.pause("paused by " + s.seats[seat].name)
		case "resume":
			err = v.resumeSession(ctx, s)
		case "resign":
			err = v.resignSession(s, seat)
		case "stop":
			s.finish(sessionStopped, "stopped by "+s.seats[seat].name)
		}
	}
	return v.sessionResult(ctx, s, seat, op, extra, err, started)
}

func contains(list []string, s string) bool {
	for _, item := range list {
		if item == s {
			return true
		}
	}
	return false
}

func shortMark(id string) string {
	if id == "" {
		return ""
	}
	return fingerprintText(id)[:8]
}

func randomHex(bytes int) (string, error) {
	raw := make([]byte, bytes)
	if _, err := rand.Read(raw); err != nil {
		return "", err
	}
	return hex.EncodeToString(raw), nil
}

func sessionName(step map[string]any, key string) (string, error) {
	name, _ := step[key].(string)
	name = strings.Join(strings.Fields(name), " ")
	if n := len([]rune(name)); n < 1 || n > 24 {
		return "", fmt.Errorf("%s is a name of 1-24 characters", key)
	}
	return name, nil
}

// workIn is the context for looking at and acting in the window of s.
func (v *visionRuntime) workIn(ctx context.Context, s *taskSession) context.Context {
	return computer.WithWorkWindow(ctx, s.window.WindowID)
}

// place is where the board is now. The size of the window must not change,
// because the board changes with it.
func (v *visionRuntime) place(ctx context.Context, s *taskSession) (computer.Window, image.Rectangle, error) {
	w, err := v.backend.ActiveWindow(v.workIn(ctx, s))
	if err != nil {
		return w, image.Rectangle{}, err
	}
	if err := v.checkScope(ctx, w); err != nil {
		return w, image.Rectangle{}, err
	}
	if w.WindowID != s.window.WindowID {
		return w, image.Rectangle{}, sessionRefusal("DIALOG_OPEN", "the game window shows a dialog; a person or a background batch has to answer it first")
	}
	if w.ScopeID != s.window.ScopeID || w.Width != s.window.Width || w.Height != s.window.Height {
		return w, image.Rectangle{}, sessionRefusal("WINDOW_CHANGED", "the window has another size than when the session began, so the board is not where it was")
	}
	return w, s.area.Add(image.Pt(w.X, w.Y)), nil
}

func (v *visionRuntime) lookAtBoard(ctx context.Context, s *taskSession) ([]cellLook, *image.RGBA, error) {
	_, rect, err := v.place(ctx, s)
	if err != nil {
		return nil, nil, err
	}
	img, err := v.capturePixels(v.workIn(ctx, s), &rect, true)
	if err != nil {
		return nil, nil, err
	}
	pixels := toRGBA(img)
	return readBoard(pixels, s.cols, s.rows), pixels, nil
}

func (v *visionRuntime) startSession(ctx context.Context, step map[string]any) (*taskSession, error) {
	asker, asks := v.backend.(computer.PersonAsker)
	if _, finds := v.backend.(computer.WindowFinder); !asks || !finds || v.indicator == nil {
		return nil, fmt.Errorf("%w: task sessions are not available on this system", computer.ErrUnavailable)
	}
	if err := validateBackground(step); err != nil {
		return nil, errors.New("start needs the window: an app, a title or a window_id from list_windows")
	}
	me, err := sessionName(step, "me")
	if err != nil {
		return nil, err
	}
	other, err := sessionName(step, "other")
	if err != nil {
		return nil, err
	}
	if strings.EqualFold(me, other) {
		return nil, errors.New("me and other are two different players")
	}
	minutes, err := v2Int(step, "minutes", 60, 1, 180)
	if err != nil {
		return nil, err
	}
	s := &taskSession{cols: 8, rows: 8, state: sessionAsking, news: make(chan struct{}), lastCall: time.Now(), until: time.Now().Add(time.Duration(minutes) * time.Minute)}
	s.owner, _ = desktopScope(ctx)
	rules, err := v2String(step, "rules", "none", "none", "chess")
	if err != nil {
		return nil, err
	}
	if raw, given := step["grid"]; given {
		grid, err := parsePair(raw, "grid")
		if err != nil || grid.X < 1 || grid.Y < 1 || grid.X > 32 || grid.Y > 32 || rules == "chess" && grid != image.Pt(8, 8) {
			return nil, errors.New("grid is [columns, rows], at most 32 each, and [8, 8] for chess")
		}
		s.cols, s.rows = grid.X, grid.Y
	}
	s.flipped, _ = step["flipped"].(bool)
	first, err := v2String(step, "first", "me", "me", "other")
	if err != nil {
		return nil, err
	}
	person, _ := step["other_is_person"].(bool)
	s.seats = [2]sessionSeat{{name: me, joined: true, chat: shortMark(engine.ExecutionMetaFromContext(ctx).SessionID)}, {name: other, person: person, joined: person}}
	for i := range s.seats {
		if s.seats[i].key, err = randomHex(6); err != nil {
			return nil, err
		}
	}
	if s.id, err = randomHex(3); err != nil {
		return nil, err
	}
	s.id = strings.ToUpper(s.id)
	if first == "other" {
		s.turn = 1
	}

	v.sessions.mu.Lock()
	busy := v.sessions.now
	v.sessions.mu.Unlock()
	if busy != nil {
		busy.mu.Lock()
		over := busy.over()
		busy.mu.Unlock()
		if !over {
			return nil, sessionRefusal("SESSION_EXISTS", "another task session is open on this computer; its players or the person can stop it")
		}
	}
	if s.window, err = v.findWorkWindow(ctx, step); err != nil {
		return nil, err
	}
	if !v.takeDesktop(ctx) { // the last picture belongs to desktop work
		return nil, ctx.Err()
	}
	err = v.sessionArea(ctx, s, step)
	v.leaveDesktop()
	if err != nil {
		return nil, err
	}
	cells, _, err := v.lookAtBoard(ctx, s)
	if err != nil {
		return nil, err
	}
	s.look = cells
	if rules == "chess" {
		position := chess.Start()
		if raw, given := step["fen"]; given {
			fen, _ := raw.(string)
			if position, err = chess.ParseFEN(fen); err != nil {
				return nil, err
			}
		}
		// The side to move belongs to the first player.
		s.split = sideSplit(cells, &position, s.flipped)
		if wrong := wrongSquares(cells, &position, s.flipped, s.split); len(wrong) > 0 {
			return nil, sessionRefusal("BOARD_NOT_RECOGNIZED", "the region does not show the position the game begins with (%d of 64 squares differ: %s); give the exact edges of the 64 squares, without a frame, and flipped if Black is at the bottom", len(wrong), strings.Join(wrong[:min(len(wrong), 16)], " "))
		}
		s.game = chess.NewGame(position)
	}
	s.ctx, s.end = context.WithCancel(context.WithoutCancel(ctx))
	v.sessions.mu.Lock()
	v.sessions.now = s
	v.sessions.mu.Unlock()
	go v.askAndRun(asker, s, minutes, engine.ExecutionMetaFromContext(ctx))
	return s, v.waitAnswer(ctx, s)
}

// sessionArea reads the part of the window that belongs to the session.
func (v *visionRuntime) sessionArea(ctx context.Context, s *taskSession, step map[string]any) error {
	region, ok := step["region"].(map[string]any)
	if !ok {
		return errors.New("start needs region: {x, y, width, height}, the edges of the board")
	}
	var n [4]int
	for i, key := range []string{"x", "y", "width", "height"} {
		var err error
		if n[i], err = desktopInteger(region, key); err != nil {
			return err
		}
	}
	corners := [2]image.Point{{X: n[0], Y: n[1]}, {X: n[0] + n[2], Y: n[1] + n[3]}}
	space, err := v2String(step, "space", "screen", "screen", "image")
	if err != nil {
		return err
	}
	if space == "image" {
		seen := v.space
		if seen == nil || seen.owner != s.owner || seen.windowID != s.window.WindowID || seen.window != s.window.Bounds {
			return sessionRefusal("STALE_FRAME", "look at this window first with a background batch, or give the region in screen pixels")
		}
		for i := range corners {
			// The far edge is one pixel beyond the picture at most.
			edge := image.Pt(min(corners[i].X, seen.space.ImageWidth-1), min(corners[i].Y, seen.space.ImageHeight-1))
			if corners[i], ok = seen.space.toScreen(edge); !ok {
				return errors.New("the region lies outside the picture")
			}
		}
	}
	area := image.Rectangle{Min: corners[0], Max: corners[1]}
	window := windowRect(s.window)
	if area.Dx() < 16*s.cols || area.Dy() < 16*s.rows || !area.In(window) || !area.In(v.virtualDesktopRect(ctx)) {
		return errors.New("the region has to lie inside the window and on the displays, with at least 16 pixels for each cell")
	}
	s.area = area.Sub(window.Min)
	return nil
}

func (s *taskSession) question(minutes int, vietnamese bool) (title, text string) {
	game := "một trò chơi hai người"
	if s.game != nil {
		game = "một ván cờ vua"
	}
	window := []rune(s.window.Title)
	if len(window) > 80 {
		window = append(window[:79], '…')
	}
	second := s.seats[1].name
	if vietnamese {
		if s.seats[1].person {
			second += " (người chơi bằng tay)"
		}
		return "Dotway", fmt.Sprintf("Cho phép %s và %s chơi %s trong cửa sổ này?\n\n%s\n\nPhạm vi: chỉ vùng bàn chơi %d × %d điểm ảnh trong cửa sổ đó.\nThời hạn: %d phút.\n\nDotway chỉ nhìn vùng này trong lúc có người chờ lượt hoặc đi, và bấm vào đó khi tới lượt. Chuột và bàn phím vẫn là của bạn.\nDừng bất cứ lúc nào bằng nút Stop trên huy hiệu Dotway.",
			s.seats[0].name, second, game, string(window), s.area.Dx(), s.area.Dy(), minutes)
	}
	if s.seats[1].person {
		second += " (by hand)"
	}
	english := "a game for two"
	if s.game != nil {
		english = "a game of chess"
	}
	return "Dotway", fmt.Sprintf("Allow %s and %s to play %s in this window?\n\n%s\n\nOnly the board, %d × %d pixels inside that window.\nFor %d minutes.\n\nDotway looks at this part only while a player waits or moves, and clicks there when it is a player's turn. The mouse and the keyboard stay yours.\nStop it at any time with the button on the Dotway badge.",
		s.seats[0].name, second, english, string(window), s.area.Dx(), s.area.Dy(), minutes)
}

// askAndRun asks the person, shows the badge and watches over the session until
// it ends.
func (v *visionRuntime) askAndRun(asker computer.PersonAsker, s *taskSession, minutes int, meta engine.ExecutionMeta) {
	vietnamese := meta.BadgeVietnamese == nil || meta.BadgeVietnamese.Load()
	title, text := s.question(minutes, vietnamese)
	ask, cancel := context.WithTimeout(s.ctx, sessionAskLimit)
	yes, err := asker.AskPerson(ask, title, text)
	cancel()
	switch {
	case s.ctx.Err() != nil:
		return
	case err != nil:
		s.finish(sessionStopped, "not allowed: "+err.Error())
		return
	case !yes:
		s.finish(sessionStopped, "the person at the computer said no")
		return
	}
	lease, err := v.indicator.BeginControl(v.workIn(s.ctx, s), computer.ControlIndicatorRequest{
		Mode: computer.ControlObserving, TaskTitle: s.badgeTitle(vietnamese), Vietnamese: meta.BadgeVietnamese})
	if err != nil {
		s.finish(sessionStopped, "the Dotway badge could not be shown")
		return
	}
	s.mu.Lock()
	if s.over() {
		s.mu.Unlock()
		_ = lease.Close()
		return
	}
	s.lease, s.state, s.lastCall = lease, sessionActive, time.Now()
	s.until = time.Now().Add(time.Duration(minutes) * time.Minute)
	s.changed()
	s.mu.Unlock()
	v.watchSession(s, lease, vietnamese, meta.SessionDone)
}

func (v *visionRuntime) watchSession(s *taskSession, lease computer.ControlLease, vietnamese bool, connection <-chan struct{}) {
	ticker := time.NewTicker(500 * time.Millisecond)
	defer ticker.Stop()
	shown := ""
	for {
		s.mu.Lock()
		news, until, quiet := s.news, s.until, time.Since(s.lastCall)
		s.mu.Unlock()
		if title := s.badgeTitle(vietnamese); title != shown {
			if aware, ok := lease.(computer.TaskAwareLease); ok {
				_ = aware.UpdateTask(s.ctx, title)
			}
			shown = title
		}
		select {
		case <-s.ctx.Done():
			return
		case <-lease.Stopped():
			// The Stop on the badge means the same as in every other call.
			v.stopLocally()
			return
		case <-connection:
			connection = nil // it stays closed
			_ = s.pause("the connection to Dotway was interrupted")
			continue
		case <-news:
			continue
		case <-ticker.C:
		}
		switch {
		case v.computerUseBlocked():
			s.finish(sessionStopped, "Computer Use was turned off")
		case time.Now().After(until):
			s.finish(sessionStopped, "the time that was allowed is over")
		case quiet > sessionQuiet:
			s.finish(sessionStopped, "no player has called for 15 minutes")
		case v.backend.CheckCaptureSession(s.ctx) != nil:
			s.finish(sessionStopped, "the computer is locked or asks for a sign-in")
		}
	}
}

// stopLocally is what the Stop on a badge does.
func (v *visionRuntime) stopLocally() {
	if v.localStop != nil {
		v.localStop()
	}
	if v.taskContexts != nil {
		v.taskContexts.RetireAll("local_stop")
	}
	v.stopAllWatches()
	v.endSessions("the person pressed Stop")
	v.dropScreenPermission(context.Background())
}

func (s *taskSession) badgeTitle(vietnamese bool) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	name := s.seats[s.turn].name
	if vietnamese {
		if s.state == sessionPaused {
			return "Ván chơi tạm dừng"
		}
		return "Lượt của " + name
	}
	if s.state == sessionPaused {
		return "Game paused"
	}
	return name + " to move"
}

func (v *visionRuntime) waitAnswer(ctx context.Context, s *taskSession) error {
	limit := time.NewTimer(sessionWaitMost)
	defer limit.Stop()
	for {
		s.mu.Lock()
		state, news := s.state, s.news
		s.mu.Unlock()
		if state != sessionAsking {
			return nil
		}
		select {
		case <-news:
		case <-limit.C:
			return nil // the answer says that the question is still open
		case <-ctx.Done():
			return nil
		}
	}
}

func (v *visionRuntime) openSession(ctx context.Context, step map[string]any) (*taskSession, error) {
	id, _ := step["session"].(string)
	v.sessions.mu.Lock()
	s := v.sessions.now
	v.sessions.mu.Unlock()
	owner, _ := desktopScope(ctx)
	if s == nil || !strings.EqualFold(strings.TrimSpace(id), s.id) || s.owner != owner {
		return nil, sessionRefusal("NO_SUCH_SESSION", "there is no task session with this number on this computer")
	}
	return s, nil
}

// joinSession gives the second seat to another conversation, once.
func (v *visionRuntime) joinSession(ctx context.Context, step map[string]any) (*taskSession, int, error) {
	s, err := v.openSession(ctx, step)
	if err != nil {
		return nil, -1, err
	}
	me, err := sessionName(step, "me")
	if err != nil {
		return nil, -1, err
	}
	chat := shortMark(engine.ExecutionMetaFromContext(ctx).SessionID)
	s.mu.Lock()
	defer s.mu.Unlock()
	seat := &s.seats[1]
	switch {
	case s.over():
		return s, -1, sessionRefusal("SESSION_ENDED", "this session is over: %s", s.why)
	case seat.person || !strings.EqualFold(seat.name, me):
		return nil, -1, sessionRefusal("NOT_YOUR_SEAT", "the free seat of this session is not for %q", me)
	case seat.joined:
		return nil, -1, sessionRefusal("SEAT_TAKEN", "%s has joined already; use the key from that answer", seat.name)
	case chat != "" && chat == s.seats[0].chat:
		return nil, -1, sessionRefusal("SAME_CHAT", "one conversation cannot play both sides")
	}
	seat.joined, seat.chat, s.lastCall = true, chat, time.Now()
	s.changed()
	return s, 1, nil
}

func (v *visionRuntime) seatOf(ctx context.Context, step map[string]any) (*taskSession, int, error) {
	s, err := v.openSession(ctx, step)
	if err != nil {
		return nil, -1, err
	}
	key, _ := step["key"].(string)
	s.mu.Lock()
	defer s.mu.Unlock()
	for i, seat := range s.seats {
		if key != "" && key == seat.key && seat.joined && !seat.person {
			s.lastCall = time.Now()
			return s, i, nil
		}
	}
	return nil, -1, sessionRefusal("WRONG_KEY", "the key belongs to no player of this session; start and join return it")
}

func (s *taskSession) pause(why string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.state != sessionActive {
		return nil
	}
	s.state, s.why = sessionPaused, why
	s.changed()
	return nil
}

func (v *visionRuntime) resumeSession(ctx context.Context, s *taskSession) error {
	cells, _, err := v.lookAtBoard(ctx, s)
	if err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.state != sessionPaused {
		return nil
	}
	if s.game != nil {
		if wrong := wrongSquares(cells, &s.game.Position, s.flipped, s.split); len(wrong) > 0 {
			return sessionRefusal("BOARD_CHANGED", "the board does not show the position of the game any more (%s)", strings.Join(wrong, " "))
		}
	}
	s.look, s.state, s.why = cells, sessionActive, ""
	s.changed()
	return nil
}

func (v *visionRuntime) resignSession(s *taskSession, seat int) error {
	s.mu.Lock()
	name := s.seats[seat].name
	if s.game != nil && !s.over() {
		s.game.Resign(s.side(seat))
	}
	s.mu.Unlock()
	s.finish(sessionFinished, name+" gave up")
	return nil
}

// side of a seat. The lock is held.
func (s *taskSession) side(seat int) chess.Side {
	if seat == s.turn {
		return s.game.Turn
	}
	return s.game.Turn.Other()
}

// waitTurn comes back when it is the player's turn, when something else
// happened that it has to know, or when the time is up. It looks at the board
// now and then, so a move by hand is noticed too.
func (v *visionRuntime) waitTurn(ctx context.Context, s *taskSession, seat int, patience time.Duration) error {
	limit := time.NewTimer(patience)
	defer limit.Stop()
	ticker := time.NewTicker(sessionPoll)
	defer ticker.Stop()
	var last []cellLook
	for {
		s.mu.Lock()
		state, turn, news, joined := s.state, s.turn, s.news, s.seats[1].joined
		s.lastCall = time.Now()
		s.mu.Unlock()
		if state != sessionActive && state != sessionAsking || state == sessionActive && turn == seat && joined {
			return nil
		}
		select {
		case <-news:
			last = nil
			continue
		case <-limit.C:
			return nil
		case <-ctx.Done():
			return nil
		case <-ticker.C:
		}
		if state != sessionActive || !joined {
			continue
		}
		cells, _, err := v.lookAtBoard(ctx, s)
		if errors.Is(err, computer.ErrWindowChanging) {
			continue
		}
		if err != nil {
			return errors.Join(err, s.pause("the board is out of sight"))
		}
		// Two looks in a row have to agree, so a piece on its way is not a move.
		if last != nil && len(changedCells(last, cells)) == 0 {
			v.noticeChange(s, cells)
		}
		last = cells
	}
}

// noticeChange handles a board that changed without a move through this tool.
func (v *visionRuntime) noticeChange(s *taskSession, cells []cellLook) {
	if !v.takeDesktop(s.ctx) {
		return
	}
	defer v.leaveDesktop() // no move of a player is under way
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.state != sessionActive {
		return
	}
	if s.game == nil {
		if changed := changedCells(s.look, cells); len(changed) > 0 && s.seats[s.turn].person {
			s.record(s.turn, cellNames(changed, s.cols), cells)
		}
		return
	}
	if len(wrongSquares(cells, &s.game.Position, s.flipped, s.split)) == 0 {
		return
	}
	for _, m := range s.game.Legal() {
		after := s.game.After(m)
		if len(wrongSquares(cells, &after, s.flipped, s.split)) > 0 {
			continue
		}
		if !s.seats[s.turn].person {
			break // somebody moved for a player who is not at the board
		}
		if san, err := s.game.Play(m); err == nil {
			s.record(s.turn, san, cells)
		}
		return
	}
	s.state, s.why = sessionPaused, "somebody changed the board by hand"
	s.changed()
}

// record notes a finished move and gives the turn to the other player. The lock
// is held.
func (s *taskSession) record(seat int, move string, cells []cellLook) {
	s.moves = append(s.moves, sessionMove{By: s.seats[seat].name, Move: move, Chat: s.seats[seat].chat, At: time.Now().UTC()})
	s.look, s.turn = cells, 1-seat
	if s.game != nil {
		if result, reason := s.game.Result(); result != "" {
			go s.conclude(sessionFinished, result+", "+reason)()
		}
	}
	if len(s.moves) >= maxSessionMoves {
		go s.conclude(sessionStopped, "the session has reached its most moves")()
	}
	s.changed()
}

func cellNames(cells []int, cols int) string {
	names := make([]string, 0, len(cells))
	for _, c := range cells {
		names = append(names, fmt.Sprintf("%d,%d", c%cols+1, c/cols+1))
	}
	return strings.Join(names, " ")
}

// takeDesktop waits for the slot that all desktop work shares.
func (v *visionRuntime) takeDesktop(ctx context.Context) bool {
	select {
	case v.calls <- struct{}{}:
		return true
	case <-ctx.Done():
		return false
	}
}

func (v *visionRuntime) leaveDesktop() { <-v.calls }

// moveInSession makes one move on the screen and looks whether the program took
// it. The turn goes on only then.
func (v *visionRuntime) moveInSession(ctx context.Context, s *taskSession, seat int, step map[string]any, extra map[string]any) error {
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	defer context.AfterFunc(s.ctx, cancel)() // Stop ends a move under way
	if !v.takeDesktop(ctx) {
		return ctx.Err()
	}
	defer v.leaveDesktop()
	s.mu.Lock()
	state, why, turn, joined, name, player := s.state, s.why, s.turn, s.seats[1].joined, s.seats[1-seat].name, s.seats[seat].name
	s.mu.Unlock()
	switch {
	case state != sessionActive:
		return sessionRefusal("SESSION_"+strings.ToUpper(string(state)), "nothing was sent: %s", orElse(why, "the person has not answered the question on the screen yet"))
	case !joined:
		return sessionRefusal("OTHER_NOT_HERE", "nothing was sent: %s has not joined yet", name)
	case turn != seat:
		return sessionRefusal("NOT_YOUR_TURN", "nothing was sent: it is the turn of %s", name)
	}
	cells, move, err := s.cellsOfMove(step)
	if err != nil {
		return err
	}
	if err := v.keepLit(ctx); err != nil {
		return err
	}
	before, _, err := v.lookAtBoard(ctx, s)
	if err != nil {
		return err
	}
	if s.game != nil {
		if wrong := wrongSquares(before, &s.game.Position, s.flipped, s.split); len(wrong) > 0 {
			_ = s.pause("the board does not show the position of the game")
			return sessionRefusal("BOARD_CHANGED", "nothing was sent: the board does not show the position of the game (%s)", strings.Join(wrong, " "))
		}
	}
	v.showMode(s, computer.ControlControlling)
	defer v.showMode(s, computer.ControlObserving)
	for i, cell := range cells {
		if i > 0 {
			if err := sleepCtx(ctx, 160*time.Millisecond); err != nil {
				return err
			}
		}
		if err := v.clickCell(playerOf(ctx, player), s, cell); err != nil {
			extra["input_dispatched"] = i > 0
			return err
		}
	}
	extra["input_dispatched"] = true
	after, err := v.boardAfter(ctx, s, before, cells, move)
	if err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.state != sessionActive { // stopped while the piece was on its way
		return sessionRefusal("SESSION_"+strings.ToUpper(string(s.state)), "the move was sent, but the session ended: %s", s.why)
	}
	told := cellNames(cells, s.cols)
	if s.game != nil {
		if told, err = s.game.Play(move); err != nil {
			return err
		}
	}
	s.record(seat, told, after)
	extra["moved"] = told
	extra["verified"] = "the board on the screen shows the move"
	return nil
}

func orElse(s, other string) string {
	if s == "" {
		return other
	}
	return s
}

func (v *visionRuntime) showMode(s *taskSession, mode computer.ControlMode) {
	s.mu.Lock()
	lease := s.lease
	s.mu.Unlock()
	if badge, ok := lease.(computer.StandbyIndicator); ok {
		_ = badge.Present(s.ctx, mode)
	}
}

// cellsOfMove is what has to be clicked for the move.
func (s *taskSession) cellsOfMove(step map[string]any) ([]int, chess.Move, error) {
	if s.game != nil {
		text, _ := step["move"].(string)
		if _, given := step["cells"]; given || text == "" {
			return nil, chess.Move{}, errors.New("give the move, like e2e4, Nf3 or e7e8q")
		}
		m, err := s.game.Find(text)
		if err != nil {
			return nil, m, &sessionError{"ILLEGAL_MOVE", fmt.Errorf("nothing was sent: %w", err)}
		}
		return []int{boardCell(m.From, s.flipped), boardCell(m.To, s.flipped)}, m, nil
	}
	raw, _ := step["cells"].([]any)
	if _, given := step["move"]; given || len(raw) < 1 || len(raw) > 8 {
		return nil, chess.Move{}, errors.New("give 1-8 cells to click, like [[1, 1]] for the first column and row")
	}
	cells := make([]int, 0, len(raw))
	for _, item := range raw {
		p, err := parsePair(item, "each of the cells")
		if err != nil || p.X < 1 || p.Y < 1 || p.X > s.cols || p.Y > s.rows {
			return nil, chess.Move{}, errors.New("each cell is [column, row], counted from 1 at the top left")
		}
		cells = append(cells, (p.Y-1)*s.cols+p.X-1)
	}
	return cells, chess.Move{}, nil
}

func (v *visionRuntime) clickCell(ctx context.Context, s *taskSession, cell int) error {
	w, rect, err := v.place(ctx, s)
	if err != nil {
		return err
	}
	ctx = v.workIn(ctx, s)
	p := rect.Min.Add(image.Pt((2*(cell%s.cols)+1)*rect.Dx()/(2*s.cols), (2*(cell/s.cols)+1)*rect.Dy()/(2*s.rows)))
	if err := v.checkScopedPointer(ctx, w, p); err != nil {
		return err
	}
	return v.backend.Click(v.inputContext(ctx, w), p, "left", false)
}

var errMoveNotTaken = errors.New("the clicks were sent, but the board does not show the move; the program may have refused it, or it needs a window that can be seen. Look before anything else is tried")

// boardAfter waits until the program shows the move and stands still.
func (v *visionRuntime) boardAfter(ctx context.Context, s *taskSession, before []cellLook, cells []int, move chess.Move) ([]cellLook, error) {
	var expected chess.Position
	if s.game != nil {
		expected = s.game.After(move)
	}
	var last []cellLook
	wrong := []string(nil)
	for deadline := time.Now().Add(moveSeen); time.Now().Before(deadline); {
		if err := sleepCtx(ctx, 150*time.Millisecond); err != nil {
			return nil, err
		}
		now, _, err := v.lookAtBoard(ctx, s)
		if errors.Is(err, computer.ErrWindowChanging) {
			continue
		}
		if err != nil {
			return nil, err
		}
		still := last != nil && len(changedCells(last, now)) == 0
		last = now
		if !still {
			continue
		}
		if s.game == nil {
			if len(changedCells(before, now)) > 0 {
				return now, nil
			}
			continue
		}
		if wrong = wrongSquares(now, &expected, s.flipped, s.split); len(wrong) == 0 {
			return now, nil
		}
	}
	if len(wrong) > 0 {
		return nil, &sessionError{"MOVE_NOT_SHOWN", fmt.Errorf("%w (%s)", errMoveNotTaken, strings.Join(wrong[:min(len(wrong), 12)], " "))}
	}
	return nil, &sessionError{"MOVE_NOT_SHOWN", errMoveNotTaken}
}

func fingerprintText(s string) string {
	return computer.ScopeIdentity("chat", s)
}
