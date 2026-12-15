package main

import (
	"reflect"
	"testing"
)

func TestAutostartArgumentsPreserveExplicitUATProfile(t *testing.T) {
	args := []string{
		"/usr/lib/dotway/dotway",
		"--server", "https://mcp-uat.trydotway.com",
		"--portal", "https://uat.trydotway.com",
		"--state-dir", "/home/example/.config/dotway/uat-agent",
	}
	want := append([]string{"--autostart"}, args[1:]...)
	got := autostartArguments(args)
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("login lost UAT configuration: got %#v, want %#v", got, want)
	}
	// Registration must own the argument slice instead of retaining os.Args.
	args[2] = "https://mcp-alternate.example.test"
	if !reflect.DeepEqual(got, want) {
		t.Fatal("autostart arguments alias mutable process arguments")
	}
	got[2] = "https://changed.example.test"
	if args[2] != "https://mcp-alternate.example.test" {
		t.Fatal("modifying registration arguments changed process arguments")
	}
}

func TestAutostartArgumentsLeaveQuotingToWails(t *testing.T) {
	args := []string{
		"/opt/Dotway App/dotway",
		"--agent", "/opt/Dotway App/dotway-agent",
		"--server=https://mcp-uat.trydotway.com",
		"--portal", "https://uat.trydotway.com",
		"--state-dir", "/home/example/QA profiles/quoted \"UAT\" 'profile'",
	}
	if got := autostartArguments(args); !reflect.DeepEqual(got, append([]string{"--autostart"}, args[1:]...)) {
		t.Fatalf("arguments were split or manually quoted: %#v", got)
	}
}

func TestAutostartArgumentsWithoutOverrides(t *testing.T) {
	for _, args := range [][]string{nil, {}, {"/usr/lib/dotway/dotway"}} {
		if got := autostartArguments(args); !reflect.DeepEqual(got, []string{"--autostart"}) {
			t.Fatalf("unexpected launch arguments for %#v: %#v", args, got)
		}
	}
}
