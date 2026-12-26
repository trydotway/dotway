package main

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"os/user"
	"runtime"
	"strings"
	"time"

	"dotway.dev/agent/internal/browser"
	"dotway.dev/agent/internal/cliui"
)

// hasDesktop is false for SSH sessions and Linux machines without a display.
func hasDesktop(getenv func(string) string) bool {
	return browser.HasScreen(runtime.GOOS, getenv)
}

func (c *cli) browserDir() string { return browser.Dir(c.store.Home) }

// openBrowser shows a page on this computer. The caller prints the link too,
// because nothing here can prove that a page appeared.
func (c *cli) openBrowser(raw string) error {
	if os.Getenv("DOTWAY_NO_BROWSER") == "1" {
		return browser.ErrNoScreen
	}
	link, err := safeLink(raw)
	if err != nil {
		return err
	}
	return browser.Open(link, c.browserDir())
}

// installBrowser gets a browser for a computer that has a screen but no
// browser, then opens the page. The text of the running step shows how far
// the download is and returns to waiting when it ends either way.
func (c *cli) installBrowser(ctx context.Context, show func(string), link, waiting string) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Minute)
	defer cancel()
	err := browser.Install(ctx, c.browserDir(), func(percent int) {
		show(trf("Downloading a browser… %d%%", percent))
	})
	if ctx.Err() == nil {
		show(waiting)
	}
	if err == nil && ctx.Err() == nil {
		_ = c.openBrowser(link)
	}
}

// showPage is for commands that only open a page.
func (c *cli) showPage(link string) {
	c.term.Println(link)
	if !errors.Is(c.openBrowser(link), browser.ErrNoBrowser) || !browser.CanInstall() {
		return
	}
	progress := cliui.NewProgress(c.term)
	defer progress.Close()
	waiting := tr("Downloading a browser…")
	progress.Start(waiting)
	c.installBrowser(c.ctx, progress.Update, link, waiting)
}

// linger tells whether systemd keeps this user's services after sign-out.
// known is false where that question does not apply.
func linger() (enabled, known bool) {
	if runtime.GOOS != "linux" {
		return false, false
	}
	current, err := user.Current()
	if err != nil {
		return false, false
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	raw, err := exec.CommandContext(ctx, "loginctl", "show-user", current.Username, "--property=Linger", "--value").Output()
	if err != nil {
		return false, false
	}
	return strings.TrimSpace(string(raw)) == "yes", true
}

func lingerCommand() string { return "loginctl enable-linger" }

// stayOnAfterSignOut keeps Dotway running on a server when its user signs
// out. That is what "up" promises, so it does not ask.
func (c *cli) stayOnAfterSignOut() {
	enabled, known := linger()
	if !known || enabled || hasDesktop(os.Getenv) {
		return
	}
	ctx, cancel := context.WithTimeout(c.ctx, 15*time.Second)
	defer cancel()
	if exec.CommandContext(ctx, "loginctl", "--no-ask-password", "enable-linger").Run() == nil {
		return
	}
	t := c.term
	t.Println("")
	t.Println(t.Paint(cliui.Warn, "!") + " " + tr("This server stops Dotway when you sign out."))
	t.Println("  " + trf("To keep it running: %s", t.Paint(cliui.Brand, "sudo loginctl enable-linger $USER")))
}
