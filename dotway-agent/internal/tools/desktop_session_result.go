package tools

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"dotway.dev/agent/internal/chess"
	"dotway.dev/agent/internal/computer"
)

const sessionPictureEdge = 480

// sessionResult answers every session step in the same way: what the state is,
// whose turn it is and what to do next.
func (v *visionRuntime) sessionResult(ctx context.Context, s *taskSession, seat int, op string, extra map[string]any, failure error, started time.Time) (any, error) {
	receipt := map[string]any{"index": 1, "type": "session", "op": op, "phase": phaseCompleted,
		"input_dispatched": extra["input_dispatched"] == true, "effect_dispatched": extra["input_dispatched"] == true,
		"duration_ms": float64(time.Since(started).Microseconds()) / 1000}
	state := map[string]any{"status": "ready", "contract": 2, "completed": 1, "state_epoch": v.epoch, "receipts": []any{receipt}}
	for _, key := range []string{"moved", "verified"} {
		if value, given := extra[key]; given {
			state[key] = value
		}
	}
	if failure != nil {
		code := desktopScopeCode(failure, "SESSION_FAILED")
		var refusal *sessionError
		if errors.As(failure, &refusal) {
			code = refusal.code
		} else if errors.Is(failure, computer.ErrAppNotFound) {
			code = "APP_NOT_FOUND"
		}
		receipt["phase"], receipt["code"] = phaseBlocked, code
		if extra["input_dispatched"] == true {
			receipt["phase"] = phaseUnknown
		}
		state["status"], state["code"], state["completed"], state["message"] = "blocked", code, 0, failure.Error()
	}
	content := []any{}
	if s != nil {
		described, showBoard := s.describe(seat, op, failure)
		state["session"] = described
		if showBoard {
			if picture, mime, err := v.boardPicture(ctx, s); err == nil {
				content = append(content, map[string]any{"type": "image", "data": picture, "mimeType": mime})
			}
		}
	}
	raw, err := json.Marshal(state)
	if err != nil {
		return nil, err
	}
	text := string(raw)
	if failure != nil {
		text = state["code"].(string) + ": " + failure.Error() + "\n" + text
	}
	out := map[string]any{"content": append(content, map[string]any{"type": "text", "text": text}), "structuredContent": state}
	if failure != nil {
		out["isError"] = true
	}
	return out, nil
}

// describe says what a player needs to know. The other key never appears.
func (s *taskSession) describe(seat int, op string, failure error) (state map[string]any, showBoard bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	state = map[string]any{"id": s.id, "state": string(s.state), "moves_made": len(s.moves)}
	if s.why != "" {
		state["why"] = s.why
	}
	if seat < 0 {
		return state, false
	}
	me, other := s.seats[seat], s.seats[1-seat]
	yours := s.state == sessionActive && s.turn == seat && s.seats[1].joined
	state["you"], state["other"], state["your_turn"], state["turn"] = me.name, other.name, yours, s.seats[s.turn].name
	state["ends_at"] = s.until.UTC().Format(time.RFC3339)
	if op == "start" || op == "join" {
		state["key"] = me.key
	}
	if n := len(s.moves); n > 0 {
		state["last_move"] = s.moves[n-1]
	}
	if s.game != nil {
		state["your_side"] = s.side(seat).String()
		state["fen"], state["board"] = s.game.FEN(), boardText(&s.game.Position)
		state["game"] = s.game.PGN()
		if s.game.InCheck() {
			state["check"] = true
		}
		if yours {
			legal := make([]string, 0, 40)
			for _, m := range s.game.Legal() {
				legal = append(legal, m.String())
			}
			state["legal_moves"] = strings.Join(legal, " ")
		}
	}
	if op == "status" || s.over() {
		state["log"] = append([]sessionMove(nil), s.moves...)
	}
	switch {
	case s.state == sessionAsking:
		state["next"] = "A question with Yes and No is on the screen of the computer. Only the person there can answer it. Call wait."
	case s.over():
		state["next"] = "The session is over. Nothing more is looked at or clicked."
	case s.state == sessionPaused:
		state["next"] = "Paused: nothing is sent. Go on with resume when the reason is gone, or stop."
	case !s.seats[1].joined:
		state["next"] = "Waiting for " + s.seats[1].name + " to join with this session number: " + s.id + ". Then call wait."
	case yours:
		state["next"] = "It is your turn: choose one move and send it with op move. Do not move for the other player."
	default:
		state["next"] = "It is the turn of " + other.name + ". Call wait again; it comes back as soon as the move is on the board, or after its time without one. Dotway cannot wake this chat later."
	}
	return state, s.state != sessionAsking && !s.over() && (op == "start" || op == "join" || op == "wait" && yours || failure != nil)
}

// boardText draws the position with Black at the top, like a diagram.
func boardText(p *chess.Position) string {
	var b strings.Builder
	for rank := 7; rank >= 0; rank-- {
		b.WriteByte('1' + byte(rank))
		for file := range 8 {
			c := p.Board[rank*8+file]
			if c == 0 {
				c = '.'
			}
			b.WriteByte(' ')
			b.WriteByte(c)
		}
		b.WriteByte('\n')
	}
	b.WriteString("  a b c d e f g h")
	return b.String()
}

func (v *visionRuntime) boardPicture(ctx context.Context, s *taskSession) (data, mime string, err error) {
	_, pixels, err := v.lookAtBoard(ctx, s)
	if err != nil {
		return "", "", err
	}
	w, h := targetSize(pixels.Rect.Dx(), pixels.Rect.Dy(), sessionPictureEdge)
	small := toRGBA(resizeArea(pixels, w, h))
	raw, mime, err := encodeDesktopImage(small, "jpeg", 80)
	return base64.StdEncoding.EncodeToString(raw), mime, err
}
