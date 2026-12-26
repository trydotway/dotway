package computer

import (
	"sync"
	"unsafe"

	"golang.org/x/sys/windows"
)

// windowsOwnerAuthority is evidence from Windows process tokens, not a
// preference supplied by the remote agent. Unknown facts deny access.
type windowsOwnerAuthority struct {
	sid       string
	session   uint32
	integrity uint32
	elevated  bool
}

// windowsOwnerCanControl enforces the desktop owner's existing OS authority.
// A high-integrity Agent can operate an app at or below its own level, but a
// medium Agent cannot cross UAC. Separate users, sessions and unidentified
// tokens never become controllable, even when they run the same executable.
func windowsOwnerCanControl(agent, target windowsOwnerAuthority) bool {
	// Service identities and SYSTEM integrity are not a signed-in device
	// owner's desktop authority, even if a service happens to run in session 1.
	switch agent.sid {
	case "S-1-5-18", "S-1-5-19", "S-1-5-20":
		return false
	}
	return agent.sid != "" && agent.sid == target.sid &&
		agent.session != 0 && agent.session == target.session &&
		agent.integrity != 0 && target.integrity != 0 &&
		agent.integrity <= 0x3000 && target.integrity <= agent.integrity &&
		(!target.elevated || agent.elevated)
}

// windowsTokenIntegrity reads the OS mandatory-integrity SID RID. A failure
// must not be interpreted as medium integrity or as an owner's permission.
func windowsTokenIntegrity(token windows.Token) (uint32, bool) {
	var needed uint32
	buf := make([]byte, 64)
	err := windows.GetTokenInformation(token, windows.TokenIntegrityLevel, &buf[0], uint32(len(buf)), &needed)
	if err == windows.ERROR_INSUFFICIENT_BUFFER {
		if needed < uint32(unsafe.Sizeof(windows.Tokenmandatorylabel{})) || needed > 4096 {
			return 0, false
		}
		buf = make([]byte, needed)
		err = windows.GetTokenInformation(token, windows.TokenIntegrityLevel, &buf[0], uint32(len(buf)), &needed)
	}
	if err != nil || needed < uint32(unsafe.Sizeof(windows.Tokenmandatorylabel{})) {
		return 0, false
	}
	label := (*windows.Tokenmandatorylabel)(unsafe.Pointer(&buf[0]))
	if label.Label.Sid == nil {
		return 0, false
	}
	count := label.Label.Sid.SubAuthorityCount()
	if count == 0 {
		return 0, false
	}
	rid := label.Label.Sid.SubAuthority(uint32(count - 1))
	return rid, rid != 0
}

func windowsAuthorityFromToken(pid uint32, token windows.Token) (windowsOwnerAuthority, bool) {
	user, err := token.GetTokenUser()
	if err != nil || user == nil || user.User.Sid == nil {
		return windowsOwnerAuthority{}, false
	}
	var session uint32
	if ok, _, _ := processIDToSessionID.Call(uintptr(pid), uintptr(unsafe.Pointer(&session))); ok == 0 || session == 0 {
		return windowsOwnerAuthority{}, false
	}
	integrity, ok := windowsTokenIntegrity(token)
	if !ok {
		return windowsOwnerAuthority{}, false
	}
	return windowsOwnerAuthority{
		sid: user.User.Sid.String(), session: session, integrity: integrity,
		elevated: token.IsElevated(),
	}, true
}

var localWindowsOwner = sync.OnceValues(func() (windowsOwnerAuthority, bool) {
	return windowsAuthorityFromToken(windows.GetCurrentProcessId(), windows.GetCurrentProcessToken())
})

func agentElevated() bool {
	self, ok := localWindowsOwner()
	return ok && self.elevated
}

// windowsOwnerAuthorizedTarget is only one part of Desktop Use authorization:
// local Computer Use permission, active Default desktop, live app scope and
// per-tool grants are independently checked elsewhere. Never use this to
// authorize the UAC/Winlogon secure desktop or password managers.
func windowsOwnerAuthorizedTarget(pid uint32, token windows.Token) bool {
	self, ok := localWindowsOwner()
	if !ok {
		return false
	}
	target, ok := windowsAuthorityFromToken(pid, token)
	return ok && windowsOwnerCanControl(self, target)
}
