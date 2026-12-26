// Package chess knows the rules of chess, so that a task session can check that
// a move is legal, whose turn it is and what the board has to look like after
// it (Spec 014, FR-014-033). It does not play: it never chooses a move.
package chess

import (
	"errors"
	"fmt"
	"strconv"
	"strings"
)

// Side is White or Black.
type Side int8

const (
	White Side = iota
	Black
)

func (s Side) Other() Side { return s ^ 1 }

func (s Side) String() string {
	if s == White {
		return "white"
	}
	return "black"
}

// Square counts from a1 = 0 along the rank to h8 = 63.
type Square int8

const none Square = -1

func (s Square) file() int { return int(s) & 7 }
func (s Square) rank() int { return int(s) >> 3 }

func (s Square) String() string {
	return string([]byte{'a' + byte(s.file()), '1' + byte(s.rank())})
}

// ParseSquare reads a name like e4.
func ParseSquare(name string) (Square, bool) {
	if len(name) != 2 || name[0] < 'a' || name[0] > 'h' || name[1] < '1' || name[1] > '8' {
		return none, false
	}
	return Square(int(name[1]-'1')*8 + int(name[0]-'a')), true
}

// Move is one move. Promote is 0 or one of q, r, b and n.
type Move struct {
	From, To Square
	Promote  byte
}

func (m Move) String() string {
	s := m.From.String() + m.To.String()
	if m.Promote != 0 {
		s += string(m.Promote)
	}
	return s
}

// Position has a piece letter per square like FEN, capital for White, or 0.
type Position struct {
	Board    [64]byte
	Turn     Side
	castle   [4]bool // K Q k q
	passant  Square
	halfmove int
	Number   int
}

const startFEN = "rnbqkbnr/pppppppp/8/8/8/8/PPPPPPPP/RNBQKBNR w KQkq - 0 1"

// Start is the position a game begins with.
func Start() Position {
	p, _ := ParseFEN(startFEN)
	return p
}

// ParseFEN reads a position.
func ParseFEN(fen string) (Position, error) {
	p := Position{passant: none, Number: 1}
	bad := errors.New("this is not a position in FEN")
	fields := strings.Fields(fen)
	if len(fields) < 4 {
		return p, bad
	}
	ranks := strings.Split(fields[0], "/")
	if len(ranks) != 8 {
		return p, bad
	}
	for i, row := range ranks {
		file := 0
		for _, c := range []byte(row) {
			switch {
			case c >= '1' && c <= '8':
				file += int(c - '0')
			case strings.IndexByte("pnbrqkPNBRQK", c) >= 0 && file < 8:
				p.Board[(7-i)*8+file] = c
				file++
			default:
				return p, bad
			}
		}
		if file != 8 {
			return p, bad
		}
	}
	for _, king := range []byte("Kk") {
		if strings.Count(fields[0], string(king)) != 1 {
			return p, bad
		}
	}
	switch fields[1] {
	case "w":
	case "b":
		p.Turn = Black
	default:
		return p, bad
	}
	for i, c := range []byte("KQkq") {
		p.castle[i] = strings.IndexByte(fields[2], c) >= 0
	}
	if square, ok := ParseSquare(fields[3]); ok {
		p.passant = square
	} else if fields[3] != "-" {
		return p, bad
	}
	if len(fields) > 5 {
		var err1, err2 error
		p.halfmove, err1 = strconv.Atoi(fields[4])
		p.Number, err2 = strconv.Atoi(fields[5])
		if err1 != nil || err2 != nil {
			return p, bad
		}
	}
	return p, nil
}

// FEN writes the position.
func (p *Position) FEN() string {
	return p.key() + fmt.Sprintf(" %d %d", p.halfmove, p.Number)
}

// key is what has to repeat for a draw by repetition.
func (p *Position) key() string {
	var b strings.Builder
	for rank := 7; rank >= 0; rank-- {
		empty := 0
		for file := range 8 {
			c := p.Board[rank*8+file]
			if c == 0 {
				empty++
				continue
			}
			if empty > 0 {
				b.WriteByte('0' + byte(empty))
				empty = 0
			}
			b.WriteByte(c)
		}
		if empty > 0 {
			b.WriteByte('0' + byte(empty))
		}
		if rank > 0 {
			b.WriteByte('/')
		}
	}
	b.WriteString(map[Side]string{White: " w ", Black: " b "}[p.Turn])
	rights := ""
	for i, c := range "KQkq" {
		if p.castle[i] {
			rights += string(c)
		}
	}
	if rights == "" {
		rights = "-"
	}
	b.WriteString(rights)
	if p.passant == none || !p.canTakePassant() {
		b.WriteString(" -")
	} else {
		b.WriteString(" " + p.passant.String())
	}
	return b.String()
}

