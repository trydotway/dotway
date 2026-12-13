package xray

import (
	"context"
	"testing"
	"time"
)

func BenchmarkSessionStatus(b *testing.B) {
	r := New(Config{Enabled: true, WriteEnabled: true, LockTTL: 60 * time.Second})
	if _, err := r.Session("acquire", "", "bench"); err != nil {
		b.Fatal(err)
	}
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if _, err := r.Session("status", "", "bench"); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkFindCached(b *testing.B) {
	r := New(Config{Enabled: true})
	r.lastSnapshot = "### Page\n- Page URL: http://127.0.0.1/\n### Snapshot\n- heading \"Dotway\" [ref=dw1]\n- button \"Increment\" [ref=dw2]\n- textbox \"Name\" [ref=dw3]"
	ctx := context.Background()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if _, err := r.Find(ctx, "Increment", 20, false); err != nil {
			b.Fatal(err)
		}
	}
}
