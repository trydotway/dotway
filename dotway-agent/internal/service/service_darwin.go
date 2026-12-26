//go:build darwin

package service

import (
	"context"
	"errors"
	"fmt"
	"html"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

const launchdLabel = "dev.dotway.agent"

func launchdPath() (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, "Library", "LaunchAgents", launchdLabel+".plist"), nil
}

func launchdDomain() string {
	return fmt.Sprintf("gui/%d", os.Getuid())
}

func renderLaunchd(c Config) []byte {
	args := append([]string{c.BinaryPath}, c.ServiceArgs()...)
	argXML := make([]string, 0, len(args))
	for _, arg := range args {
		argXML = append(argXML, "<string>"+html.EscapeString(arg)+"</string>")
	}
	lines := []string{
		"<?xml version=\"1.0\" encoding=\"UTF-8\"?>",
		"<!DOCTYPE plist PUBLIC \"-//Apple//DTD PLIST 1.0//EN\" \"http://www.apple.com/DTDs/PropertyList-1.0.dtd\">",
		"<plist version=\"1.0\">",
		"<dict>",
		"<key>Label</key><string>" + launchdLabel + "</string>",
		"<key>ProgramArguments</key><array>" + strings.Join(argXML, "") + "</array>",
		"<key>RunAtLoad</key><true/>",
		"<key>KeepAlive</key><dict><key>SuccessfulExit</key><false/></dict>",
		"<key>ProcessType</key><string>Background</string>",
		"<key>ThrottleInterval</key><integer>5</integer>",
		"<key>StandardOutPath</key><string>" + html.EscapeString(filepath.Join(c.StateDir, "agent.log")) + "</string>",
		"<key>StandardErrorPath</key><string>" + html.EscapeString(filepath.Join(c.StateDir, "agent.err.log")) + "</string>",
		"</dict>",
		"</plist>",
		"",
	}
	return []byte(strings.Join(lines, string([]byte{10})))
}

func launchctl(args ...string) error {
	command := exec.Command("launchctl", args...)
	command.Stdout, command.Stderr = Output, Errors
	return command.Run()
}

func runManaged(_ string, run func(context.Context) error) error { return run(context.Background()) }

func preflightInstall() error { return nil }

func available() error { return nil }

func install(c Config) error {
	path, err := launchdPath()
	if err != nil {
		return err
	}
	if err = os.MkdirAll(c.StateDir, 0o700); err != nil {
		return err
	}
	if err = atomicWrite(path, renderLaunchd(c), 0o600); err != nil {
		return err
	}
	_ = launchctl("bootout", launchdDomain(), path)
	// launchd removes the former job in the background and refuses a new one
	// with the same label until it is gone.
	for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(250 * time.Millisecond) {
		if err = launchctl("bootstrap", launchdDomain(), path); err == nil || launchdLoaded() {
			break
		}
		if time.Now().After(deadline) {
			return err
		}
	}
	return launchctl("enable", launchdDomain()+"/"+launchdLabel)
}

func launchdLoaded() bool {
	return exec.Command("launchctl", "print", launchdDomain()+"/"+launchdLabel).Run() == nil
}

func start() error {
	path, err := launchdPath()
	if err != nil {
		return err
	}
	if _, err = os.Stat(path); err != nil {
		return err
	}
	if !launchdLoaded() {
		if err = launchctl("bootstrap", launchdDomain(), path); err != nil && !launchdLoaded() {
			return err
		}
		if err = launchctl("enable", launchdDomain()+"/"+launchdLabel); err != nil {
			return err
		}
	}
	return launchctl("kickstart", "-k", launchdDomain()+"/"+launchdLabel)
}

func stop() error {
	path, err := launchdPath()
	if err != nil {
		return err
	}
	err = launchctl("bootout", launchdDomain(), path)
	if err != nil && !launchdLoaded() {
		return nil
	}
	return err
}

func uninstall() error {
	path, err := launchdPath()
	if err != nil {
		return err
	}
	_ = launchctl("bootout", launchdDomain(), path)
	if err = os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}

func status() (Status, error) {
	path, err := launchdPath()
	if err != nil {
		return Status{}, err
	}
	_, statErr := os.Stat(path)
	installed := statErr == nil
	command := exec.Command("launchctl", "print", launchdDomain()+"/"+launchdLabel)
	output, runErr := command.CombinedOutput()
	running := runErr == nil && strings.Contains(string(output), "state = running")
	return Status{
		Installed: installed, Enabled: installed, Running: running,
		Manager: "launchd", Detail: strings.TrimSpace(string(output)),
	}, nil
}
