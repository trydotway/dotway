// Package codexapp talks to "codex app-server" with the ChatGPT sign-in the
// owner already has on this computer. It never reads or stores that sign-in.
package codexapp

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"sync"
	"time"
)

// Everything this loop does not use stays out of the request: tools, plugins
// and connected servers would only make every answer slower.
var off = []string{"shell_tool", "unified_exec", "apps", "plugins", "multi_agent", "image_generation", "view_image", "computer_use", "browser_use",
	"browser_use_external", "in_app_browser", "goals", "skill_search", "tool_suggest", "sleep_tool", "workspace_dependencies", "hooks", "shell_snapshot", "personality"}

type message struct {
	ID     *int            `json:"id,omitempty"`
	Method string          `json:"method,omitempty"`
	Params json.RawMessage `json:"params,omitempty"`
	Result json.RawMessage `json:"result,omitempty"`
	Error  *struct {
		Message string `json:"message"`
	} `json:"error,omitempty"`
}

// Client is one running app-server. Its session stays open between requests.
type Client struct {
	in      io.WriteCloser
	stop    func()
	writing sync.Mutex
	mu      sync.Mutex
	seq     int
	pending map[int]chan message
	turns   map[string]chan message // by thread
	done    chan struct{}
}

// Find returns the Codex program of this user, or an error that says what to do.
func Find() (string, error) {
	name := "codex"
	home, _ := os.UserHomeDir()
	places := []string{filepath.Join(home, ".local", "bin"), filepath.Join(home, ".codex", "packages", "standalone", "current", "bin")}
	if runtime.GOOS == "windows" {
		name = "codex.exe"
		places = append(places, filepath.Join(os.Getenv("LOCALAPPDATA"), "Programs", "OpenAI", "Codex", "bin"))
	} else {
		places = append(places, "/opt/homebrew/bin", "/usr/local/bin", "/Applications/Codex.app/Contents/Resources")
	}
	for _, dir := range places {
		if info, err := os.Stat(filepath.Join(dir, name)); err == nil && !info.IsDir() {
			return filepath.Join(dir, name), nil
		}
	}
	if path, err := exec.LookPath(name); err == nil {
		return path, nil
	}
	return "", errors.New("Codex is not installed: install it and run codex login")
}

// Start opens a session. It ends with ctx or Close.
func Start(ctx context.Context, path string) (*Client, error) {
	args := []string{"app-server", "--stdio", "-c", `model_provider="openai"`, "-c", `web_search="disabled"`, "-c", "mcp_servers={}"}
	for _, name := range off {
		args = append(args, "-c", "features."+name+"=false")
	}
	cmd := exec.CommandContext(ctx, path, args...)
	cmd.Dir = os.TempDir()
	hideWindow(cmd)
	in, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	out, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	c := newClient(in, out, func() { _ = cmd.Process.Kill(); _ = cmd.Wait() })
	if err := c.hello(ctx); err != nil {
		c.Close()
		return nil, err
	}
	return c, nil
}

func newClient(in io.WriteCloser, out io.Reader, stop func()) *Client {
	c := &Client{in: in, stop: stop, pending: map[int]chan message{}, turns: map[string]chan message{}, done: make(chan struct{})}
	go c.read(out)
	return c
}

func (c *Client) read(out io.Reader) {
	defer close(c.done)
	lines := bufio.NewReaderSize(out, 1<<16)
	for {
		line, err := lines.ReadBytes('\n')
		var m message
		if json.Unmarshal(line, &m) == nil {
			c.dispatch(m)
		}
		if err != nil {
			return
		}
	}
}

func (c *Client) dispatch(m message) {
	if m.Method == "" {
		if m.ID == nil {
			return
		}
		c.mu.Lock()
		waiting := c.pending[*m.ID]
		delete(c.pending, *m.ID)
		c.mu.Unlock()
		if waiting != nil {
			waiting <- m
		}
		return
	}
	if m.ID != nil {
		// The model gets no tools here, so nothing it may ask for is allowed.
		// Reading goes on meanwhile, or both sides could wait for each other.
		go c.send(map[string]any{"id": *m.ID, "error": map[string]any{"code": -32601, "message": "Unsupported request"}})
		return
	}
	var p struct {
		ThreadID string `json:"threadId"`
	}
	_ = json.Unmarshal(m.Params, &p)
	c.mu.Lock()
	turn := c.turns[p.ThreadID]
	c.mu.Unlock()
	if turn != nil {
		select {
		case turn <- m:
		case <-c.done:
		}
	}
}

func (c *Client) send(v any) error {
	raw, err := json.Marshal(v)
	if err != nil {
		return err
	}
	c.writing.Lock()
	defer c.writing.Unlock()
	_, err = c.in.Write(append(raw, '\n'))
	return err
}

