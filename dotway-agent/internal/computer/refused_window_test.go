package computer

import (
	"testing"

	"golang.org/x/image/font/opentype"
)

func TestWindowRefusal(t *testing.T) {
	for _, c := range []struct {
		process                            string
		self, identified, elevated, author bool
		want                               string
		agent                              bool
	}{
		{"explorer.exe", false, true, false, true, "", false},
		{"StartMenuExperienceHost.exe", false, true, false, true, "", false},
		{"ShellExperienceHost.exe", false, true, false, true, "", false},
		{"cmd.exe", false, true, true, true, "", false},
		{"explorer.exe", false, true, true, false, RefusedAdministrator, false},
		{"UltraViewer_Desktop.exe", false, true, true, false, RefusedSystem, true},
		{"notepad.exe", false, true, false, false, RefusedOtherUser, false},
		{"", false, false, false, false, RefusedUnidentified, false},
		// Nothing below may become controllable, not even for an administrator.
		{"dotway.exe", false, true, true, true, RefusedDotway, false},
		{"dotway-agent.exe", false, true, false, true, RefusedDotway, false},
		{"anything.exe", true, true, false, true, RefusedDotway, false},
		{"consent.exe", false, true, true, true, RefusedSignIn, false},
		{"LogonUI.exe", false, true, true, true, RefusedSignIn, false},
		{"LockApp.exe", false, true, false, true, RefusedSignIn, false},
		{"CredentialUIBroker.exe", false, true, false, true, RefusedSignIn, false},
		{"KeePass.exe", false, true, false, true, RefusedPasswordManager, false},
	} {
		if got := windowRefusal(c.process, c.self, c.identified, c.elevated, c.agent, c.author); got != c.want {
			t.Errorf("%+v: %q", c, got)
		}
	}
}

func TestWindowsSystemPrograms(t *testing.T) {
	for name, want := range map[string]string{
		"cmd": "cmd", "CMD.exe": "cmd", "Command Prompt": "cmd", "Dấu nhắc lệnh": "cmd",
		"File Explorer": "explorer", "explorer": "explorer", "Task Manager": "taskmgr", "Windows PowerShell": "powershell",
	} {
		key := windowsSystemName(name)
		if _, ok := windowsSystemApps[key]; !ok || key != want {
			t.Errorf("%q: %q", name, key)
		}
	}
	for _, target := range windowsSystemNames {
		if _, ok := windowsSystemApps[target]; !ok {
			t.Errorf("%q has no program", target)
		}
	}
	for name, want := range map[string]string{"Desktop": "desktop", " taskbar ": "taskbar", "Docker Desktop": "", "": ""} {
		if got := windowsShellPlace(name); got != want {
			t.Errorf("%q: %q", name, got)
		}
	}
}

// The badge shows the words of the person, so every letter has to be there.
func TestBadgeShowsVietnameseTitles(t *testing.T) {
	brush, err := newBadge(96)
	if err != nil {
		t.Fatal(err)
	}
	const title = "Tạo đơn hàng, nhập kho, gửi báo cáo ẰằẤấỆệỘộỚớỮữỶỷỸỹĐđ"
	complete, err := titleFont()
	if err != nil {
		t.Fatal(err)
	}
	if shown := drawableTitle(brush.titleFace, title); hasLetters(complete, "ạơệ") && shown != title {
		t.Errorf("%q", shown)
	}
	// The built-in font is the last way: no boxes, but still words.
	plain, err := badgeFont()
	if err != nil {
		t.Fatal(err)
	}
	face, err := opentype.NewFace(plain, &opentype.FaceOptions{Size: 9, DPI: 96})
	if err != nil {
		t.Fatal(err)
	}
	if shown := drawableTitle(face, "Tạo đơn hàng 🙂"); shown != "Tao đơn hàng" && shown != "Tao đon hàng" && shown != "Tao don hàng" {
		t.Errorf("%q", shown)
	}
}
