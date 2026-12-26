package computer

import "testing"

func TestStoreContent(t *testing.T) {
	calculator := storeWindow{
		frameClass: "ApplicationFrameWindow", framePath: `C:\Windows\System32\ApplicationFrameHost.exe`,
		innerClass: "Windows.UI.Core.CoreWindow", innerPath: `C:\Program Files\WindowsApps\Microsoft.WindowsCalculator_11.2_x64__8wekyb3d8bbwe\CalculatorApp.exe`,
		samePID: true, system: `C:\WINDOWS`, programs: `C:\Program Files`,
	}
	if !calculator.content() || (storeWindow{}).content() {
		t.Fatal("Calculator is the content of its frame, and no evidence is no approval")
	}
	settings := calculator
	if settings.innerPath = `C:\Windows\ImmersiveControlPanel\SystemSettings.exe`; !settings.content() {
		t.Fatal("Settings is an ordinary app of the owner")
	}
	for name, change := range map[string]func(*storeWindow){
		"another frame":           func(s *storeWindow) { s.frameClass = "Notepad" },
		"a host of the same name": func(s *storeWindow) { s.framePath = `C:\Users\me\ApplicationFrameHost.exe` },
		"no path of the host":     func(s *storeWindow) { s.framePath = "" },
		"an ordinary child":       func(s *storeWindow) { s.innerClass = "Intermediate D3D Window" },
		"another process inside":  func(s *storeWindow) { s.samePID = false },
		"no path of the app":      func(s *storeWindow) { s.innerPath = "" },
		"a copy of Settings":      func(s *storeWindow) { s.innerPath = `C:\Users\me\ImmersiveControlPanel\SystemSettings.exe` },
		"a part of Windows":       func(s *storeWindow) { s.innerPath = `C:\Windows\SystemApps\X_cw5n1h2txyewy\X.exe` },
		"Windows Security": func(s *storeWindow) {
			s.innerPath = `C:\Program Files\WindowsApps\Microsoft.SecHealthUI_1000_x64__8wekyb3d8bbwe\SecHealthUI.exe`
		},
		"a program of the user":      func(s *storeWindow) { s.innerPath = `C:\Users\me\WindowsApps\a.exe` },
		"a way out of the folder":    func(s *storeWindow) { s.innerPath = `C:\Program Files\WindowsApps\..\a.exe` },
		"an unknown Windows folder":  func(s *storeWindow) { s.system = "" },
		"an unknown Programs folder": func(s *storeWindow) { s.programs = "" },
	} {
		s := calculator
		if change(&s); s.content() {
			t.Errorf("%s was taken for the content of a Store app", name)
		}
	}
}
