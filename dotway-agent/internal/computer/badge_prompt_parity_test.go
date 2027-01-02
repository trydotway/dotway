package computer

import (
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"image"
	"os"
	"path/filepath"
	"runtime"
	"sync/atomic"
	"testing"
	"time"
)

type parityFrame struct {
	name    string
	prompt  BadgePrompt
	english bool
	hover   int
	compact bool
}

// The approved synthetic questions of the Windows QA, in every state that
// stands still.
var parityFrames = []parityFrame{
	{name: "ask-ai", prompt: BadgePrompt{Question: "Bạn muốn kết nối AI nào?", Options: []PromptOption{
		{ID: "chatgpt", Label: "ChatGPT", Icon: "brand-openai"}, {ID: "claude", Label: "Claude", Icon: "brand-claude"}, {ID: "other", Label: "AI khác", Icon: "plug"}}}, hover: -2},
	{name: "ask-ai-hover", prompt: BadgePrompt{Question: "Bạn muốn kết nối AI nào?", Options: []PromptOption{
		{ID: "chatgpt", Label: "ChatGPT", Icon: "brand-openai"}, {ID: "claude", Label: "Claude", Icon: "brand-claude"}, {ID: "other", Label: "AI khác", Icon: "plug"}}}, hover: 1},
	{name: "browser-en", english: true, prompt: BadgePrompt{Question: "Which browser do you use?", Options: []PromptOption{
		{ID: "edge", Label: "Microsoft Edge", Icon: "brand-edge"}, {ID: "chrome", Label: "Google Chrome", Icon: "brand-chrome"}, {ID: "firefox", Label: "Firefox", Icon: "brand-firefox"}, {ID: "other", Label: "Another browser", Icon: "world"}}}, hover: -2},
	{name: "update", prompt: BadgePrompt{Question: "Có muốn cập nhật bản thử nghiệm không?", Icon: "download", Options: []PromptOption{
		{ID: "yes", Label: "Cập nhật thử", Icon: "refresh"}, {ID: "later", Label: "Để sau", Icon: "clock"}}}, hover: -1},
	{name: "five-long", prompt: BadgePrompt{Question: "Cập nhật thử lỗi trên thiết bị này. Bạn muốn làm gì tiếp theo bây giờ?", Icon: "alert-triangle", Options: []PromptOption{
		{ID: "a", Label: "Quay lại RC32", Icon: "refresh"}, {ID: "b", Label: "Xem chi tiết", Icon: "info-circle"}, {ID: "c", Label: "Máy Linux", Icon: "brand-ubuntu"}, {ID: "d", Label: "Không có biểu tượng"}, {ID: "e", Label: "Dừng", Icon: "circle-x"}}}, hover: -2},
	{name: "waiting", compact: true},
}

func (f parityFrame) paint(dpi int) (*image.RGBA, error) {
	b, err := newBadge(dpi)
	if err != nil {
		return nil, err
	}
	b.vietnamese = &atomic.Bool{}
	b.vietnamese.Store(!f.english)
	if f.compact {
		return b.paintTask(ControlStandby, time.Minute, 0, "", false, true), nil
	}
	g, ok := goldenPromptLayout(image.Rect(0, 0, 3840, 2160), dpi, f.prompt, b)
	if !ok || !b.promptFits(f.prompt, g) {
		return nil, fmt.Errorf("%s does not fit at %d dpi", f.name, dpi)
	}
	base := b.paintTask(ControlObserving, time.Minute, 0, "Waiting for you", false, false)
	return b.paintPrompt(base, f.prompt, g, time.Minute, false, f.hover), nil
}

// TestPromptPicturesAreTheSameOnEverySystem compares the exact bytes that
// Windows hands to UpdateLayeredWindow and GNOME to the compositor. Run it on
// both systems. With DOTWAY_PROMPT_FRAMES_DIR it also stores the pictures.
func TestPromptPicturesAreTheSameOnEverySystem(t *testing.T) {
	if runtime.GOARCH != "amd64" {
		t.Skip("other processors round some edges differently")
	}
	want := map[string]string{}
	raw, err := os.ReadFile("testdata/prompt-frames.json")
	if err == nil {
		err = json.Unmarshal(raw, &want)
	}
	if err != nil && os.Getenv("DOTWAY_PROMPT_FRAMES_DIR") == "" {
		t.Fatal(err)
	}
	got := map[string]string{}
	for _, f := range parityFrames {
		for _, dpi := range []int{96, 120, 144, 168, 192} {
			im, err := f.paint(dpi)
			if err != nil {
				t.Fatal(err)
			}
			name := fmt.Sprintf("%s-%d", f.name, dpi)
			head := binary.LittleEndian.AppendUint32(binary.LittleEndian.AppendUint32(nil, uint32(im.Rect.Dx())), uint32(im.Rect.Dy()))
			data := append(head, badgeBGRA(im)...)
			sum := sha256.Sum256(data)
			got[name] = hex.EncodeToString(sum[:])
			if len(want) > 0 && got[name] != want[name] {
				t.Errorf("%s: %s differs from the common picture", runtime.GOOS, name)
			}
			if dir := os.Getenv("DOTWAY_PROMPT_FRAMES_DIR"); dir != "" {
				if err := os.WriteFile(filepath.Join(dir, name+".bgra"), data, 0o600); err != nil {
					t.Fatal(err)
				}
			}
		}
	}
	if dir := os.Getenv("DOTWAY_PROMPT_FRAMES_DIR"); dir != "" {
		out, _ := json.MarshalIndent(got, "", " ")
		if err := os.WriteFile(filepath.Join(dir, "prompt-frames.json"), append(out, '\n'), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	t.Logf("%s/%s: %d pictures", runtime.GOOS, runtime.GOARCH, len(got))
}
