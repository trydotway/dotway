package computer

import (
	"os"
	"strings"
)

// Programs whose windows show passwords. Their windows are black in every
// picture and take no input. DOTWAY_SHOW_PASSWORD_MANAGERS=1 on the computer
// itself turns this off.
var passwordManagers = []string{"1password", "bitwarden", "keepass", "keepassxc", "keepassx", "dashlane", "lastpass", "protonpass", "enpass", "nordpass"}

func passwordManager(process string) bool {
	name := strings.ToLower(strings.TrimSpace(process))
	name = strings.TrimSuffix(strings.TrimSuffix(name, ".exe"), ".app")
	name = strings.NewReplacer(" ", "", "-", "", "_", "").Replace(name)
	for _, manager := range passwordManagers {
		if name == manager {
			return os.Getenv("DOTWAY_SHOW_PASSWORD_MANAGERS") != "1"
		}
	}
	return false
}
