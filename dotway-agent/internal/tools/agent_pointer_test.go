package tools

import (
	"testing"

	"dotway.dev/agent/internal/computer"
	"dotway.dev/agent/internal/engine"
)

func TestAgentOfACall(t *testing.T) {
	call := func(app, session string) computer.AgentIdentity {
		return agentOf(engine.WithExecutionMeta(t.Context(), engine.ExecutionMeta{AgentName: app, SessionID: session}))
	}
	claude, gpt := call("Claude", "s1"), call("ChatGPT", "s2")
	if claude.Name != "Claude" || claude.App != "Claude" || claude.Key == gpt.Key || claude.Stay != computer.IndicatorStandby {
		t.Fatalf("%+v %+v", claude, gpt)
	}
	if call("Claude", "s3") != claude {
		t.Fatal("two chats of one app have two pointers")
	}
	// A Gateway that does not know the app still leaves two agents apart.
	one, two := call("", "s1"), call("", "s2")
	if one.Key == two.Key || one.Name != "AI" || one.App != "" {
		t.Fatalf("%+v %+v", one, two)
	}
	if odd := call("Cla\u202eude", "s1"); odd.Name != "AI" {
		t.Fatalf("an unsafe name reached the screen: %+v", odd)
	}
}

func TestPlayerNamesThePointer(t *testing.T) {
	ctx := engine.WithExecutionMeta(t.Context(), engine.ExecutionMeta{AgentName: "ChatGPT", SessionID: "s2"})
	id := computer.AgentIdentityOf(playerOf(ctx, "Dot"))
	if id.Name != "Dot" || id.App != "ChatGPT" || id.Key != agentOf(ctx).Key || id.Stay != playerStay {
		t.Fatalf("%+v", id)
	}
	id = computer.AgentIdentityOf(playerOf(t.Context(), "Claude"))
	if id.Name != "Claude" || id.App != "Claude" || id.Key != "player Claude" {
		t.Fatalf("%+v", id)
	}
}
