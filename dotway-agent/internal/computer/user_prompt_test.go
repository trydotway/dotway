package computer

import (
	"strings"
	"sync"
	"testing"
	"time"
)

func goodPrompt() BadgePrompt {
	return BadgePrompt{Question: "Đã kết nối ChatGPT?", Options: []PromptOption{{ID: "connected", Label: "Đã kết nối"}, {ID: "help", Label: "Cần trợ giúp"}}}
}
func TestBadgePromptValidation(t *testing.T) {
	if err := goodPrompt().Validate(); err != nil {
		t.Fatal(err)
	}
	for _, bad := range []BadgePrompt{
		{Question: "", Options: goodPrompt().Options},
		{Question: "abc\u202e", Options: goodPrompt().Options},
		{Question: strings.Repeat("x", 101), Options: goodPrompt().Options},
		{Question: "Question"},
		{Question: "Question", Options: []PromptOption{{ID: "x", Label: "A"}, {ID: "x", Label: "B"}}},
		{Question: "Question", Options: []PromptOption{{ID: "x", Label: "A"}, {ID: "y", Label: "a"}}},
	} {
		if bad.Validate() == nil {
			t.Fatalf("accepted invalid prompt: %#v", bad)
		}
	}
}
func TestBadgePromptOneShot(t *testing.T) {
	p, err := NewPromptDecision(goodPrompt(), time.Now().Add(time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	if p.SelectLocal(9) {
		t.Fatal("unknown option")
	}
	var wg sync.WaitGroup
	for i := 0; i < 20; i++ {
		wg.Add(1)
		go func() { defer wg.Done(); p.SelectLocal(0); p.DeclineLocal() }()
	}
	wg.Wait()
	<-p.Done()
	r, ok := p.Result()
	if !ok || (r.Status != PromptSelected && r.Status != PromptDeclined) {
		t.Fatal(r)
	}
	if p.SelectLocal(1) || p.Cancel() {
		t.Fatal("replayed decision")
	}
}
func TestBadgePromptNoDefaultApproval(t *testing.T) {
	p, _ := NewPromptDecision(goodPrompt(), time.Now().Add(time.Minute))
	if !p.Cancel() {
		t.Fatal("cancel")
	}
	r, _ := p.Result()
	if r.Status != PromptCancelled || r.OptionID != "" {
		t.Fatal(r)
	}
	p, _ = NewPromptDecision(goodPrompt(), time.Now().Add(time.Minute))
	p.deadline = time.Now().Add(-time.Millisecond)
	if !p.SelectLocal(0) {
		t.Fatal("resolve expired")
	}
	r, _ = p.Result()
	if r.Status != PromptExpired || r.OptionID != "" {
		t.Fatal(r)
	}
}