func (p *Position) canTakePassant() bool {
	for _, m := range p.Legal() {
		if m.To == p.passant && lower(p.Board[m.From]) == 'p' {
			return true
		}
	}
	return false
}

func lower(c byte) byte { return c | 0x20 }

// SideOf tells whose piece the letter is. The letter must not be 0.
func SideOf(c byte) Side {
	if c >= 'a' {
		return Black
	}
	return White
}

func (p *Position) own(s Square) bool { return p.Board[s] != 0 && SideOf(p.Board[s]) == p.Turn }

var (
	straight = [][2]int{{1, 0}, {-1, 0}, {0, 1}, {0, -1}}
	diagonal = [][2]int{{1, 1}, {1, -1}, {-1, 1}, {-1, -1}}
	around   = append(append([][2]int{}, straight...), diagonal...)
	jumps    = [][2]int{{1, 2}, {2, 1}, {-1, 2}, {-2, 1}, {1, -2}, {2, -1}, {-1, -2}, {-2, -1}}
)

func (s Square) step(d [2]int, n int) (Square, bool) {
	file, rank := s.file()+d[0]*n, s.rank()+d[1]*n
	return Square(rank*8 + file), file >= 0 && file < 8 && rank >= 0 && rank < 8
}

// attacked tells whether a piece of by could take on s.
func (p *Position) attacked(s Square, by Side) bool {
	is := func(at Square, kinds string) bool {
		c := p.Board[at]
		return c != 0 && SideOf(c) == by && strings.IndexByte(kinds, lower(c)) >= 0
	}
	for _, d := range jumps {
		if at, ok := s.step(d, 1); ok && is(at, "n") {
			return true
		}
	}
	for i, d := range around {
		slider := "rq"
		if i >= len(straight) {
			slider = "bq"
		}
		for n := 1; ; n++ {
			at, ok := s.step(d, n)
			if !ok {
				break
			}
			if n == 1 && is(at, "k") || is(at, slider) {
				return true
			}
			if p.Board[at] != 0 {
				break
			}
		}
	}
	from := -1 // a white pawn attacks upwards, so it stands below
	if by == Black {
		from = 1
	}
	for _, side := range []int{-1, 1} {
		if at, ok := s.step([2]int{side, from}, 1); ok && is(at, "p") {
			return true
		}
	}
	return false
}

func (p *Position) king(side Side) Square {
	want := byte('K')
	if side == Black {
		want = 'k'
	}
	for s, c := range p.Board {
		if c == want {
			return Square(s)
		}
	}
	return none
}

// InCheck tells whether the side to move has to answer a check.
func (p *Position) InCheck() bool { return p.attacked(p.king(p.Turn), p.Turn.Other()) }

// Legal lists every legal move.
func (p *Position) Legal() []Move {
	var moves []Move
	add := func(m Move) {
		after := p.after(m)
		if !after.attacked(after.king(p.Turn), p.Turn.Other()) {
			moves = append(moves, m)
		}
	}
	for i := range p.Board {
		from := Square(i)
		if !p.own(from) {
			continue
		}
		switch kind := lower(p.Board[from]); kind {
		case 'p':
			p.pawnMoves(from, add)
		case 'n', 'k':
			ways := jumps
			if kind == 'k' {
				ways = around
			}
			for _, d := range ways {
				if to, ok := from.step(d, 1); ok && !p.own(to) {
					add(Move{From: from, To: to})
				}
			}
			if kind == 'k' {
				p.castling(from, add)
			}
		default:
			ways := map[byte][][2]int{'r': straight, 'b': diagonal, 'q': around}[kind]
			for _, d := range ways {
				for n := 1; ; n++ {
					to, ok := from.step(d, n)
					if !ok || p.own(to) {
						break
					}
					add(Move{From: from, To: to})
					if p.Board[to] != 0 {
						break
					}
				}
			}
		}
	}
	return moves
}

