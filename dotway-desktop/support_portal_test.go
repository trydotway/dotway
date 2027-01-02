package main

import "testing"

func TestSupportPortalURL(t *testing.T) {
	got, e := supportPortalURL("https://portal.example.test/portal/?anything=bad#frag")
	if e != nil || got != "https://portal.example.test/portal/devices?support=1" {
		t.Fatalf("%v %s", e, got)
	}
	if _, e = supportPortalURL("javascript:alert(1)"); e == nil {
		t.Fatal("accepted invalid origin")
	}
}
