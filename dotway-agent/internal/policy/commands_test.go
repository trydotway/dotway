package policy

import "testing"

func check(t *testing.T, shell string, allowed bool, commands ...string) {
	t.Helper()
	m := testManager(t)
	for _, command := range commands {
		if err := m.CheckCommandForShell(command, shell); (err == nil) != allowed {
			t.Errorf("%s: %q allowed=%v, want %v (%v)", shell, command, err == nil, allowed, err)
		}
	}
}

func TestEverydayPOSIXCommandsPass(t *testing.T) {
	check(t, "/bin/bash", true,
		"find . -name '*.go' -newer go.mod", "find . -type f | head", "find . -name x -exec grep -l foo {} +",
		`find . -name '*.tmp' -exec rm {} \;`, "find . -name '*.tmp' -delete",
		"git ls-files | xargs grep -n foo", "git ls-files -z | xargs -0 -n 20 wc -l", "ls | xargs -I{} echo {}", "ls | xargs",
	)
}

func TestIndirectCommandsStayInspected(t *testing.T) {
	check(t, "/bin/bash", false,
		"find . -exec sudo ls {} +", "find . -exec sh -c 'sudo ls' ';'", "find . -exec env sudo ls ';'", "find . -execdir {} ';'",
		"find . $X", `find . "$(echo -exec)" sudo`, "find . -name a -exec cat {} + -exec sudo ls {} +", "find . -exec",
		"echo sudo | xargs env", "echo ls | xargs sudo", "echo 'sudo ls' | xargs -I{} sh -c '{}'", "echo a | xargs -I sudo sudo",
		"echo a | xargs --arg-file=x ls", "echo a | xargs $X", "echo a | xargs bash", "sudo find .",
	)
}

func TestEverydayWindowsCommandsPass(t *testing.T) {
	check(t, "powershell.exe", true,
		`"pid $($p.Id) $($list[0].Name)"`, `foreach($f in $r){ "== $($f.Name)" }`, "git init", "npm init -y; git init .", "dotnet format --verify-no-changes",
		"go mod init example.com/x", "Get-ChildItem | Format-Table -AutoSize",
	)
	check(t, "cmd.exe", true, "git init", "npm.cmd init -y")
}

func TestWindowsRulesStillHold(t *testing.T) {
	check(t, "powershell.exe", false,
		`"$(Get-Date)"`, `"$(sudo ls)"`, `"$($x.Run())"`, `"$($x.Id; sudo ls)"`, `$(iex $a)`, `Start-Process notepad`, "iex $a",
		"format c:", "init 6", "git init; format c:", "dotnet format; dotnet; format c:", "dotnet format format", "git\nformat c:", "echo git;format c:",
		"net user", "git net", "reg add HKCU\\x", "& format c:",
	)
	check(t, "cmd.exe", false, "format c:", "git init & format c:", "net user")
}
