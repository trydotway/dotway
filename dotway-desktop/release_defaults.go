package main

import (
	"errors"
	"net/url"
	"strings"

	"dotway.dev/desktop/internal/agentctl"
)

// Public distribution defaults follow explicit arguments and registered profiles.
var releaseGatewayOrigin, releasePortalOrigin string

func releaseOrigin(raw string) (string, error) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil || u.Opaque != "" || (u.Path != "" && u.Path != "/") || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" {
		return "", errors.New("packaged Dotway origin must be an HTTPS origin")
	}
	u.Host = strings.ToLower(u.Host)
	return strings.TrimSuffix(u.String(), "/"), nil
}

func applyReleaseDefaults(cfg agentctl.Config, portalURL string) (agentctl.Config, string, error) {
	if releaseGatewayOrigin == "" && releasePortalOrigin == "" {
		return cfg, portalURL, nil
	}
	if releaseGatewayOrigin == "" || releasePortalOrigin == "" {
		return cfg, portalURL, errors.New("packaged Dotway Gateway and Portal must be configured together")
	}
	gateway, err := releaseOrigin(releaseGatewayOrigin)
	if err != nil {
		return cfg, portalURL, err
	}
	portal, err := releaseOrigin(releasePortalOrigin)
	if err != nil {
		return cfg, portalURL, err
	}
	// An explicit state directory without --server must keep using its paired Gateway.
	if cfg.ServerURL == "" && cfg.StateDir == "" {
		cfg.ServerURL = gateway
	}
	// Do not send a different registered Gateway to this distribution's Portal.
	resolvedOrigin, _ := releaseOrigin(cfg.ServerURL)
	if portalURL == "" && resolvedOrigin == gateway {
		portalURL = portal
	}
	return cfg, portalURL, nil
}
