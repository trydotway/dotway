package main

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"strings"
	"time"
)

var errWebSandbox = errors.New("Dotway cannot open its window: this system does not let its page run in the sandbox of WebKitGTK. " +
	"The Dotway package (.deb) brings the AppArmor profile that Ubuntu needs for it (/etc/apparmor.d/dotway-desktop); installing it takes an administrator. " +
	"Do not turn AppArmor or the sandbox off. The Agent works without this window: dotway status, dotway computer-use screen, dotway computer-use input")

// bubblewrap is the program that WebKitGTK uses for its sandbox.
var bubblewrap = "/usr/bin/bwrap"

// webSandbox tries what WebKitGTK does first. WebKitGTK itself ends the whole
// program with a trap when that is refused, and the person sees nothing.
func webSandbox(ctx context.Context) error {
	if _, err := os.Stat(bubblewrap); err != nil {
		return nil // WebKitGTK reports a missing one itself
	}
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, bubblewrap, "--unshare-user", "--unshare-pid", "--ro-bind", "/", "/", "--proc", "/proc", "/bin/true").CombinedOutput()
	if err == nil || ctx.Err() != nil {
		return nil
	}
	text := string(out)
	if strings.Contains(text, "uid map") || strings.Contains(text, "user namespace") || strings.Contains(text, "Permission denied") || strings.Contains(text, "Operation not permitted") {
		return errWebSandbox
	}
	return nil
}

func checkWebSandbox() error {
	err := webSandbox(context.Background())
	if err != nil {
		if notify, lookErr := exec.LookPath("notify-send"); lookErr == nil {
			_ = exec.Command(notify, "--app-name=Dotway", "Dotway", err.Error()).Run()
		}
	}
	return err
}
