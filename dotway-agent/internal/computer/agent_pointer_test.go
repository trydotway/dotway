package computer

import (
	"image"
	"image/color"
	"testing"
	"time"
)

func TestAgentColorsTellTheAppsApart(t *testing.T) {
	claude, gpt := agentColor(AgentIdentity{App: "Claude"}, nil), agentColor(AgentIdentity{App: "ChatGPT"}, nil)
	if claude == gpt || agentColor(AgentIdentity{App: "Claude Code"}, nil) != claude || agentColor(AgentIdentity{Name: "Dot"}, nil) != gpt {
		t.Fatalf("claude %v, chatgpt %v", claude, gpt)
	}
	var taken []color.RGBA
	for _, key := range []string{"a", "b", "c", "d", "e"} {
		c := agentColor(AgentIdentity{Key: key, Name: "AI"}, taken)
		for _, other := range append(taken, claude, gpt) {
			if c == other {
				t.Fatalf("%s got a colour that is taken: %v", key, c)
			}
		}
		taken = append(taken, c)
	}
	_ = agentColor(AgentIdentity{Key: "f"}, taken) // more agents than colours is fine
}

func TestPointerPicture(t *testing.T) {
	ink := color.RGBA{207, 90, 43, 255}
	for _, dpi := range []int{96, 120, 144, 192, 288} {
		l, err := newPointerLook(dpi, ink, "Claude")
		if err != nil {
			t.Fatal(err)
		}
		im := l.at(pointerFrame{alpha: 255})
		// Inside the arrow is its colour, up and left of the tip nothing.
		in := l.tip.Add(image.Pt(5*dpi/96, 6*dpi/96))
		if got := im.RGBAAt(in.X, in.Y); got != ink {
			t.Errorf("%d dpi: %v inside the arrow", dpi, got)
		}
		if got := im.RGBAAt(l.tip.X-8*dpi/96, l.tip.Y-8*dpi/96); got.A != 0 {
			t.Errorf("%d dpi: %v before the tip", dpi, got)
		}
		if got := im.RGBAAt(in.X, in.Y).A; got != 255 {
			t.Errorf("%d dpi: the arrow is not solid", dpi)
		}
		quiet := l.at(pointerFrame{alpha: 100}).RGBAAt(in.X, in.Y)
		if quiet.A != 100 || quiet.R > quiet.A {
			t.Errorf("%d dpi: %v is not premultiplied", dpi, quiet)
		}
		ring := l.at(pointerFrame{alpha: 255, ring: 128})
		if got := ring.RGBAAt(l.tip.X-10*dpi/96, l.tip.Y-10*dpi/96); got.A == 0 {
			t.Errorf("%d dpi: a click shows no ring", dpi)
		}
		for i := 0; i < len(ring.Pix); i += 4 {
			if a := ring.Pix[i+3]; ring.Pix[i] > a || ring.Pix[i+1] > a || ring.Pix[i+2] > a {
				t.Fatalf("%d dpi: pixel %d is brighter than its alpha", dpi, i/4)
			}
		}
	}
	long, err := newPointerLook(96, ink, "A very long name that nobody could read on a tag")
	if err != nil || long.body.Rect.Dx() > 230 {
		t.Fatalf("the tag is %d wide, %v", long.body.Rect.Dx(), err)
	}
	if none, err := newPointerLook(96, ink, ""); err != nil || none.body.Rect.Dx() > 60 {
		t.Fatalf("a pointer without a name is %d wide, %v", none.body.Rect.Dx(), err)
	}
}

func TestPointerSteps(t *testing.T) {
	stay := 30 * time.Second
	if pointerAlpha(0, stay) != 255 || pointerAlpha(10*time.Second, stay) >= 200 || pointerAlpha(10*time.Second, stay) < 100 || pointerAlpha(stay+pointerFade, stay) != 0 {
		t.Fatal(pointerAlpha(0, stay), pointerAlpha(10*time.Second, stay), pointerAlpha(stay+pointerFade, stay))
	}
	at, goal, there := vec{}, vec{800, 300}, false
	took := time.Duration(0)
	for !there && took < time.Second {
		before := at
		at, there = closer(at, goal, pointerTickForTest, pointerGlide)
		if at.x < before.x || at.x > goal.x {
			t.Fatalf("%v after %v", at, before)
		}
		took += pointerTickForTest
	}
	if at != goal || took > 300*time.Millisecond {
		t.Fatalf("at %v after %v", at, took)
	}
	if at, there = closer(vec{}, goal, time.Hour, pointerGlide); !there || at != goal {
		t.Fatal("without animations it has to be there at once")
	}
}

const pointerTickForTest = 10 * time.Millisecond

func TestAgentIdentityBelongsToTheCall(t *testing.T) {
	if id := AgentIdentityOf(t.Context()); id != (AgentIdentity{}) {
		t.Fatal(id)
	}
	id := AgentIdentity{Key: "k", Name: "Claude", App: "Claude", Stay: time.Second}
	if got := AgentIdentityOf(WithWorkWindow(WithAgentIdentity(t.Context(), id), "w")); got != id {
		t.Fatal(got)
	}
}
