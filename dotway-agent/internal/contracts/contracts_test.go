package contracts

import (
	"strings"
	"testing"
)

func TestVerifyGoldenEmbeddedContract(t *testing.T) {
	if err := VerifyGolden(); err != nil {
		t.Fatalf("embedded golden contract failed self-verification: %v", err)
	}
	g, err := LoadGolden()
	if err != nil {
		t.Fatal(err)
	}
	got, err := ComputeManifest(g.Tools)
	if err != nil {
		t.Fatal(err)
	}
	if got != g.Manifest {
		t.Fatalf("embedded golden manifest drift: got=%+v want=%+v", got, g.Manifest)
	}
}

func TestVerifyGoldenRejectsHeaderDrift(t *testing.T) {
	base, err := LoadGolden()
	if err != nil {
		t.Fatal(err)
	}
	tests := []struct {
		name   string
		mutate func(*Golden)
		want   string
	}{
		{
			name:   "protocol",
			mutate: func(g *Golden) { g.Manifest.Protocol = "999" },
			want:   "embedded golden contract protocol mismatch",
		},
		{
			name:   "count",
			mutate: func(g *Golden) { g.Manifest.Count++ },
			want:   "embedded golden contract count mismatch",
		},
		{
			name:   "digest",
			mutate: func(g *Golden) { g.Manifest.Digest = "sha256:" + strings.Repeat("0", 64) },
			want:   "embedded golden contract digest mismatch",
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			g := base
			tc.mutate(&g)
			err := verifyGolden(g)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("verifyGolden error=%v want substring %q", err, tc.want)
			}
		})
	}
}
