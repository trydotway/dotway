package computer

import (
	"context"
	"os"
	"strings"
	"testing"
	"unsafe"

	"golang.org/x/sys/windows"
)

func TestWindowsOwnerAuthorityPolicy(t *testing.T) {
	agent := windowsOwnerAuthority{sid: "S-1-5-21-1000", session: 1, integrity: 0x3000, elevated: true}
	for name, tc := range map[string]struct {
		change func(*windowsOwnerAuthority, *windowsOwnerAuthority)
		allow  bool
	}{
		"same owner, elevated":          {allow: true},
		"same owner, medium target":     {change: func(_, target *windowsOwnerAuthority) { target.integrity, target.elevated = 0x2000, false }, allow: true},
		"same owner, low target":        {change: func(_, target *windowsOwnerAuthority) { target.integrity, target.elevated = 0x1000, false }, allow: true},
		"other user":                    {change: func(_, target *windowsOwnerAuthority) { target.sid = "S-1-5-21-other" }},
		"other interactive session":     {change: func(_, target *windowsOwnerAuthority) { target.session = 2 }},
		"target integrity higher":       {change: func(_, target *windowsOwnerAuthority) { target.integrity = 0x4000 }},
		"agent medium, target high":     {change: func(agent, _ *windowsOwnerAuthority) { agent.integrity, agent.elevated = 0x2000, false }},
		"agent not elevated":            {change: func(agent, _ *windowsOwnerAuthority) { agent.elevated = false }},
		"missing SID":                   {change: func(_, target *windowsOwnerAuthority) { target.sid = "" }},
		"SYSTEM identity is not owner":  {change: func(a, target *windowsOwnerAuthority) { a.sid, target.sid = "S-1-5-18", "S-1-5-18" }},
		"SYSTEM integrity is not owner": {change: func(a, target *windowsOwnerAuthority) { a.integrity, target.integrity = 0x4000, 0x4000 }},
		"unknown integrity":             {change: func(_, target *windowsOwnerAuthority) { target.integrity = 0 }},
		"no interactive session":        {change: func(agent, target *windowsOwnerAuthority) { agent.session, target.session = 0, 0 }},
	} {
		t.Run(name, func(t *testing.T) {
			a, target := agent, agent
			if tc.change != nil {
				tc.change(&a, &target)
			}
			if got := windowsOwnerCanControl(a, target); got != tc.allow {
				t.Fatalf("windowsOwnerCanControl=%v, want %v", got, tc.allow)
			}
		})
	}
}

// Only an explicitly approved Windows QA machine runs this read-only probe.
// It enumerates existing Edge windows and verifies their token identity; it
// does not click, type, capture pixels or request UAC elevation.
func TestNativeWindowsOwnerAuthorityEdge(t *testing.T) {
	if os.Getenv("DOTWAY_NATIVE_OWNER_AUTHORITY_QA") != "1" {
		t.Skip("opt-in native Owner Authority QA on an already authorized Windows device")
	}
	if err := (winDesktop{}).CheckCaptureSession(context.Background()); err != nil {
		t.Fatalf("interactive Default desktop guard: %v", err)
	}
	self, ok := localWindowsOwner()
	if !ok {
		t.Fatal("could not establish current Windows user authority")
	}
	var list topWindowList
	if ok, _, _ := enumWindows.Call(topWindowCallback, uintptr(unsafe.Pointer(&list))); ok == 0 || list.truncated {
		t.Fatal("could not enumerate bounded windows")
	}
	matches := 0
	for _, entry := range list.items {
		if !strings.EqualFold(windowsProcessName(entry.pid), "msedge.exe") {
			continue
		}
		w, err := describeWindowsWindow(entry.hwnd, true)
		if err != nil || w.ProcessName == "" {
			continue
		}
		matches++
		proc, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, entry.pid)
		if err != nil {
			t.Fatal(err)
		}
		var token windows.Token
		err = windows.OpenProcessToken(proc, windows.TOKEN_QUERY, &token)
		if err != nil {
			windows.CloseHandle(proc)
			t.Fatal(err)
		}
		target, ok := windowsAuthorityFromToken(entry.pid, token)
		token.Close()
		windows.CloseHandle(proc)
		if !ok {
			t.Fatal("Edge owner identity not established")
		}
		want := windowsOwnerCanControl(self, target)
		if w.Controllable != want {
			t.Fatalf("Edge %d elevated=%v controllable=%v, expected %v (owner token authorization)", entry.pid, w.Elevated, w.Controllable, want)
		}
	}
	if matches == 0 {
		t.Skip("no existing identifiable Edge top-level window")
	}
}
