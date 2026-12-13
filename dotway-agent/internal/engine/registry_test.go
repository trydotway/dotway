package engine

import (
	"strings"
	"testing"
	"time"
)

func TestRecentRingChronologyAndFilters(t *testing.T) {
	r, err := NewRegistry()
	if err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	for i := 0; i < 1100; i++ {
		r.record(CallRecord{Tool: "read_file", At: start.Add(time.Duration(i) * time.Second), Success: true})
	}
	recent := r.Recent(1000, "", time.Time{})
	if len(recent) != 1000 || !recent[0].At.Equal(start.Add(1099*time.Second)) || !recent[999].At.Equal(start.Add(100*time.Second)) {
		t.Fatal("ring chronology")
	}
	if len(r.Recent(10, "other", time.Time{})) != 0 {
		t.Fatal("tool filter")
	}
	if len(r.Recent(1000, "read_file", start.Add(1090*time.Second))) != 10 {
		t.Fatal("time filter")
	}
	if r.Usage()["read_file"] != 1100 {
		t.Fatal("usage lost")
	}
}
func BenchmarkRegistryRecordAtCapacity(b *testing.B) {
	r, _ := NewRegistry()
	rec := CallRecord{Tool: "read_file", At: time.Now()}
	for i := 0; i < 1000; i++ {
		r.record(rec)
	}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		r.record(rec)
	}
}

func TestRuntimeToolDescriptionsUseDotwayBrand(t *testing.T) {
	r, err := NewRegistry()
	if err != nil {
		t.Fatal(err)
	}
	banned := []string{"desktop commander", "desktopcommander", "dotb mcp", "dotb x-ray", "dotb privileged", "dc:"}
	for name, def := range r.defs {
		lower := strings.ToLower(def.Description)
		for _, legacy := range banned {
			if strings.Contains(lower, legacy) {
				t.Fatalf("tool %s exposes legacy branding %q", name, legacy)
			}
		}
	}
}
