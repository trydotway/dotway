package computer

import (
	"context"
	"strings"
)

// SystemApps opens the programs that are part of the system itself. They have
// no installed-app registration, and some computers have no shortcut either.
type SystemApps interface {
	// OpenSystem starts the program and returns its scope. ErrAppNotFound
	// means that name is no such program and nothing was started.
	OpenSystem(ctx context.Context, name string, allow func(string) bool) (string, error)
}

// ShellDesktop is implemented where the desktop, the taskbar and the shortcuts
// of the system may be used like any other window.
type ShellDesktop interface{ ControlsShell() bool }

type windowsSystemApp struct {
	path   string // below %SystemRoot%
	window string // executable whose window appears
}

var windowsSystemApps = map[string]windowsSystemApp{
	"cmd":              {`System32\cmd.exe`, "cmd"},
	"powershell":       {`System32\WindowsPowerShell\v1.0\powershell.exe`, "powershell"},
	"explorer":         {`explorer.exe`, "explorer"},
	"taskmgr":          {`System32\Taskmgr.exe`, "taskmgr"},
	"regedit":          {`regedit.exe`, "regedit"},
	"control":          {`System32\control.exe`, "explorer"},
	"notepad":          {`System32\notepad.exe`, "notepad"},
	"mspaint":          {`System32\mspaint.exe`, "mspaint"},
	"calc":             {`System32\calc.exe`, "calc"},
	"mmc":              {`System32\mmc.exe`, "mmc"},
	"resmon":           {`System32\resmon.exe`, "perfmon"},
	"msinfo32":         {`System32\msinfo32.exe`, "msinfo32"},
	"charmap":          {`System32\charmap.exe`, "charmap"},
	"snippingtool":     {`System32\SnippingTool.exe`, "snippingtool"},
	"mstsc":            {`System32\mstsc.exe`, "mstsc"},
	"osk":              {`System32\osk.exe`, "osk"},
	"magnify":          {`System32\Magnify.exe`, "magnify"},
	"cleanmgr":         {`System32\cleanmgr.exe`, "cleanmgr"},
	"dxdiag":           {`System32\dxdiag.exe`, "dxdiag"},
	"optionalfeatures": {`System32\OptionalFeatures.exe`, "optionalfeatures"},
}

// The names people use for them, in English and Vietnamese.
var windowsSystemNames = map[string]string{
	"command prompt": "cmd", "command line": "cmd", "dấu nhắc lệnh": "cmd",
	"windows powershell": "powershell",
	"file explorer":      "explorer", "windows explorer": "explorer", "this pc": "explorer", "my computer": "explorer",
	"task manager": "taskmgr", "trình quản lý tác vụ": "taskmgr", "quản lý tác vụ": "taskmgr",
	"registry editor": "regedit",
	"control panel":   "control", "bảng điều khiển": "control",
	"paint": "mspaint", "calculator": "calc", "máy tính": "calc",
	"remote desktop connection": "mstsc", "remote desktop": "mstsc",
	"character map": "charmap", "system information": "msinfo32", "resource monitor": "resmon",
	"on-screen keyboard": "osk", "magnifier": "magnify", "disk cleanup": "cleanmgr",
}

func windowsSystemName(app string) string {
	name := strings.TrimSuffix(strings.ToLower(strings.TrimSpace(app)), ".exe")
	if known, ok := windowsSystemNames[name]; ok {
		return known
	}
	return name
}

// windowsShellPlace names the two parts of the shell that are no application.
func windowsShellPlace(app string) string {
	switch strings.ToLower(strings.TrimSpace(app)) {
	case "desktop", "show desktop", "windows desktop", "màn hình nền", "màn hình chính":
		return "desktop"
	case "taskbar", "thanh tác vụ":
		return "taskbar"
	}
	return ""
}

// ConsoleHost tells whether a window can show a console program. Windows gives
// a console to the terminal the person chose, not to the program itself.
func ConsoleHost(process string) bool {
	switch strings.ToLower(process) {
	case "windowsterminal.exe", "openconsole.exe", "conhost.exe":
		return true
	}
	return false
}

// ConsoleProgram tells whether this name opens a console window.
func ConsoleProgram(app string) bool {
	switch windowsSystemName(app) {
	case "cmd", "powershell", "pwsh":
		return true
	}
	return false
}

// SeveralWindows tells whether "open" means one more window even when the
// program has some already, as people expect from these.
func SeveralWindows(app string) bool {
	return ConsoleProgram(app) || windowsSystemName(app) == "explorer"
}

// ShellWindow tells whether w belongs to the part of the system that starts
// programs: File Explorer, the desktop, the taskbar, Run, Start and search.
// What opens from there is what the caller wanted.
func ShellWindow(w Window) bool {
	switch strings.ToLower(w.ProcessName) {
	case "explorer.exe", "startmenuexperiencehost.exe", "shellexperiencehost.exe", "searchhost.exe", "searchapp.exe":
		return w.Controllable
	}
	return false
}