func (p *Position) pawnMoves(from Square, add func(Move)) {
	up, home := 1, 1
	if p.Turn == Black {
		up, home = -1, 6
	}
	push := func(to Square) {
		if to.rank() != 0 && to.rank() != 7 {
			add(Move{From: from, To: to})
			return
		}
		for _, piece := range []byte("qrbn") {
			add(Move{From: from, To: to, Promote: piece})
		}
	}
	if to, ok := from.step([2]int{0, up}, 1); ok && p.Board[to] == 0 {
		push(to)
		if two, ok := from.step([2]int{0, up}, 2); ok && from.rank() == home && p.Board[two] == 0 {
			push(two)
		}
	}
	for _, side := range []int{-1, 1} {
		if to, ok := from.step([2]int{side, up}, 1); ok && (p.Board[to] != 0 && !p.own(to) || to == p.passant) {
			push(to)
		}
	}
}

func (p *Position) castling(from Square, add func(Move)) {
	enemy, base := p.Turn.Other(), 0
	rook := byte('R')
	if p.Turn == Black {
		base, rook = 2, 'r'
	}
	if from.file() != 4 || p.attacked(from, enemy) {
		return
	}
	free := func(squares ...Square) bool {
		for _, s := range squares {
			if p.Board[s] != 0 {
				return false
			}
		}
		return true
	}
	if p.castle[base] && p.Board[from+3] == rook && free(from+1, from+2) && !p.attacked(from+1, enemy) {
		add(Move{From: from, To: from + 2})
	}
	if p.castle[base+1] && p.Board[from-4] == rook && free(from-1, from-2, from-3) && !p.attacked(from-1, enemy) {
		add(Move{From: from, To: from - 2})
	}
}

// after makes a move without asking whether it is legal.
func (p *Position) after(m Move) Position {
	next := *p
	piece := p.Board[m.From]
	next.halfmove++
	if lower(piece) == 'p' || p.Board[m.To] != 0 {
		next.halfmove = 0
	}
	next.passant = none
	switch lower(piece) {
	case 'p':
		if m.To == p.passant {
			next.Board[Square(m.From.rank()*8+m.To.file())] = 0
		}
		if far := int(m.To) - int(m.From); far == 16 || far == -16 {
			next.passant = (m.From + m.To) / 2
		}
	case 'k':
		if far := m.To.file() - m.From.file(); far == 2 {
			next.Board[m.From+1], next.Board[m.From+3] = p.Board[m.From+3], 0
		} else if far == -2 {
			next.Board[m.From-1], next.Board[m.From-4] = p.Board[m.From-4], 0
		}
	}
	next.Board[m.To], next.Board[m.From] = piece, 0
	if m.Promote != 0 {
		next.Board[m.To] = m.Promote
		if p.Turn == White {
			next.Board[m.To] -= 0x20
		}
	}
	for i, corner := range []struct{ king, rook Square }{{4, 7}, {4, 0}, {60, 63}, {60, 56}} {
		for _, s := range []Square{m.From, m.To} {
			if s == corner.king || s == corner.rook {
				next.castle[i] = false
			}
		}
	}
	if p.Turn == Black {
		next.Number++
	}
	next.Turn = p.Turn.Other()
	return next
}

// SAN writes a legal move the way people do, like Nf3 or exd8=Q+.
func (p *Position) SAN(m Move) string {
	piece := lower(p.Board[m.From])
	takes := p.Board[m.To] != 0 || piece == 'p' && m.To == p.passant
	var s string
	switch {
	case piece == 'k' && m.To.file()-m.From.file() == 2:
		s = "O-O"
	case piece == 'k' && m.From.file()-m.To.file() == 2:
		s = "O-O-O"
	case piece == 'p':
		if takes {
			s = m.From.String()[:1] + "x"
		}
		s += m.To.String()
		if m.Promote != 0 {
			s += "=" + strings.ToUpper(string(m.Promote))
		}
	default:
		s = strings.ToUpper(string(piece))
		file, rank, twin := false, false, false
		for _, other := range p.Legal() {
			if other.To == m.To && other.From != m.From && p.Board[other.From] == p.Board[m.From] {
				twin = true
				file = file || other.From.file() == m.From.file()
				rank = rank || other.From.rank() == m.From.rank()
			}
		}
		name := m.From.String()
		switch {
		case twin && !file:
			s += name[:1]
		case twin && !rank:
			s += name[1:]
		case twin:
			s += name
		}
		if takes {
			s += "x"
		}
		s += m.To.String()
	}
	next := p.after(m)
	if next.InCheck() {
		if len(next.Legal()) == 0 {
			return s + "#"
		}
		return s + "+"
	}
	return s
}

