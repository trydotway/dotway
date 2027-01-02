package computer

import (
	"image"
	"image/png"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestBadgeLayoutInPoints(t *testing.T) {
	b, err := newBadge(badgePointDPI)
	if err != nil {
		t.Fatal(err)
	}
	prompt := parityFrames[4].prompt // five options, three lines
	for _, m := range []image.Rectangle{image.Rect(0, 0, 1280, 800), image.Rect(0, 0, 1511, 945), image.Rect(-1919, -211, 0, 869)} {
		for _, p := range []*BadgePrompt{nil, &prompt} {
			points, pixels, ok := badgeLayoutInPoints(m, p, b)
			if !ok || !points.chip.In(m) || points.chip.Size().Mul(badgePixelsPerPoint) != pixels.chip.Size() ||
				points.stop.Min.Mul(badgePixelsPerPoint) != pixels.stop.Min {
				t.Fatalf("%v: %v %v %v", m, points, pixels, ok)
			}
			if d := points.chip.Min.X + points.chip.Max.X - m.Min.X - m.Max.X; d < -2 || d > 2 {
				t.Fatalf("not centred by %d", d)
			}
			if p == nil {
				continue
			}
			for i := range p.Options {
				at := goldenPromptRow(pixels, badgePointDPI, i, len(p.Options))
				centre := at.Min.Add(at.Size().Div(2)).Div(badgePixelsPerPoint)
				if got := goldenPromptChoice(centre.Mul(badgePixelsPerPoint), pixels, badgePointDPI, len(p.Options)); got != i {
					t.Fatalf("row %d answers %d", i, got)
				}
			}
		}
	}
	if _, _, ok := badgeLayoutInPoints(image.Rect(0, 0, 200, 150), &prompt, b); ok {
		t.Fatal("clipped question accepted")
	}
}

func TestAnsweredCardClosesTheWayItOpened(t *testing.T) {
	start := time.Now()
	if promptAge(start, time.Time{}, start.Add(time.Second)) != time.Second {
		t.Fatal("open card")
	}
	last := promptExpandTime
	for d := time.Duration(0); d <= promptExpandTime+50*time.Millisecond; d += 20 * time.Millisecond {
		age := promptAge(start, start.Add(time.Second), start.Add(time.Second+d))
		if age > last || age < 0 {
			t.Fatalf("%v after %v", age, last)
		}
		last = age
	}
	if last != 0 {
		t.Fatal("the card stays")
	}
}

func TestAgentBundle(t *testing.T) {
	for program, want := range map[string]string{
		"/Applications/Dotway.app/Contents/Helpers/Dotway Agent.app/Contents/MacOS/dotway-agent": "/Applications/Dotway.app/Contents/Helpers/Dotway Agent.app",
		"/Applications/Dotway.app/Contents/MacOS/dotway-agent":                                   "",
		"/Applications/Dotway.app/Contents/MacOS/dotway":                                         "",
		"/Users/Person/.dotway/runtime/2.0.0/dotway-agent":                                       "",
		"/opt/homebrew/bin/dotway":                                                               "",
	} {
		if got := agentBundle(program); got != want {
			t.Errorf("%s: %q", program, got)
		}
	}
}

// With DOTWAY_QUESTION_PICTURE_DIR it stores what a Retina display shows.
func TestQuestionPictures(t *testing.T) {
	dir := os.Getenv("DOTWAY_QUESTION_PICTURE_DIR")
	if dir == "" {
		t.Skip("no directory")
	}
	pictures := map[string]BadgePrompt{}
	for name, text := range map[string][3]string{
		"1-screen-vi":        {"Cho phép Dotway xem màn hình?", "Mở cài đặt quyền", "device-desktop"},
		"2-screen-opened-vi": {"Bật Dotway Agent trong mục Ghi màn hình", "Mở lại cài đặt quyền", "device-desktop"},
		"3-access-vi":        {"Cho phép Dotway dùng chuột và bàn phím?", "Mở cài đặt quyền", "shield-check"},
		"4-access-opened-vi": {"Bật Dotway Agent trong mục Trợ năng", "Mở lại cài đặt quyền", "shield-check"},
		"5-restart-vi":       {"Khởi động lại Agent để dùng quyền mới?", "Khởi động lại Agent", "refresh"},
	} {
		pictures[name] = BadgePrompt{Question: text[0], Icon: text[2], Options: []PromptOption{{ID: "open", Label: text[1], Icon: "settings"}, {ID: "skip", Label: "Bỏ qua", Icon: "clock"}}}
	}
	for name, p := range pictures {
		b, err := newBadge(badgePointDPI)
		if err != nil {
			t.Fatal(err)
		}
		_, pixels, ok := badgeLayoutInPoints(image.Rect(0, 0, 1280, 800), &p, b)
		if !ok {
			t.Fatal(name)
		}
		base := b.paintTask(ControlStandby, time.Minute, 0, "Thiết lập quyền", false, false)
		file, err := os.Create(filepath.Join(dir, name+".png"))
		if err != nil {
			t.Fatal(err)
		}
		if err = png.Encode(file, b.paintPrompt(base, p, pixels, time.Minute, false, 0)); err != nil {
			t.Fatal(err)
		}
		file.Close()
	}
}
