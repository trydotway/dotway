//go:build !microsoftstore

package main

import "testing"

func TestDirectDistributionKeepsDirectUpdater(t *testing.T) {
	if microsoftStoreEdition {
		t.Fatal("direct build unexpectedly marked as Microsoft Store edition")
	}
	if !defaultPreferences().CheckUpdatesAutomatically {
		t.Fatal("direct build unexpectedly disabled update checks")
	}
}
