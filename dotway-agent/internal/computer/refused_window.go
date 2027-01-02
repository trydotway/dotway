package computer

import "fmt"

// Why a window takes no input. The reasons stay few, so that a caller can act
// on them: some need the person at the computer, others only another window.
const (
	RefusedDotway          = "dotway"
	RefusedSignIn          = "sign_in_or_consent"
	RefusedPasswordManager = "password_manager"
	RefusedAdministrator   = "administrator"
	RefusedSystem          = "system"
	RefusedOtherUser       = "other_user"
	RefusedUnidentified    = "unidentified"
)

var refusedText = map[string]string{
	RefusedDotway:          "it is Dotway itself, whose switches only a person uses; open the app you need, which brings that to the front",
	RefusedSignIn:          "Windows asks for a sign-in or for an administrator there, and only a person at the computer can answer",
	RefusedPasswordManager: "it is a password manager",
	RefusedAdministrator:   "it runs as administrator and Dotway does not; open the app you need, or start Dotway as administrator",
	RefusedSystem:          "it has more rights than any program of the owner, like a service for remote support; open the app you need, which brings that to the front",
	RefusedOtherUser:       "it belongs to another user or session",
	RefusedUnidentified:    "Windows does not tell which program it belongs to",
}

// WindowRefusedError is ErrUncontrollableWindow with its reason.
type WindowRefusedError struct{ Reason, Process string }

func (e *WindowRefusedError) Error() string {
	name := e.Process
	if name == "" {
		name = "an unknown program"
	}
	return fmt.Sprintf("UNCONTROLLABLE_WINDOW: the window in front (%s) cannot be controlled: %s", name, refusedText[e.Reason])
}

func (e *WindowRefusedError) Unwrap() error { return ErrUncontrollableWindow }

// Refused is the error for a window that is not controllable.
func Refused(w Window) error {
	if refusedText[w.Refusal] == "" {
		return ErrUncontrollableWindow
	}
	return &WindowRefusedError{Reason: w.Refusal, Process: w.ProcessName}
}

// windowRefusal decides from facts about a window's program. The desktop, the
// taskbar, File Explorer and the Start menu are ordinary windows of the owner
// (owner decision, 26 December 2026): an AI with Computer Use may also start
// processes, so refusing them protected nothing.
func windowRefusal(process string, self, identified, elevated, agentElevated, ownerAuthorized bool) string {
	switch {
	case self || dotwayProcessName(process):
		return RefusedDotway
	case windowsProtectedName(process):
		return RefusedSignIn
	case passwordManager(process):
		return RefusedPasswordManager
	case ownerAuthorized:
		return ""
	case elevated && agentElevated:
		return RefusedSystem
	case elevated:
		return RefusedAdministrator
	case !identified:
		return RefusedUnidentified
	default:
		return RefusedOtherUser
	}
}
