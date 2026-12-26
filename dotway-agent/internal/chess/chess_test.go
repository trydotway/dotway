package chess

import (
	"strings"
	"testing"
)

func perft(p Position, depth int) int {
	if depth == 0 {
		return 1
	}
	n := 0
	for _, m := range p.Legal() {
		n += perft(p.after(m), depth-1)
	}
	return n
}

// The numbers of the usual test positions (chessprogramming.org, Perft Results).
func TestMoveCounts(t *testing.T) {
	for _, c := range []struct {
		fen   string
		nodes []int
	}{
		{startFEN, []int{20, 400, 8902, 197281}},
		{"r3k2r/p1ppqpb1/bn2pnp1/3PN3/1p2P3/2N2Q1p/PPPBBPPP/R3K2R w KQkq - 0 1", []int{48, 2039, 97862}},
		{"8/2p5/3p4/KP5r/1R3p1k/8/4P1P1/8 w - - 0 1", []int{14, 191, 2812, 43238}},
		{"r3k2r/Pppp1ppp/1b3nbN/nP6/BBP1P3/q4N2/Pp1P2PP/R2Q1RK1 w kq - 0 1", []int{6, 264, 9467}},
		{"rnbq1k1r/pp1Pbppp/2p5/8/2B5/8/PPP1NnPP/RNBQK2R w KQ - 1 8", []int{44, 1486, 62379}},
	} {
		p, err := ParseFEN(c.fen)
		if err != nil {
			t.Fatal(err)
		}
		for i, want := range c.nodes {
			if got := perft(p, i+1); got != want {
				t.Errorf("%s depth %d: %d, want %d", c.fen, i+1, got, want)
			}
		}
	}
}

func play(t *testing.T, g *Game, moves string) {
	t.Helper()
	for _, text := range strings.Fields(moves) {
		m, err := g.Find(text)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := g.Play(m); err != nil {
			t.Fatal(err)
		}
	}
}

func TestGames(t *testing.T) {
	// The opera game: castling, a pin and a mate, given in mixed notations.
	g := NewGame(Start())
	play(t, g, "e2e4 e5 Nf3 d6 d4 Bg4 dxe5 Bxf3 Qxf3 dxe5 Bc4 Nf6 Qb3 Qe7 Nc3 c6 Bg5 b5 Nxb5 cxb5 Bxb5+ Nbd7 O-O-O Rd8 Rxd7 Rxd7 Rd1 Qe6 Bxd7+ Nxd7 Qb8+ Nxb8 Rd8#")
	if result, reason := g.Result(); result != "1-0" || reason != "checkmate" || !strings.HasSuffix(g.PGN(), "17. Rd8# 1-0") {
		t.Fatalf("%s %s %s", result, reason, g.PGN())
	}
	if _, err := g.Play(Move{}); err == nil {
		t.Fatal("a move after the end")
	}

	g = NewGame(Start())
	play(t, g, "Nf3 Nf6 Ng1 Ng8 Nf3 Nf6 Ng1 Ng8")
	if result, reason := g.Result(); result != "1/2-1/2" || !strings.Contains(reason, "third time") {
		t.Fatalf("%s %s", result, reason)
	}

	stale, _ := ParseFEN("7k/8/6Q1/8/8/8/8/K7 b - - 0 1")
	if result, reason := NewGame(stale).Result(); result != "1/2-1/2" || reason != "stalemate" {
		t.Fatalf("%s %s", result, reason)
	}

	// En passant, promotion to a knight, two knights that can reach one square.
	p, _ := ParseFEN("k7/4P3/8/3pP3/8/8/8/K1N3N1 w - d6 0 1")
	for text, want := range map[string]string{"exd6": "exd6", "e7e8n": "e8=N", "e7e8": "e8=Q+", "Nce2": "Nce2", "g1e2": "Nge2"} {
		m, err := p.Find(text)
		if err != nil || p.SAN(m) != want {
			t.Errorf("%s: %v %v, want %s", text, p.SAN(m), err, want)
		}
	}
	taken := p.After(Move{From: 36, To: 43})
	if taken.Board[35] != 0 || taken.Board[43] != 'P' {
		t.Error("the pawn taken in passing is still there")
	}
	for _, text := range []string{"Ne2", "e5e6e7", "a1a3", "Qh5", ""} {
		if _, err := p.Find(text); err == nil {
			t.Errorf("%q was accepted", text)
		}
	}

	g = NewGame(Start())
	g.Resign(Black)
	if result, _ := g.Result(); result != "1-0" {
		t.Fatal(result)
	}
	if fen := (&g.Position).FEN(); fen != startFEN {
		t.Fatal(fen)
	}
	for _, bad := range []string{"", "8/8/8/8/8/8/8/8 w - - 0 1", "rnbqkbnr/ppppppppp/8/8/8/8/PPPPPPPP/RNBQKBNR w KQkq - 0 1"} {
		if _, err := ParseFEN(bad); err == nil {
			t.Errorf("%q was accepted", bad)
		}
	}
}