// Game is a position with its past.
type Game struct {
	Position
	Moves   []string // as SAN
	started string
	seen    map[string]int
	result  string
	reason  string
}

// NewGame begins with the given position.
func NewGame(p Position) *Game {
	g := &Game{Position: p, started: p.FEN(), seen: map[string]int{}}
	g.seen[p.key()]++
	g.judge()
	return g
}

// Find reads a move as e2e4, e7e8q, e2-e4 or in the usual notation. It fails
// for everything that is not legal now.
func (p *Position) Find(text string) (Move, error) {
	want := strings.NewReplacer("-", "", "x", "", "=", "", "+", "", "#", "", " ", "", "!", "", "?", "", "0", "O").Replace(strings.TrimSpace(text))
	legal := p.Legal()
	for _, m := range legal {
		plain := strings.NewReplacer("-", "", "x", "", "=", "", "+", "", "#", "").Replace(p.SAN(m))
		if strings.EqualFold(m.String(), want) || plain == want {
			return m, nil
		}
	}
	// A pawn becomes a queen unless the caller says something else.
	for _, m := range legal {
		if m.Promote == 'q' && strings.EqualFold(m.String()[:4], want) {
			return m, nil
		}
	}
	return Move{}, fmt.Errorf("%q is not a legal move for %s here", text, p.Turn)
}

// After is the position after a legal move.
func (p *Position) After(m Move) Position { return p.after(m) }

// Play makes a legal move.
func (g *Game) Play(m Move) (string, error) {
	if g.result != "" {
		return "", errors.New("the game is over: " + g.reason)
	}
	legal := false
	for _, other := range g.Legal() {
		legal = legal || other == m
	}
	if !legal {
		return "", fmt.Errorf("%s is not a legal move for %s here", m, g.Turn)
	}
	san := g.SAN(m)
	g.Position = g.after(m)
	g.Moves = append(g.Moves, san)
	g.seen[g.key()]++
	g.judge()
	return san, nil
}

func (g *Game) judge() {
	switch {
	case len(g.Legal()) == 0 && g.InCheck():
		g.result, g.reason = map[Side]string{White: "0-1", Black: "1-0"}[g.Turn], "checkmate"
	case len(g.Legal()) == 0:
		g.result, g.reason = "1/2-1/2", "stalemate"
	case g.halfmove >= 100:
		g.result, g.reason = "1/2-1/2", "fifty moves without a capture or a pawn move"
	case g.seen[g.key()] >= 3:
		g.result, g.reason = "1/2-1/2", "the same position for the third time"
	case g.bareKings():
		g.result, g.reason = "1/2-1/2", "nobody has enough pieces left to win"
	}
}

func (g *Game) bareKings() bool {
	minor := 0
	for _, c := range g.Board {
		switch lower(c) {
		case 'p', 'r', 'q':
			return false
		case 'n', 'b':
			minor++
		}
	}
	return minor <= 1
}

// Resign ends the game for side.
func (g *Game) Resign(side Side) {
	if g.result == "" {
		g.result, g.reason = map[Side]string{White: "0-1", Black: "1-0"}[side], side.String()+" gave up"
	}
}

// Agree ends the game as a draw.
func (g *Game) Agree() {
	if g.result == "" {
		g.result, g.reason = "1/2-1/2", "both agreed"
	}
}

// Result is 1-0, 0-1, 1/2-1/2 or, while the game goes on, "".
func (g *Game) Result() (result, reason string) { return g.result, g.reason }

// PGN writes the moves with their numbers and the result.
func (g *Game) PGN() string {
	first, _ := ParseFEN(g.started)
	var b strings.Builder
	number, side := first.Number, first.Turn
	for i, san := range g.Moves {
		if side == White {
			fmt.Fprintf(&b, "%d. ", number)
		} else if i == 0 {
			fmt.Fprintf(&b, "%d... ", number)
		}
		b.WriteString(san + " ")
		if side == Black {
			number++
		}
		side = side.Other()
	}
	if g.result == "" {
		b.WriteByte('*')
	} else {
		b.WriteString(g.result)
	}
	return b.String()
}
