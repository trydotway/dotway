package tools

import (
	"context"
	"image"
	"image/color"
	"image/draw"
	"strings"
	"sync"
	"testing"
	"time"

	"dotway.dev/agent/internal/chess"
	"dotway.dev/agent/internal/computer"
	"dotway.dev/agent/internal/engine"
)

// chessProgram is a program for two players at one board, like the test page:
// click a piece, click a square. It refuses what is against the rules.
type chessProgram struct {
	computer.Backend
	mu       sync.Mutex
	game     *chess.Game
	picked   int
	window   computer.Window
	answer   func() (bool, error)
	asked    string
	stop     chan struct{}
	titles   []string
	closed   int
	frozen   bool // takes clicks and shows nothing, like a covered browser
	fronts   int  // calls that did not name the work window
	begunFor string
}

const chessCell = 40

func newChessProgram() (*visionRuntime, *chessProgram) {
	p := &chessProgram{game: chess.NewGame(chess.Start()), picked: -1, stop: make(chan struct{}),
		answer: func() (bool, error) { return true, nil }}
	p.window = shellWindow("msedge.exe", "Chess for two", "e")
	p.window.Bounds = computer.Bounds{X: -900, Y: 40, Width: 420, Height: 420}
	v := &visionRuntime{backend: p, indicator: p, scopes: &fakeGrants{granted: map[string]bool{p.window.ScopeID: true}},
		calls: make(chan struct{}, 1), watches: map[desktopActor]*desktopWatch{}, blocked: func() bool { return false }}
	v.localStop = func() {}
	return v, p
}

func (p *chessProgram) CheckCaptureSession(context.Context) error { return nil }
func (p *chessProgram) Displays(context.Context) ([]computer.Display, error) {
	return []computer.Display{{ID: "left", Bounds: computer.Bounds{X: -1000, Width: 1000, Height: 800}}, {ID: "main", Primary: true, Bounds: computer.Bounds{Width: 1600, Height: 900}}}, nil
}
func (p *chessProgram) ActiveWindow(ctx context.Context) (computer.Window, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if computer.WorkWindow(ctx) != p.window.WindowID {
		p.fronts++
		return shellWindow("winword.exe", "A letter", "f"), nil
	}
	return p.window, nil
}
func (p *chessProgram) FindWindow(_ context.Context, target computer.AppTarget, title string) (computer.Window, error) {
	if target.WindowID != "" && target.WindowID != p.window.WindowID || !strings.Contains(p.window.Title, title) {
		return computer.Window{}, computer.ErrAppNotFound
	}
	return p.window, nil
}
func (p *chessProgram) WindowAt(ctx context.Context, _ image.Point) (computer.Window, error) {
	return p.ActiveWindow(ctx)
}
func (p *chessProgram) AskPerson(_ context.Context, _, text string) (bool, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.asked = text
	return p.answer()
}
func (p *chessProgram) BeginControl(ctx context.Context, r computer.ControlIndicatorRequest) (computer.ControlLease, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.begunFor, p.titles = computer.WorkWindow(ctx), append(p.titles, r.TaskTitle)
	return p, nil
}
func (p *chessProgram) Stopped() <-chan struct{} { return p.stop }
func (p *chessProgram) Close() error {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.closed++
	return nil
}

func (p *chessProgram) board() image.Rectangle {
	return image.Rect(0, 0, 8*chessCell, 8*chessCell).Add(image.Pt(p.window.X+50, p.window.Y+70))
}

func (p *chessProgram) CaptureScoped(ctx context.Context, rect image.Rectangle, allow func(computer.Window) bool) (image.Image, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	img := image.NewRGBA(image.Rect(0, 0, rect.Dx(), rect.Dy()))
	if computer.WorkWindow(ctx) != p.window.WindowID || !allow(p.window) {
		return img, nil
	}
	board := p.board().Sub(rect.Min)
	for s, piece := range p.game.Board {
		cell := boardCell(chess.Square(s), false)
		r := image.Rect(0, 0, chessCell, chessCell).Add(board.Min).Add(image.Pt(cell%8*chessCell, cell/8*chessCell))
		ground := color.RGBA{240, 217, 181, 255}
		if (cell%8+cell/8)%2 == 1 {
			ground = color.RGBA{181, 136, 99, 255}
		}
		if p.picked == s {
			ground = color.RGBA{130, 151, 105, 255}
		}
		draw.Draw(img, r, image.NewUniform(ground), image.Point{}, draw.Src)
		if piece != 0 {
			ink := color.RGBA{250, 250, 250, 255}
			if chess.SideOf(piece) == chess.Black {
				ink = color.RGBA{30, 30, 30, 255}
			}
			draw.Draw(img, r.Inset(chessCell*3/10), image.NewUniform(ink), image.Point{}, draw.Src)
		}
	}
	return img, nil
}

