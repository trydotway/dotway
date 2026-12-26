package computer

import "testing"

func TestSameSemanticWindowOwnerElevated(t *testing.T) {
	approved := Window{PID: 42, ProcessName: "msedge.exe", ScopeID: "owner-scope", WindowID: "owner-window", RootOwnerID: "root", Bounds: Bounds{Width: 900, Height: 700}, Elevated: true, Controllable: true}
	if !SameSemanticWindow(approved, approved) {
		t.Fatal("the same owner-authorized elevated window was denied")
	}
	other := approved
	other.Elevated = false
	if SameSemanticWindow(approved, other) {
		t.Fatal("elevation changed under the same window identity")
	}
	other = approved
	other.Controllable = false
	if SameSemanticWindow(approved, other) {
		t.Fatal("uncontrollable window must stay denied")
	}
	other = approved
	other.PID++
	if SameSemanticWindow(approved, other) {
		t.Fatal("PID changed under the same window identity")
	}
}
