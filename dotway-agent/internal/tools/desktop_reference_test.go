package tools

import (
	"fmt"
	"image"
	"sync"
	"testing"
	"testing/synctest"
	"time"
)

func referenceFixture(actor string) (referenceKey, chan struct{}) {
	session := make(chan struct{})
	return referenceKey{
		binding: desktopObservationBinding{owner: desktopActor{device: "pc", actor: actor}, revision: 3, generation: 5, session: session},
		mode:    "window", target: image.Rect(0, 0, 640, 360), window: "w1", width: 64, height: 36,
	}, session
}

func (r *referenceFrames) snapshot() (frames []*referenceFrame, pixels []*image.RGBA) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, f := range r.frames {
		frames, pixels = append(frames, f), append(pixels, f.pixels)
	}
	return frames, pixels
}

func TestSpec012ReferenceNeedsAnExactMatch(t *testing.T) {
	frame := noiseImage(64, 36, 1)
	for name, change := range map[string]func(*referenceKey){
		"actor":      func(k *referenceKey) { k.binding.owner.actor = "other" },
		"device":     func(k *referenceKey) { k.binding.owner.device = "other" },
		"revision":   func(k *referenceKey) { k.binding.revision++ },
		"generation": func(k *referenceKey) { k.binding.generation++ },
		"session":    func(k *referenceKey) { k.binding.session = make(chan struct{}) },
		"mode":       func(k *referenceKey) { k.mode = "full" },
		"target":     func(k *referenceKey) { k.target = k.target.Add(image.Pt(1, 0)) },
		"window":     func(k *referenceKey) { k.window = "w2" },
		"size":       func(k *referenceKey) { k.width = 65 },
	} {
		var refs referenceFrames
		key, _ := referenceFixture("a")
		if !refs.put(refs.ticket(), key, "h1", frame) {
			t.Fatal("reference was not stored")
		}
		if got := refs.diff(key, "h1", frame, nil).Change; got != frameSame {
			t.Fatalf("same frame = %s", got)
		}
		if got := refs.diff(key, "h2", frame, nil).Change; got != frameUnknown {
			t.Errorf("another hash = %s", got)
		}
		change(&key)
		if got := refs.diff(key, "h1", frame, nil).Change; got != frameUnknown {
			t.Errorf("%s changed, still compared: %s", name, got)
		}
		refs.clear()
	}
}

func TestSpec012ReferenceRefusesUnverifiedCallers(t *testing.T) {
	frame := noiseImage(64, 36, 1)
	for name, change := range map[string]func(*referenceKey){
		"no actor":   func(k *referenceKey) { k.binding.owner.actor = "" },
		"no device":  func(k *referenceKey) { k.binding.owner.device = "" },
		"no session": func(k *referenceKey) { k.binding.session = nil },
		"wrong size": func(k *referenceKey) { k.height = 35 },
	} {
		var refs referenceFrames
		key, _ := referenceFixture("a")
		change(&key)
		if refs.put(refs.ticket(), key, "h1", frame) || refs.diff(key, "h1", frame, nil).Change != frameUnknown {
			t.Errorf("%s: a reference was kept", name)
		}
	}
	var refs referenceFrames
	key, session := referenceFixture("a")
	refs.put(refs.ticket(), key, "h1", frame)
	_, pixels := refs.snapshot()
	close(session)
	if got := refs.diff(key, "h1", frame, nil).Change; got != frameUnknown {
		t.Errorf("ended session = %s", got)
	}
	if frames, _ := refs.snapshot(); len(frames) != 0 || !allZero(pixels[0].Pix) {
		t.Error("the frame of an ended session was kept")
	}
}

func TestSpec012ReferenceIsAPrivateCopy(t *testing.T) {
	var refs referenceFrames
	key, _ := referenceFixture("a")
	defer refs.clear()
	frame, same := noiseImage(64, 36, 1), noiseImage(64, 36, 1)
	refs.put(refs.ticket(), key, "h1", frame)
	releaseRGBA(frame) // zeroed and handed to the pool
	other := newPooledRGBA(64, 36)
	copy(other.Pix, noiseImage(64, 36, 2).Pix)
	if got := refs.diff(key, "h1", same, nil).Change; got != frameSame {
		t.Fatalf("the reference shares memory with a released frame: %s", got)
	}
}

