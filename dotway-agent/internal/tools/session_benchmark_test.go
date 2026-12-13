package tools

import (
	"fmt"
	"strings"
	"testing"
)

func BenchmarkSessionPage(b *testing.B) {
	var fixture strings.Builder
	for i := 0; i < 3000; i++ {
		fmt.Fprintf(&fixture, "ROW_%d\n", i)
	}
	buffer := newSessionBuffer()
	buffer.Write([]byte(fixture.String()))
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		page := buffer.page(0, 1100, 100)
		if page.ReturnedLines != 100 {
			b.Fatal(page.ReturnedLines)
		}
	}
}
