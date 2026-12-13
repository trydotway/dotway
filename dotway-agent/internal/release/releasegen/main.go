package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"go/format"
	"os"
	"regexp"
	"strings"
)

type source struct {
	Schema     int      `json:"schema"`
	Product    string   `json:"product"`
	Components []string `json:"components"`
	Stable     string   `json:"stable"`
	RC         string   `json:"rc"`
}

var stablePattern = regexp.MustCompile(`^(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)$`)
var rcPattern = regexp.MustCompile(`^(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)-rc\.(0|[1-9][0-9]*)$`)

func main() {
	sourcePath := flag.String("source", "", "canonical Dotway release JSON")
	outPath := flag.String("out", "", "generated Go file")
	flag.Parse()
	if *sourcePath == "" || *outPath == "" {
		fatalf("source and out are required")
	}
	raw, err := os.ReadFile(*sourcePath)
	if err != nil {
		fatalf("read source: %v", err)
	}
	var cfg source
	if err := json.Unmarshal(raw, &cfg); err != nil {
		fatalf("decode source: %v", err)
	}
	if err := validate(cfg); err != nil {
		fatalf("invalid source: %v", err)
	}
	body := fmt.Sprintf(`// Code generated from release/dotway-release.json by go generate; DO NOT EDIT.

package release

const (
	StableVersion      = %q
	RCVersion          = %q
	DevelopmentVersion = StableVersion + "-dev"
)
`, cfg.Stable, cfg.RC)
	formatted, err := format.Source([]byte(body))
	if err != nil {
		fatalf("format generated source: %v", err)
	}
	if err := os.WriteFile(*outPath, formatted, 0o644); err != nil {
		fatalf("write generated source: %v", err)
	}
}

func validate(cfg source) error {
	if cfg.Schema != 1 {
		return fmt.Errorf("schema %d is unsupported", cfg.Schema)
	}
	if cfg.Product != "Dotway" {
		return fmt.Errorf("product %q is unsupported", cfg.Product)
	}
	hasCore := false
	for _, component := range cfg.Components {
		if component == "dotway-agent" {
			hasCore = true
			break
		}
	}
	if !hasCore {
		return fmt.Errorf("dotway-agent is not listed in components")
	}
	if !stablePattern.MatchString(cfg.Stable) {
		return fmt.Errorf("stable %q is not a stable SemVer", cfg.Stable)
	}
	if !rcPattern.MatchString(cfg.RC) || !strings.HasPrefix(cfg.RC, cfg.Stable+"-rc.") {
		return fmt.Errorf("rc %q is not a release candidate of %q", cfg.RC, cfg.Stable)
	}
	return nil
}

func fatalf(format string, args ...any) {
	fmt.Fprintf(os.Stderr, format+"\n", args...)
	os.Exit(1)
}
