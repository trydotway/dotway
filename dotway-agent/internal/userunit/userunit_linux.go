//go:build linux && !android

// Package userunit lets the systemd of the user run a program, as desktops do.
//
// The background Agent is a service of that systemd. A program that is its child
// gets SIGKILL together with it: an app that the AI opened, with what the person
// did not save, and also a "dotway up" that the AI runs, right after it stopped
// the old Agent and before it starts the new one. A child also gets no new
// privileges, and so no snap starts at all.
package userunit

import (
	"context"
	"crypto/rand"
	"errors"
	"os"
	"strings"
	"time"

	"github.com/godbus/dbus/v5"
)

var (
	// ErrNoManager means that nothing was started.
	ErrNoManager = errors.New("the systemd of this user cannot start the program")
	ErrFailed    = errors.New("the program ended with an error")
)

// Inside reports a program that belongs to a service of the user's systemd,
// such as a command of the background Agent.
func Inside() bool {
	raw, err := os.ReadFile("/proc/self/cgroup")
	return err == nil && serviceGroup(string(raw))
}

func serviceGroup(text string) bool {
	for _, line := range strings.Split(text, "\n") {
		if _, path, ok := strings.Cut(line, "::"); ok {
			return strings.Contains(path, "/user@") && strings.HasSuffix(path, ".service") && !strings.Contains(path, "/"+prefix)
		}
	}
	return false
}

type Program struct {
	Path        string
	Args        []string // without the program itself
	Env         []string
	Description string
}

const prefix = "dotway-app-"

type unitCommand struct {
	Path string
	Args []string
	Skip bool
}

type property struct {
	Name  string
	Value dbus.Variant
}

// Start returns once the program runs. It lives on its own then.
func Start(ctx context.Context, p Program) error {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	return run(ctx, append(p.properties(), property{"Type", dbus.MakeVariant("exec")}))
}

// Run returns when the program ended. Its output goes to a file that exists.
func Run(ctx context.Context, p Program, output string) error {
	return run(ctx, append(p.properties(), property{"Type", dbus.MakeVariant("oneshot")},
		property{"StandardOutputFileToAppend", dbus.MakeVariant(output)}, property{"StandardErrorFileToAppend", dbus.MakeVariant(output)}))
}

func run(ctx context.Context, properties []property) error {
	conn, err := dbus.ConnectSessionBus()
	if err != nil {
		return ErrNoManager
	}
	defer conn.Close()
	const manager = "org.freedesktop.systemd1.Manager"
	systemd := conn.Object("org.freedesktop.systemd1", "/org/freedesktop/systemd1")
	if err := conn.AddMatchSignalContext(ctx, dbus.WithMatchInterface(manager), dbus.WithMatchMember("JobRemoved")); err != nil {
		return ErrNoManager
	}
	signals := make(chan *dbus.Signal, 64)
	conn.Signal(signals)
	if err := systemd.CallWithContext(ctx, manager+".Subscribe", 0).Err; err != nil {
		return ErrNoManager
	}
	var job dbus.ObjectPath
	name := prefix + strings.ToLower(rand.Text()) + ".service"
	if err := systemd.CallWithContext(ctx, manager+".StartTransientUnit", 0, name, "fail", properties, []struct {
		Name       string
		Properties []property
	}{}).Store(&job); err != nil {
		return ErrNoManager
	}
	for {
		select {
		case signal, ok := <-signals:
			if !ok {
				return errors.New("the connection to systemd ended while the program started")
			}
			if len(signal.Body) != 4 || signal.Body[1] != job {
				continue
			}
			if signal.Body[3] != "done" {
				return ErrFailed
			}
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	}
}

func (p Program) properties() []property {
	command := unitCommand{Path: p.Path, Args: []string{p.Path}}
	for _, arg := range p.Args {
		command.Args = append(command.Args, strings.ReplaceAll(arg, "$", "$$")) // systemd puts variables in
	}
	env := []string{}
	for _, entry := range p.Env {
		switch name, _, _ := strings.Cut(entry, "="); name {
		// They name the service of the Agent, not this program.
		case "", "INVOCATION_ID", "JOURNAL_STREAM", "SYSTEMD_EXEC_PID", "MANAGERPID", "NOTIFY_SOCKET", "MEMORY_PRESSURE_WATCH", "MEMORY_PRESSURE_WRITE":
		default:
			env = append(env, entry)
		}
	}
	home, _ := os.UserHomeDir()
	return []property{
		{"Description", dbus.MakeVariant(p.Description)},
		{"CollectMode", dbus.MakeVariant("inactive-or-failed")},
		{"Slice", dbus.MakeVariant("app.slice")},
		{"WorkingDirectory", dbus.MakeVariant("-" + home)},
		{"Environment", dbus.MakeVariant(env)},
		{"ExecStart", dbus.MakeVariant([]unitCommand{command})},
	}
}