func (c *Client) request(ctx context.Context, method string, params, result any) error {
	answer := make(chan message, 1)
	c.mu.Lock()
	c.seq++
	id := c.seq
	c.pending[id] = answer
	c.mu.Unlock()
	defer func() { c.mu.Lock(); delete(c.pending, id); c.mu.Unlock() }()
	if err := c.send(map[string]any{"id": id, "method": method, "params": params}); err != nil {
		return err
	}
	timer := time.NewTimer(30 * time.Second)
	defer timer.Stop()
	select {
	case m := <-answer:
		if m.Error != nil {
			return fmt.Errorf("codex %s: %s", method, m.Error.Message)
		}
		if result == nil {
			return nil
		}
		return json.Unmarshal(m.Result, result)
	case <-c.done:
		return errors.New("Codex stopped")
	case <-timer.C:
		return fmt.Errorf("codex %s: no answer", method)
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (c *Client) hello(ctx context.Context) error {
	if err := c.request(ctx, "initialize", map[string]any{
		"clientInfo":   map[string]any{"name": "dotway", "title": "Dotway", "version": "2"},
		"capabilities": map[string]any{"experimentalApi": true},
	}, nil); err != nil {
		return err
	}
	if err := c.send(map[string]any{"method": "initialized", "params": map[string]any{}}); err != nil {
		return err
	}
	var who struct {
		Account *struct {
			Type string `json:"type"`
		} `json:"account"`
	}
	if err := c.request(ctx, "account/read", map[string]any{"refreshToken": false}, &who); err != nil {
		return err
	}
	if who.Account == nil || who.Account.Type != "chatgpt" {
		return errors.New("Codex is not signed in with ChatGPT: run codex login")
	}
	return nil
}

// Models lists the models of this account that can see pictures.
func (c *Client) Models(ctx context.Context) ([]string, error) {
	var list struct {
		Data []struct {
			Model           string   `json:"model"`
			Hidden          bool     `json:"hidden"`
			InputModalities []string `json:"inputModalities"`
		} `json:"data"`
	}
	if err := c.request(ctx, "model/list", map[string]any{}, &list); err != nil {
		return nil, err
	}
	var names []string
	for _, m := range list.Data {
		if !m.Hidden && slices.Contains(m.InputModalities, "image") {
			names = append(names, m.Model)
		}
	}
	return names, nil
}

// Thread starts a conversation. Codex keeps no copy of it on disk.
func (c *Client) Thread(ctx context.Context, model, instructions string) (string, error) {
	var r struct {
		Thread struct {
			ID string `json:"id"`
		} `json:"thread"`
	}
	err := c.request(ctx, "thread/start", map[string]any{
		"model": model, "modelProvider": "openai", "ephemeral": true, "cwd": os.TempDir(), "sandbox": "read-only",
		"approvalPolicy": "never", "environments": []any{}, "baseInstructions": instructions,
	}, &r)
	return r.Thread.ID, err
}

// Ask sends a picture and a text. more gets every piece of the answer as it
// arrives. A cancelled ctx also stops the model.
func (c *Client) Ask(ctx context.Context, thread, effort, image, text string, more func(piece string)) (string, error) {
	events := make(chan message, 256)
	c.mu.Lock()
	if c.turns[thread] != nil {
		c.mu.Unlock()
		return "", errors.New("this conversation is still answering")
	}
	c.turns[thread] = events
	c.mu.Unlock()
	defer func() { c.mu.Lock(); delete(c.turns, thread); c.mu.Unlock() }()
	input := []any{}
	if image != "" {
		input = append(input, map[string]any{"type": "image", "url": image})
	}
	input = append(input, map[string]any{"type": "text", "text": text, "text_elements": []any{}})
	var started struct {
		Turn struct {
			ID string `json:"id"`
		} `json:"turn"`
	}
	if err := c.request(ctx, "turn/start", map[string]any{"threadId": thread, "effort": effort, "input": input}, &started); err != nil {
		return "", err
	}
	answer := ""
	for {
		select {
		case m := <-events:
			var p struct {
				Delta     string `json:"delta"`
				WillRetry bool   `json:"willRetry"`
				Error     *struct {
					Message string `json:"message"`
				} `json:"error"`
				Item *struct {
					Type string `json:"type"`
					Text string `json:"text"`
				} `json:"item"`
				Turn *struct {
					ID     string `json:"id"`
					Status string `json:"status"`
					Error  *struct {
						Message string `json:"message"`
					} `json:"error"`
				} `json:"turn"`
			}
			if json.Unmarshal(m.Params, &p) != nil || p.Turn != nil && p.Turn.ID != started.Turn.ID {
				continue
			}
			switch m.Method {
			case "item/completed":
				// The text is whole now, some time before the turn ends.
				if p.Item != nil && p.Item.Type == "agentMessage" && more != nil {
					more("\n")
				}
			case "item/agentMessage/delta":
				answer += p.Delta
				if more != nil {
					more(p.Delta)
				}
			case "error":
				if !p.WillRetry && p.Error != nil {
					return answer, errors.New(p.Error.Message)
				}
			case "turn/completed":
				if p.Turn == nil || p.Turn.Status != "completed" {
					if p.Turn != nil && p.Turn.Error != nil {
						return answer, errors.New(p.Turn.Error.Message)
					}
					return answer, errors.New("the model was interrupted")
				}
				return answer, nil
			}
		case <-c.done:
			return answer, errors.New("Codex stopped")
		case <-ctx.Done():
			quit, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			_ = c.request(quit, "turn/interrupt", map[string]any{"threadId": thread, "turnId": started.Turn.ID}, nil)
			cancel()
			return answer, ctx.Err()
		}
	}
}

// Close ends the session and its process.
func (c *Client) Close() {
	_ = c.in.Close()
	c.stop()
}
