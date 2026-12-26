package computer

import "testing"

func TestPasswordManagersStayHidden(t *testing.T) {
	for _, name := range []string{"1Password.exe", "Bitwarden.exe", "bitwarden", "KeePass.exe", "keepassxc", "KeePassXC.exe", "Proton Pass.exe", "ProtonPass.exe", "LastPass.exe", "Dashlane.exe"} {
		if !passwordManager(name) {
			t.Errorf("%s would be shown", name)
		}
	}
	for _, name := range []string{"", "msedge.exe", "notepad.exe", "password-generator", "pass"} {
		if passwordManager(name) {
			t.Errorf("%s was hidden", name)
		}
	}
	t.Setenv("DOTWAY_SHOW_PASSWORD_MANAGERS", "1")
	if passwordManager("1Password.exe") {
		t.Error("the owner cannot turn it off")
	}
}
