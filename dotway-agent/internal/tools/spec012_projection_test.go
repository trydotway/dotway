package tools

import (
	"image"
	"image/draw"
	"os"
	"testing"

	"dotway.dev/agent/internal/computer"
)

// What the fixed workflows would cost if the client passed if_changed_from on
// every call. This is a projection with the real comparison and crop code; the
// tools are not connected to it before T012-021. Run it with
// DOTWAY_SPEC012_FULL=1.
func TestSpec012ProjectedVisualTokens(t *testing.T) {
	if os.Getenv("DOTWAY_SPEC012_FULL") != "1" {
		t.Skip("set DOTWAY_SPEC012_FULL=1")
	}
	type state struct {
		key           referenceKey
		hash          string
		tokens, count map[frameChange]int
	}
	states, order := map[string]*state{}, []string{}
	var refs referenceFrames
	defer refs.clear()
	taskbar := computer.Window{Bounds: computer.Bounds{Y: 1032, Width: 1920, Height: 48}, ShellSurface: true}
	workflowObserver = func(workflow string, screen *image.RGBA, rect image.Rectangle) {
		source := image.NewRGBA(image.Rectangle{Max: rect.Size()})
		draw.Draw(source, source.Rect, screen, rect.Min, draw.Src)
		frame := shrink(source)
		s := states[workflow]
		if s == nil {
			key, _ := referenceFixture(workflow)
			key.width, key.height = frame.Rect.Dx(), frame.Rect.Dy()
			s = &state{key: key, tokens: map[frameChange]int{}, count: map[frameChange]int{}}
			states[workflow], order = s, append(order, workflow)
		}
		var mask []image.Rectangle
		if rect == screen.Rect {
			mask = shellBarMask([]computer.Display{{Bounds: computer.BoundsOf(rect)}}, []computer.Window{taskbar}, rect, s.key.width, s.key.height)
		}
		hash := fingerprintDesktopImage(frame)
		plan := refs.planChange(s.key, s.hash, hash, source, frame, mask)
		s.count[plan.Change]++
		if plan.Image != nil {
			s.tokens[plan.Change] += claudeTokens(plan.Image.Rect.Size())
			refs.put(refs.ticket(), s.key, hash, frame)
		}
		s.hash = plan.Hash
	}
	defer func() { workflowObserver = nil }()
	results := runWorkflows(t, 1, false)
	before, after := 0, 0
	for i, workflow := range order {
		s, sum := states[workflow], 0
		for _, tokens := range s.tokens {
			sum += tokens
		}
		before, after = before+results[i].VisualTokens, after+sum
		t.Logf("%-14s %6d -> %5d tokens; images none %d, crop %d, full %d", workflow, results[i].VisualTokens, sum,
			s.count[frameSame], s.count[frameMinor], s.count[frameMajor]+s.count[frameUnknown])
	}
	t.Logf("total %d -> %d tokens, %.0f%% less", before, after, 100-100*float64(after)/float64(before))
	if after*10 > before*7 {
		t.Errorf("projected saving is below the 30%% of NFR-012-07: %d of %d", after, before)
	}
}
