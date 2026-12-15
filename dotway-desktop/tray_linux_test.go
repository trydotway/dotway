//go:build linux

package main

import "testing"

func TestStatusNotifierServiceNameMatchesWailsConvention(t *testing.T) {
	got := statusNotifierServiceName(414192)
	want := "org.kde.StatusNotifierItem-414192-1"
	if got != want {
		t.Fatalf("statusNotifierServiceName()=%q want %q", got, want)
	}
}
