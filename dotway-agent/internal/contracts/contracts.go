package contracts

import (
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"sort"
)

const Protocol = "013.1"

//go:embed golden.json conditional.json
var goldenFS embed.FS

type Tool struct {
	Name        string         `json:"name"`
	Description string         `json:"description,omitempty"`
	InputSchema map[string]any `json:"inputSchema,omitempty"`
	Annotations map[string]any `json:"annotations,omitempty"`
}

type Golden struct {
	Manifest Manifest `json:"manifest"`
	Tools    []Tool   `json:"tools"`
}

type Manifest struct {
	Protocol string `json:"protocol"`
	Digest   string `json:"digest"`
	Count    int    `json:"count"`
}

func LoadGolden() (Golden, error) {
	raw, err := goldenFS.ReadFile("golden.json")
	if err != nil {
		return Golden{}, err
	}
	var g Golden
	if err := json.Unmarshal(raw, &g); err != nil {
		return Golden{}, err
	}
	return g, nil
}

func LoadConditional() ([]Tool, error) {
	raw, err := goldenFS.ReadFile("conditional.json")
	if err != nil {
		return nil, err
	}
	var payload struct {
		Tools []Tool `json:"tools"`
	}
	if err := json.Unmarshal(raw, &payload); err != nil {
		return nil, err
	}
	return payload.Tools, nil
}

func ComputeManifest(tools []Tool) (Manifest, error) {
	entries := make([]map[string]any, 0, len(tools))
	for _, tool := range tools {
		if tool.Name == "" {
			continue
		}
		schema := tool.InputSchema
		if schema == nil {
			schema = map[string]any{"type": "object"}
		}
		annotations := tool.Annotations
		if annotations == nil {
			annotations = map[string]any{}
		}
		entries = append(entries, map[string]any{
			"name": tool.Name, "inputSchema": schema, "annotations": annotations,
		})
	}
	sort.Slice(entries, func(i, j int) bool {
		return entries[i]["name"].(string) < entries[j]["name"].(string)
	})
	payload, err := json.Marshal(entries)
	if err != nil {
		return Manifest{}, err
	}
	sum := sha256.Sum256(payload)
	return Manifest{Protocol: Protocol, Digest: "sha256:" + hex.EncodeToString(sum[:]), Count: len(entries)}, nil
}

func VerifyGolden() error {
	g, err := LoadGolden()
	if err != nil {
		return err
	}
	return verifyGolden(g)
}

func verifyGolden(g Golden) error {
	got, err := ComputeManifest(g.Tools)
	if err != nil {
		return err
	}
	if got.Protocol != g.Manifest.Protocol {
		return fmt.Errorf("embedded golden contract protocol mismatch: got %s want %s", got.Protocol, g.Manifest.Protocol)
	}
	if got.Count != g.Manifest.Count {
		return fmt.Errorf("embedded golden contract count mismatch: got %d want %d", got.Count, g.Manifest.Count)
	}
	if got.Digest != g.Manifest.Digest {
		return fmt.Errorf("embedded golden contract digest mismatch: got %s want %s", got.Digest, g.Manifest.Digest)
	}
	return nil
}

// KnownToolNames lists every tool name the Agent can register: the frozen
// standard and conditional catalogs plus the computer extensions. It is the
// closed set used where tool names leave the device (activity export).
func KnownToolNames() []string {
	var names []string
	if g, err := LoadGolden(); err == nil {
		for _, t := range g.Tools {
			names = append(names, t.Name)
		}
	}
	if conditional, err := LoadConditional(); err == nil {
		for _, t := range conditional {
			names = append(names, t.Name)
		}
	}
	for _, t := range ComputerExtensions() {
		names = append(names, t.Name)
	}
	sort.Strings(names)
	return names
}
