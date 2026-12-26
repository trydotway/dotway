package computer

import (
	"context"
	"image"
	"image/png"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"
)

// Runs only where a person has prepared it, with a window of the test board:
//
//	DOTWAY_NATIVE_POINTERS=<folder for pictures> computer.test.exe -test.run NativeAgentPointers -test.v
func TestNativeAgentPointers(t *testing.T) {
	folder := os.Getenv("DOTWAY_NATIVE_POINTERS")
	if folder == "" {
		t.Skip("needs an open test board; see the comment")
	}
	desktop, ctx := winDesktop{}, t.Context()
	board, err := desktop.FindWindow(ctx, AppTarget{App: "chessboard"}, "")
	if err != nil {
		t.Fatal(err)
	}
	work := WithWorkWindow(ctx, board.WindowID)
	shot := func(ctx context.Context, name string) *image.RGBA {
		im, err := desktop.CaptureNative(ctx, nil)
		if err != nil {
			t.Fatal(err)
		}
		f, err := os.Create(filepath.Join(folder, name+".png"))
		if err != nil {
			t.Fatal(err)
		}
		defer f.Close()
		around := image.Rect(board.X-60, board.Y-40, board.X+board.Width+60, board.Y+board.Height+40).Intersect(im.Bounds())
		if err := png.Encode(f, im.(*image.RGBA).SubImage(around)); err != nil {
			t.Fatal(err)
		}
		return im.(*image.RGBA)
	}
	alive := func() (n int, at []image.Rectangle) {
		goldenStates.Range(func(k, v any) bool {
			if v.(*goldenWindowState).pointer {
				n, at = n+1, append(at, goldenBounds(k.(uintptr)))
			}
			return true
		})
		return n, at
	}
	front, _, _ := foregroundWindow.Call()
	hand, err := desktop.Hand(ctx)
	if err != nil {
		t.Fatal(err)
	}
	before := shot(ctx, "0-before")

	square := func(col, row int) image.Point { return image.Pt(board.X+32+24+84*col+42, board.Y+32+24+84*row+42) }
	agents := []AgentIdentity{{Key: "a", Name: "Claude", App: "Claude", Stay: 4 * time.Second}, {Key: "b", Name: "ChatGPT", App: "ChatGPT", Stay: 4 * time.Second}}
	var both sync.WaitGroup
	var slot sync.Mutex // the Agent does one step at a time as well
	for i, id := range agents {
		both.Go(func() {
			for n := range 14 {
				slot.Lock()
				err := desktop.Move(WithAgentIdentity(work, id), square((n*3+i*4)%8, (n*2+i*3)%8))
				if n%3 == 2 {
					err = desktop.ClickWithOptions(WithAgentIdentity(work, id), square((n*3+i*4)%8, 3+i), "left", 1, 0)
				}
				slot.Unlock()
				if err != nil {
					t.Error(err)
				}
				time.Sleep(220 * time.Millisecond)
			}
		})
	}
	for n := range 4 {
		time.Sleep(600 * time.Millisecond)
		shot(ctx, "1-moving-"+string(rune('a'+n)))
	}
	both.Wait()
	time.Sleep(700 * time.Millisecond)
	if n, at := alive(); n != 2 {
		t.Errorf("%d pointers at %v", n, at)
	}
	with := shot(ctx, "2-both")
	_, places := alive()
	var seen *image.RGBA
	for _, id := range agents { // what the agent gets has no pointer in it
		began := time.Now()
		seen = shot(WithAgentIdentity(WithToolObservation(ctx), id), "3-seen-by-"+id.Name)
		t.Logf("%s looks at the screen in %v; differs from the start in %d, from the real screen in %d pixels", id.Name, time.Since(began), differ(before, seen), differ(with, seen))
	}
	began := time.Now()
	if _, err := desktop.CaptureNative(ctx, nil); err != nil {
		t.Error(err)
	}
	t.Logf("without the patches: %v", time.Since(began))

	// A click of the person goes through the pointer to what is under it.
	_, at := alive()
	end, err := beginWindows(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range at {
		p := r.Min.Add(r.Size().Div(2))
		hwnd, _, _ := windowFromPoint.Call(packPoint(p))
		if hwnd == 0 || isAgentPointer(hwnd) {
			t.Errorf("the pointer takes the clicks at %v", p)
		}
	}
	end()
	if now, _, _ := foregroundWindow.Call(); now != front {
		t.Error("another window is in front")
	}
	if now, err := desktop.Hand(ctx); err != nil || now.Pointer != hand.Pointer {
		t.Errorf("the pointer of the person was at %v and is at %v, %v", hand.Pointer, now.Pointer, err)
	}
	time.Sleep(4500 * time.Millisecond)
	if n, _ := alive(); n != 0 {
		t.Errorf("%d pointers after their time", n)
	}
	// What was under them looks to the agent as it does without them, or every
	// click would seem to change the screen.
	without := shot(ctx, "4-after")
	for _, r := range places {
		if n := differ(without.SubImage(r).(*image.RGBA), seen.SubImage(r).(*image.RGBA)); n != 0 {
			t.Errorf("%d pixels under a pointer look different to the agent at %v", n, r)
		}
	}
	// Stop takes them away at once.
	showPointerFor := WithAgentIdentity(work, agents[0])
	if err := desktop.Move(showPointerFor, square(4, 4)); err != nil {
		t.Fatal(err)
	}
	time.Sleep(200 * time.Millisecond)
	if n, _ := alive(); n != 1 {
		t.Errorf("%d pointers, want one again", n)
	}
	HideAgentPointers()
	time.Sleep(200 * time.Millisecond)
	if n, _ := alive(); n != 0 {
		t.Errorf("%d pointers after Stop", n)
	}
	time.Sleep(pointerLeave + 400*time.Millisecond)
	agentPointers.mu.Lock()
	running := agentPointers.orders != nil
	agentPointers.mu.Unlock()
	if running {
		t.Error("the thread of the pointers goes on without any")
	}
}

func differ(a, b *image.RGBA) (n int) {
	if a.Rect != b.Rect {
		return -1
	}
	for y := a.Rect.Min.Y; y < a.Rect.Max.Y; y++ {
		for x := a.Rect.Min.X; x < a.Rect.Max.X; x++ {
			if a.RGBAAt(x, y) != b.RGBAAt(x, y) {
				n++
			}
		}
	}
	return n
}
