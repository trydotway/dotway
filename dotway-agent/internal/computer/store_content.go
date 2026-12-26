package computer

import "strings"

// storeWindow is native evidence about a window inside the frame of a Store
// app. Windows gives all those frames to one host and puts the window of the
// app inside, so frame and content always belong to two processes. The zero
// value denies: a query that fails leaves its field empty.
type storeWindow struct {
	frameClass, framePath string
	innerClass, innerPath string // the direct child of the frame
	samePID               bool   // the window in question belongs to the process of that child
	system, programs      string // %SystemRoot%, %ProgramFiles%
}

// content tells whether that window is the app itself. Names give no approval:
// the frame must be of the host in System32, and the app must come from the
// folder where only Windows installs packages, or be the Settings of Windows.
// Windows Security stays protected.
func (s storeWindow) content() bool {
	if s.system == "" || s.programs == "" || !s.samePID ||
		s.frameClass != "ApplicationFrameWindow" || s.innerClass != "Windows.UI.Core.CoreWindow" ||
		!strings.EqualFold(s.framePath, s.system+`\System32\ApplicationFrameHost.exe`) {
		return false
	}
	inner, folder := strings.ToLower(s.innerPath), strings.ToLower(s.programs+`\WindowsApps\`)
	if strings.EqualFold(s.innerPath, s.system+`\ImmersiveControlPanel\SystemSettings.exe`) {
		return true
	}
	return strings.HasPrefix(inner, folder) && !strings.Contains(inner, `\..`) &&
		!strings.HasPrefix(inner[len(folder):], "microsoft.sechealthui_")
}
