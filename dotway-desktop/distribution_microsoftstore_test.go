//go:build microsoftstore

package main

import (
	"context"
	"testing"
)

func TestMicrosoftStoreDistributionOwnsUpdates(t *testing.T) {
	if !microsoftStoreEdition {
		t.Fatal("microsoftstore build tag did not select Store edition")
	}
	if defaultPreferences().CheckUpdatesAutomatically {
		t.Fatal("Store edition must not enable Dotway self-update checks by default")
	}
	status, err := fetchUpdate(context.Background(), "2.0.0", "stable")
	if err != nil {
		t.Fatalf("fetchUpdate returned error: %v", err)
	}
	if status.Available || status.ReleaseURL != "" || status.Error != storeManagedUpdateMessage {
		t.Fatalf("Store update status leaked direct-update behavior: %+v", status)
	}
}
