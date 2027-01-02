//go:build windows

package computer

import (
	"context"
	"os"
	"testing"
	"time"
)

// Explicit interactive QA only. No desktop input, file access, network or
// persisted policy change; requires a person physically selecting an option.
func TestNativeBadgePromptManual(t *testing.T) {
	if os.Getenv("DOTWAY_NATIVE_BADGE_PROMPT_QA") != "1" {
		t.Skip("manual QA only")
	}
	osAnimations := goldenAnimationsEnabled()
	if os.Getenv("DOTWAY_NATIVE_BADGE_FORCE_MOTION_QA") == "1" {
		original := goldenAnimationsEnabled
		goldenAnimationsEnabled = func() bool { return true }
		defer func() { goldenAnimationsEnabled = original }()
		t.Logf("QA ONLY: motion preview; Windows preference remains %t", osAnimations)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()
	p := BadgePrompt{Question: "Bạn muốn kết nối AI nào?", Options: []PromptOption{{ID: "chatgpt", Label: "ChatGPT", Icon: "brand-openai"}, {ID: "claude", Label: "Claude", Icon: "brand-claude"}, {ID: "other", Label: "AI khác", Icon: "plug"}}}
	switch os.Getenv("DOTWAY_NATIVE_BADGE_QA_SCENARIO") {
	case "browser":
		p = BadgePrompt{Question: "Bạn sử dụng trình duyệt nào?", Options: []PromptOption{{ID: "edge", Label: "Microsoft Edge", Icon: "brand-edge"}, {ID: "chrome", Label: "Google Chrome", Icon: "brand-chrome"}, {ID: "firefox", Label: "Firefox", Icon: "brand-firefox"}, {ID: "other", Label: "Trình duyệt khác", Icon: "world"}}}
	case "update":
		p = BadgePrompt{Question: "Có muốn cập nhật bản thử nghiệm không?", Icon: "download", Options: []PromptOption{{ID: "yes", Label: "Cập nhật thử", Icon: "refresh"}, {ID: "later", Label: "Để sau", Icon: "clock"}}}
	}
	decision, err := NewPromptDecision(p, time.Now().Add(45*time.Second))
	if err != nil {
		t.Fatal(err)
	}
	lease, err := (winDesktop{}).BeginControl(ctx, ControlIndicatorRequest{Mode: ControlObserving, TaskTitle: "Chờ bạn lựa chọn", Prompt: decision})
	if err != nil {
		t.Fatal(err)
	}
	defer lease.Close()
	t.Logf("NATIVE_BADGE_QA animations_enabled=%t", goldenAnimationsEnabled())

	select {
	case <-decision.Done():
	case <-lease.Stopped():
		decision.Cancel()
	case <-ctx.Done():
		decision.Cancel()
	}
	r, _ := decision.Result()
	t.Logf("NATIVE_BADGE_QA status=%s option=%s", r.Status, r.OptionID)
	if r.Status != PromptSelected {
		t.Fatalf("expected physical selection: %s", r.Status)
	}
	if collapse, ok := lease.(PromptCollapseLease); !ok || collapse.CollapsePrompt(ctx) != nil {
		t.Fatal("badge did not collapse")
	}
	t.Log("NATIVE_BADGE_QA collapsed=true")
	time.Sleep(4 * time.Second) // give the owner a short preview of the compact state

}

// Explicit synthetic UI samples. No operation is driven by these choices.
func TestNativeBadgePromptSequenceManual(t *testing.T) {
	if os.Getenv("DOTWAY_NATIVE_BADGE_PROMPT_QA") != "1" {
		t.Skip("manual QA only")
	}
	prompts := []BadgePrompt{
		{Question: "Chọn thiết bị cần cập nhật", Icon: "device-desktop", Options: []PromptOption{{ID: "pc", Label: "QA-PC", Icon: "brand-windows"}, {ID: "mac", Label: "MacBook", Icon: "brand-apple"}, {ID: "linux", Label: "Máy Linux", Icon: "brand-ubuntu"}}},
		{Question: "Cập nhật thử từ RC32 lên RC33?", Icon: "download", Options: []PromptOption{{ID: "now", Label: "Cập nhật ngay", Icon: "refresh"}, {ID: "later", Label: "Để sau", Icon: "clock"}, {ID: "details", Label: "Xem chi tiết", Icon: "info-circle"}}},
		{Question: "Cập nhật thử lỗi. Quay về bản trước?", Icon: "alert-triangle", Options: []PromptOption{{ID: "rollback", Label: "Quay lại RC32", Icon: "refresh"}, {ID: "details", Label: "Xem chi tiết", Icon: "info-circle"}, {ID: "stop", Label: "Dừng", Icon: "circle-x"}}},
	}
	for i, p := range prompts {
		ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
		decision, err := NewPromptDecision(p, time.Now().Add(45*time.Second))
		if err != nil {
			cancel()
			t.Fatal(err)
		}
		lease, err := (winDesktop{}).BeginControl(ctx, ControlIndicatorRequest{Mode: ControlObserving, TaskTitle: "Minh họa · chờ bạn chọn", Prompt: decision})
		if err != nil {
			cancel()
			t.Fatal(err)
		}
		select {
		case <-decision.Done():
		case <-lease.Stopped():
			decision.Cancel()
		case <-ctx.Done():
			decision.Expire()
		}
		result, _ := decision.Result()
		t.Logf("DEMO %d status=%s option=%s", i+1, result.Status, result.OptionID)
		if result.Status != PromptSelected {
			lease.Close()
			cancel()
			return
		}
		if collapse, ok := lease.(PromptCollapseLease); ok {
			_ = collapse.CollapsePrompt(ctx)
		}
		time.Sleep(1200 * time.Millisecond)
		lease.Close()
		cancel()
	}
}
