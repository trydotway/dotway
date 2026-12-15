package main

import (
	"testing"

	"dotway.dev/desktop/internal/agentctl"
)

func TestPackagedOriginsRespectProfileAndArguments(t *testing.T) {
	oldGateway, oldPortal := releaseGatewayOrigin, releasePortalOrigin
	t.Cleanup(func() { releaseGatewayOrigin, releasePortalOrigin = oldGateway, oldPortal })
	releaseGatewayOrigin, releasePortalOrigin = "https://mcp-uat.trydotway.com", "https://uat.trydotway.com"
	for _, tc := range []struct{ name, state, server, portal, wantServer, wantPortal string }{
		{"fresh", "", "", "", releaseGatewayOrigin, releasePortalOrigin},
		{"registered-uat", "/fixture/preserved", releaseGatewayOrigin, "", releaseGatewayOrigin, releasePortalOrigin},
		{"other-profile", "/fixture/preserved", "https://mcp.trydotway.com", "", "https://mcp.trydotway.com", ""},
		{"explicit", "/fixture/preserved", "https://mcp.trydotway.com", "https://trydotway.com", "https://mcp.trydotway.com", "https://trydotway.com"},
		{"explicit-portal", "", "", "https://portal.example.com", releaseGatewayOrigin, "https://portal.example.com"},
		{"explicit-state-keeps-paired-gateway", "/fixture/preserved", "", "", "", ""},
		{"canonical-origin", "/fixture/preserved", "https://MCP-UAT.trydotway.com/", "", "https://MCP-UAT.trydotway.com/", releasePortalOrigin},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := agentctl.Config{AgentPath: "/fixture/agent", StateDir: tc.state, ServerURL: tc.server}
			got, portal, err := applyReleaseDefaults(cfg, tc.portal)
			if err != nil || got.ServerURL != tc.wantServer || portal != tc.wantPortal {
				t.Fatalf("server=%q portal=%q err=%v", got.ServerURL, portal, err)
			}
			if got.StateDir != cfg.StateDir || got.AgentPath != cfg.AgentPath {
				t.Fatal("package changed profile or binary")
			}
		})
	}
	releaseGatewayOrigin, releasePortalOrigin = "", ""
	cfg := agentctl.Config{ServerURL: "https://existing.example.com"}
	got, portal, err := applyReleaseDefaults(cfg, "")
	if err != nil || got != cfg || portal != "" {
		t.Fatalf("development defaults changed config: %#v %q %v", got, portal, err)
	}
}
func TestPackagedOriginsRejectIncompleteOrNonOrigin(t *testing.T) {
	oldGateway, oldPortal := releaseGatewayOrigin, releasePortalOrigin
	t.Cleanup(func() { releaseGatewayOrigin, releasePortalOrigin = oldGateway, oldPortal })
	for _, gateway := range []string{"", "http://mcp-uat.trydotway.com", "https://user:pass@example.com", "https://example.com/path", "https://example.com?key=value", "https://example.com#fragment"} {
		releaseGatewayOrigin, releasePortalOrigin = gateway, "https://uat.trydotway.com"
		if _, _, err := applyReleaseDefaults(agentctl.Config{}, ""); err == nil {
			t.Fatalf("accepted %q", gateway)
		}
	}
}