func TestSpec012ReferenceBoundsAndZeroing(t *testing.T) {
	var refs referenceFrames
	frame := noiseImage(64, 36, 1)
	var dropped []*image.RGBA
	for i := range 6 {
		key, _ := referenceFixture(fmt.Sprintf("actor-%d", i/3))
		key.binding.session = sharedReferenceSession
		key.window = fmt.Sprintf("w%d", i)
		_, before := refs.snapshot()
		if !refs.put(refs.ticket(), key, "h", frame) {
			t.Fatal("not stored")
		}
		after, kept := refs.snapshot()
		perOwner := map[desktopActor]int{}
		for _, f := range after {
			perOwner[f.key.binding.owner]++
			if perOwner[f.key.binding.owner] > maxReferencesPerOwner {
				t.Fatal("too many frames for one caller")
			}
		}
		if len(after) > maxReferences {
			t.Fatal("too many frames in the process")
		}
		for _, p := range before {
			if !containsImage(kept, p) {
				dropped = append(dropped, p)
			}
		}
	}
	if len(dropped) != 2 {
		t.Fatalf("%d evictions, want 2", len(dropped))
	}
	for i := range 3 { // three more callers push out the oldest frames
		key, _ := referenceFixture(fmt.Sprintf("extra-%d", i))
		refs.put(refs.ticket(), key, "h", frame)
	}
	frames, pixels := refs.snapshot()
	if len(frames) != maxReferences {
		t.Fatalf("%d frames, want %d", len(frames), maxReferences)
	}
	refs.clear()
	for _, p := range append(dropped, pixels...) {
		if !allZero(p.Pix) {
			t.Fatal("dropped pixels were not zeroed")
		}
	}
	if frames, _ := refs.snapshot(); len(frames) != 0 || refs.expiry != nil {
		t.Fatal("clear left state behind")
	}
}

var sharedReferenceSession = make(chan struct{})

func containsImage(list []*image.RGBA, want *image.RGBA) bool {
	for _, p := range list {
		if p == want {
			return true
		}
	}
	return false
}

func TestSpec012ReferenceReplacesTheSameTarget(t *testing.T) {
	var refs referenceFrames
	defer refs.clear()
	key, _ := referenceFixture("a")
	first, second := noiseImage(64, 36, 1), noiseImage(64, 36, 2)
	refs.put(refs.ticket(), key, "h1", first)
	refs.put(refs.ticket(), key, "h2", second)
	if frames, _ := refs.snapshot(); len(frames) != 1 {
		t.Fatalf("%d frames for one target", len(frames))
	}
	if refs.diff(key, "h1", first, nil).Change != frameUnknown || refs.diff(key, "h2", second, nil).Change != frameSame {
		t.Fatal("only the last sent image is a reference")
	}
}

func TestSpec012ReferenceTicketStopsLateFrames(t *testing.T) {
	var refs referenceFrames
	key, _ := referenceFixture("a")
	other, _ := referenceFixture("b")
	frame := noiseImage(64, 36, 1)
	ticket := refs.ticket()
	refs.clear() // Local Stop while the capture was running
	if refs.put(ticket, key, "h1", frame) {
		t.Fatal("a capture from before the stop was kept")
	}
	refs.put(refs.ticket(), key, "h1", frame)
	refs.put(refs.ticket(), other, "h1", frame)
	refs.clearOwner(key.binding.owner)
	if refs.diff(key, "h1", frame, nil).Change != frameUnknown || refs.diff(other, "h1", frame, nil).Change != frameSame {
		t.Fatal("clearOwner must drop exactly one caller")
	}
	refs.clear()
}

func TestSpec012ReferenceExpiresWithoutAnotherCall(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var refs referenceFrames
		a, _ := referenceFixture("a")
		b, _ := referenceFixture("b")
		frame := noiseImage(64, 36, 1)
		refs.put(refs.ticket(), a, "h", frame)
		time.Sleep(40 * time.Second)
		refs.put(refs.ticket(), b, "h", frame)
		_, pixels := refs.snapshot()
		time.Sleep(20 * time.Second)
		synctest.Wait()
		if frames, _ := refs.snapshot(); len(frames) != 1 || frames[0].key != b || !allZero(pixels[0].Pix) {
			t.Fatal("the idle frame was not zeroed at 60 s")
		}
		time.Sleep(30 * time.Second)
		if refs.diff(b, "h", frame, nil).Change != frameSame { // use extends the idle time
			t.Fatal("reference expired early")
		}
		time.Sleep(59 * time.Second)
		synctest.Wait()
		if frames, _ := refs.snapshot(); len(frames) != 1 {
			t.Fatal("a used reference expired early")
		}
		time.Sleep(time.Second)
		synctest.Wait()
		if frames, _ := refs.snapshot(); len(frames) != 0 || !allZero(pixels[1].Pix) {
			t.Fatal("the last frame was not zeroed")
		}
	})
}

func TestSpec012ReferenceConcurrentStop(t *testing.T) {
	var refs referenceFrames
	frame := noiseImage(64, 36, 1)
	var wg sync.WaitGroup
	for i := range 8 {
		wg.Go(func() {
			key, _ := referenceFixture(fmt.Sprintf("actor-%d", i%3))
			key.binding.session = sharedReferenceSession
			for range 200 {
				refs.put(refs.ticket(), key, "h", frame)
				if got := refs.diff(key, "h", frame, nil).Change; got != frameSame && got != frameUnknown {
					t.Errorf("a clear changed pixels during a comparison: %s", got)
				}
				if i == 7 {
					refs.clear()
				}
			}
		})
	}
	wg.Wait()
	refs.clear()
	if frames, _ := refs.snapshot(); len(frames) != 0 {
		t.Fatal("frames left after clear")
	}
}
