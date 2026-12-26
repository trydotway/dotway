package codexapp

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"io"
	"strings"
	"testing"
	"time"
)

// fakeServer answers like "codex app-server". answer gets every request and
// returns its result; events are sent right after it.
func fakeServer(t *testing.T, answer func(method string, params map[string]any) (result any, events []map[string]any)) (*Client, *[]map[string]any) {
	t.Helper()
	fromClient, in := io.Pipe()
	out, toClient := io.Pipe()
	seen := &[]map[string]any{}
	go func() {
		lines := bufio.NewScanner(fromClient)
		lines.Buffer(nil, 1<<20)
		write := func(v any) { raw, _ := json.Marshal(v); _, _ = toClient.Write(append(raw, '\n')) }
		for lines.Scan() {
			var m map[string]any
			_ = json.Unmarshal(lines.Bytes(), &m)
			*seen = append(*seen, m)
			method, _ := m["method"].(string)
			if method == "" || m["id"] == nil {
				continue
			}
			params, _ := m["params"].(map[string]any)
			result, events := answer(method, params)
			if failed, ok := result.(error); ok {
				write(map[string]any{"id": m["id"], "error": map[string]any{"message": failed.Error()}})
			} else {
				write(map[string]any{"id": m["id"], "result": result})
			}
			for _, e := range events {
				write(e)
			}
		}
		_ = toClient.Close()
	}()
	c := newClient(in, out, func() {})
	t.Cleanup(c.Close)
	return c, seen
}

func event(method string, params map[string]any) map[string]any {
	params["threadId"] = "t1"
	return map[string]any{"method": method, "params": params}
}

func turnServer(t *testing.T, account string, events ...map[string]any) (*Client, *[]map[string]any) {
	return fakeServer(t, func(method string, _ map[string]any) (any, []map[string]any) {
		switch method {
		case "account/read":
			if account == "" {
				return map[string]any{"account": nil}, nil
			}
			return map[string]any{"account": map[string]any{"type": account}}, nil
		case "thread/start":
			return map[string]any{"thread": map[string]any{"id": "t1"}}, nil
		case "turn/start":
			return map[string]any{"turn": map[string]any{"id": "u1"}}, events
		}
		return map[string]any{}, nil
	})
}

func TestAskStreamsTheAnswer(t *testing.T) {
	c, seen := turnServer(t, "chatgpt",
		event("item/agentMessage/delta", map[string]any{"delta": "click 1"}),
		map[string]any{"method": "item/agentMessage/delta", "params": map[string]any{"threadId": "other", "delta": "no"}},
		event("item/agentMessage/delta", map[string]any{"delta": " 2\ndone"}),
		event("item/completed", map[string]any{"item": map[string]any{"type": "agentMessage", "text": "click 1 2\ndone"}}),
		event("turn/completed", map[string]any{"turn": map[string]any{"id": "u1", "status": "completed"}}))
	if err := c.hello(t.Context()); err != nil {
		t.Fatal(err)
	}
	thread, err := c.Thread(t.Context(), "m", "be brief")
	if err != nil || thread != "t1" {
		t.Fatal(thread, err)
	}
	var pieces []string
	answer, err := c.Ask(t.Context(), thread, "low", "data:image/jpeg;base64,AA", "Request: x", func(p string) { pieces = append(pieces, p) })
	if err != nil || answer != "click 1 2\ndone" || strings.Join(pieces, "|") != "click 1| 2\ndone|\n" {
		t.Fatalf("%q %q %v", answer, pieces, err)
	}
	start := (*seen)[3]["params"].(map[string]any)
	if start["ephemeral"] != true || start["sandbox"] != "read-only" || start["approvalPolicy"] != "never" {
		t.Fatalf("the conversation is not locked down: %v", start)
	}
}

func TestOnlyTheChatGPTSignInIsUsed(t *testing.T) {
	for _, account := range []string{"", "apiKey"} {
		c, _ := turnServer(t, account)
		if err := c.hello(t.Context()); err == nil || !strings.Contains(err.Error(), "codex login") {
			t.Errorf("%q: %v", account, err)
		}
	}
}

func TestAskReportsFailures(t *testing.T) {
	c, _ := turnServer(t, "chatgpt",
		event("error", map[string]any{"willRetry": true, "error": map[string]any{"message": "again"}}),
		event("error", map[string]any{"willRetry": false, "error": map[string]any{"message": "out of quota"}}))
	if _, err := c.Ask(t.Context(), "t1", "low", "", "x", nil); err == nil || err.Error() != "out of quota" {
		t.Fatal(err)
	}
	c, _ = turnServer(t, "chatgpt", event("turn/completed", map[string]any{"turn": map[string]any{"id": "u1", "status": "failed", "error": map[string]any{"message": "too long"}}}))
	if _, err := c.Ask(t.Context(), "t1", "low", "", "x", nil); err == nil || err.Error() != "too long" {
		t.Fatal(err)
	}
}

func TestCancelStopsTheModel(t *testing.T) {
	c, seen := turnServer(t, "chatgpt")
	ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
	defer cancel()
	if _, err := c.Ask(ctx, "t1", "low", "", "x", nil); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatal(err)
	}
	last := (*seen)[len(*seen)-1]
	if last["method"] != "turn/interrupt" || last["params"].(map[string]any)["turnId"] != "u1" {
		t.Fatal(last)
	}
}

func TestToolRequestsAreRefused(t *testing.T) {
	c, seen := turnServer(t, "chatgpt",
		map[string]any{"id": 77, "method": "item/commandExecution/requestApproval", "params": map[string]any{"threadId": "t1"}},
		event("turn/completed", map[string]any{"turn": map[string]any{"id": "u1", "status": "completed"}}))
	if _, err := c.Ask(t.Context(), "t1", "low", "", "x", nil); err != nil {
		t.Fatal(err)
	}
	for range 100 {
		if err := c.request(t.Context(), "model/list", map[string]any{}, nil); err != nil {
			t.Fatal(err)
		}
		for _, m := range *seen {
			if m["id"] == float64(77) && m["error"] != nil {
				return
			}
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("the request was not refused")
}