func (p *chessProgram) Click(ctx context.Context, at image.Point, _ string, _ bool) error {
	if computer.WorkWindow(ctx) != p.window.WindowID {
		panic("a click that is not for the work window")
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.frozen {
		return nil
	}
	q := at.Sub(p.board().Min)
	s := (7-q.Y/chessCell)*8 + q.X/chessCell
	if p.picked < 0 {
		p.picked = s
		return nil
	}
	name := chess.Square(p.picked).String() + chess.Square(s).String()
	p.picked = -1
	if m, err := p.game.Find(name); err == nil {
		_, _ = p.game.Play(m)
	}
	return nil
}

func (p *chessProgram) set(change func()) {
	p.mu.Lock()
	defer p.mu.Unlock()
	change()
}

func (p *chessProgram) byHand(t *testing.T, move string) {
	t.Helper()
	p.mu.Lock()
	defer p.mu.Unlock()
	m, err := p.game.Find(move)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = p.game.Play(m)
}

type player struct {
	t   *testing.T
	v   *visionRuntime
	ctx context.Context
	id  string
	key string
}

func newPlayer(t *testing.T, v *visionRuntime, chat string) *player {
	return &player{t: t, v: v, ctx: engine.WithExecutionMeta(t.Context(), engine.ExecutionMeta{Actor: "owner", DeviceID: "pc", SessionID: chat, ComputerUse: true})}
}

func (p *player) do(op string, more ...any) map[string]any {
	p.t.Helper()
	step := map[string]any{"type": "session", "op": op}
	if op != "start" {
		step["session"] = p.id
		if op != "join" {
			step["key"] = p.key
		}
	}
	for i := 0; i+1 < len(more); i += 2 {
		step[more[i].(string)] = more[i+1]
	}
	result, err := p.v.desktopSession(p.ctx, step)
	if err != nil {
		p.t.Fatalf("%s: %v", op, err)
	}
	state := result.(map[string]any)["structuredContent"].(map[string]any)
	if session, ok := state["session"].(map[string]any); ok {
		p.id = session["id"].(string)
		if key, ok := session["key"].(string); ok {
			p.key = key
		}
	}
	return state
}

func (p *player) start(more ...any) map[string]any {
	region := map[string]any{"x": -850, "y": 110, "width": 320, "height": 320}
	return p.do("start", append([]any{"title", "Chess", "region", region, "rules", "chess", "me", "Claude", "other", "Dot"}, more...)...)
}

func sessionOf(state map[string]any) map[string]any { return state["session"].(map[string]any) }

func TestTwoChatsPlayOneGameOfChess(t *testing.T) {
	v, program := newChessProgram()
	claude, dot := newPlayer(t, v, "chat-a"), newPlayer(t, v, "chat-b")
	state := claude.start()
	if sessionOf(state)["state"] != "active" || !strings.Contains(program.asked, "Claude") || !strings.Contains(program.asked, "Dot") || !strings.Contains(program.asked, "320 × 320") {
		t.Fatalf("%v, asked %q", state, program.asked)
	}
	if program.begunFor != program.window.WindowID {
		t.Fatal("the badge does not stand for the game window")
	}
	if state = claude.do("move", "move", "f2f3"); state["code"] != "OTHER_NOT_HERE" {
		t.Fatalf("moved before the other player was there: %v", state)
	}
	dot.id = claude.id
	if state = claude.do("join", "me", "Dot"); state["code"] != "SAME_CHAT" {
		t.Fatalf("one chat took both seats: %v", state)
	}
	if state = dot.do("join", "me", "Eve"); state["code"] != "NOT_YOUR_SEAT" {
		t.Fatal(state)
	}
	state = dot.do("join", "me", "Dot")
	if sessionOf(state)["your_turn"] != false || dot.key == "" || dot.key == claude.key {
		t.Fatal(state)
	}
	if state = dot.do("join", "me", "Dot"); state["code"] != "SEAT_TAKEN" {
		t.Fatal(state)
	}

	// Nobody moves for the other side, and nothing illegal reaches the board.
	if state = dot.do("move", "move", "e7e5"); state["code"] != "NOT_YOUR_TURN" {
		t.Fatal(state)
	}
	if state = claude.do("move", "move", "e2e5"); state["code"] != "ILLEGAL_MOVE" || state["receipts"].([]any)[0].(map[string]any)["input_dispatched"] != false {
		t.Fatal(state)
	}
	stranger := newPlayer(t, v, "chat-c")
	stranger.id, stranger.key = claude.id, "000000000000"
	if state = stranger.do("status"); state["code"] != "WRONG_KEY" || state["session"] != nil {
		t.Fatal(state)
	}

	// Dot waits while Claude moves: the wait must not block the move, and it
	// comes back by itself.
	waited := make(chan map[string]any, 1)
	go func() { waited <- dot.do("wait") }()
	time.Sleep(50 * time.Millisecond)
	if state = claude.do("move", "move", "f3"); state["status"] != "ready" || state["moved"] != "f3" {
		t.Fatal(state)
	}
	select {
	case state = <-waited:
	case <-time.After(3 * time.Second):
		t.Fatal("the other player was not told")
	}
	if s := sessionOf(state); s["your_turn"] != true || s["last_move"].(sessionMove).Move != "f3" || !strings.Contains(s["legal_moves"].(string), "e7e5") {
		t.Fatal(state)
	}
	dot.do("move", "move", "e5")
	claude.do("move", "move", "g4")
	state = dot.do("move", "move", "Qh4#")
	if state["moved"] != "Qh4#" {
		t.Fatal(state)
	}
	state = claude.do("wait")
	if s := sessionOf(state); s["state"] != "finished" || !strings.Contains(s["why"].(string), "0-1, checkmate") || s["game"] != "1. f3 e5 2. g4 Qh4# 0-1" {
		t.Fatal(state)
	}
	log := sessionOf(claude.do("status"))["log"].([]sessionMove)
	if len(log) != 4 || log[0].By != "Claude" || log[1].By != "Dot" || log[0].Chat == log[1].Chat || log[0].Chat != log[2].Chat {
		t.Fatalf("%+v", log)
	}
	time.Sleep(50 * time.Millisecond)
	program.mu.Lock()
	closed, fronts := program.closed, program.fronts
	program.mu.Unlock()
	if closed != 1 {
		t.Fatalf("the badge was closed %d times", closed)
	}
	if fronts != 0 {
		t.Fatal("the window in front was looked at")
	}
	if state = claude.do("move", "move", "e4"); state["code"] != "SESSION_FINISHED" {
		t.Fatal(state)
	}
}

func TestTaskSessionNeedsThePersonAndEndsWithStop(t *testing.T) {
	v, program := newChessProgram()
	program.answer = func() (bool, error) { return false, nil }
	claude, dot := newPlayer(t, v, "chat-a"), newPlayer(t, v, "chat-b")
	if s := sessionOf(claude.start()); s["state"] != "stopped" || !strings.Contains(s["why"].(string), "said no") || program.begunFor != "" {
		t.Fatal(s)
	}

	program.answer = func() (bool, error) { return true, nil }
	claude.start()
	dot.id = claude.id
	dot.do("join", "me", "Dot")
	if state := newPlayer(t, v, "chat-c").start(); state["code"] != "SESSION_EXISTS" {
		t.Fatal(state)
	}
	waited := make(chan map[string]any, 1)
	go func() { waited <- dot.do("wait") }()
	time.Sleep(30 * time.Millisecond)
	close(program.stop)
	if s := sessionOf(<-waited); s["state"] != "stopped" || !strings.Contains(s["why"].(string), "Stop") {
		t.Fatal(s)
	}
	if state := claude.do("move", "move", "e4"); state["code"] != "SESSION_STOPPED" || program.game.FEN() != chess.NewGame(chess.Start()).FEN() {
		t.Fatal(state)
	}
}

func TestTaskSessionNoticesTheBoard(t *testing.T) {
	v, program := newChessProgram()
	claude, dot := newPlayer(t, v, "chat-a"), newPlayer(t, v, "chat-b")
	claude.start()
	dot.id = claude.id
	dot.do("join", "me", "Dot")

	// A program that shows nothing: the turn stays where it is.
	program.set(func() { program.frozen = true })
	if state := claude.do("move", "move", "e4"); state["code"] != "MOVE_NOT_SHOWN" || sessionOf(state)["turn"] != "Claude" || state["receipts"].([]any)[0].(map[string]any)["phase"] != phaseUnknown {
		t.Fatal(state)
	}
	program.set(func() { program.frozen = false })

	// Somebody moves for Claude, who is a chat: the game stops and says so.
	program.byHand(t, "a2a4")
	if s := sessionOf(dot.do("wait", "timeout_ms", 6000)); s["state"] != "paused" || !strings.Contains(s["why"].(string), "by hand") {
		t.Fatal(s)
	}
	if state := claude.do("move", "move", "e4"); state["code"] != "SESSION_PAUSED" {
		t.Fatal(state)
	}
	if state := claude.do("resume"); state["code"] != "BOARD_CHANGED" {
		t.Fatal(state)
	}
	claude.do("stop")

	// Against a person the move by hand is what the player waits for.
	program.set(func() { program.game = chess.NewGame(chess.Start()) })
	claude.start("other", "Minh", "other_is_person", true, "first", "other")
	program.byHand(t, "e2e4")
	s := sessionOf(claude.do("wait", "timeout_ms", 6000))
	if s["your_turn"] != true || s["your_side"] != "black" || s["last_move"].(sessionMove).Move != "e4" {
		t.Fatal(s)
	}

	// The window may move to another display, but not change its size.
	program.set(func() { program.window.X = 200 })
	if state := claude.do("move", "move", "e5"); state["status"] != "ready" {
		t.Fatal(state)
	}
	program.set(func() { program.window.Width += 40 })
	program.byHand(t, "Nf3")
	if state := claude.do("wait", "timeout_ms", 3000); state["code"] != "WINDOW_CHANGED" || sessionOf(state)["state"] != "paused" {
		t.Fatal(state)
	}
}
