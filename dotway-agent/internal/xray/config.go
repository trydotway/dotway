package xray

import (
	"errors"
	"net"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"
)

type Config struct {
	Enabled        bool
	WriteEnabled   bool
	Headless       bool
	Browser        string
	CDPEndpoint    string
	ExecutablePath string
	LockTTL        time.Duration
}

func ConfigFromEnv() (Config, error) {
	get := func(newKey, legacyKey string) string {
		if v := os.Getenv(newKey); v != "" {
			return v
		}
		return os.Getenv(legacyKey)
	}
	c := Config{
		Enabled:        enabled(get("DOTWAY_XRAY_ENABLED", "DOTB_XRAY_ENABLED")),
		WriteEnabled:   enabled(get("DOTWAY_XRAY_WRITE_ENABLED", "DOTB_XRAY_WRITE_ENABLED")),
		Headless:       get("DOTWAY_XRAY_HEADLESS", "DOTB_XRAY_HEADLESS") != "0",
		Browser:        get("DOTWAY_XRAY_BROWSER", "DOTB_XRAY_BROWSER"),
		CDPEndpoint:    get("DOTWAY_XRAY_CDP_ENDPOINT", "DOTB_XRAY_CDP_ENDPOINT"),
		ExecutablePath: get("DOTWAY_XRAY_EXECUTABLE_PATH", "DOTB_XRAY_EXECUTABLE_PATH"),
		LockTTL:        60 * time.Second,
	}
	if c.Browser == "" {
		c.Browser = "chromium"
	}
	if raw := get("DOTWAY_XRAY_LOCK_TTL_MS", "DOTB_XRAY_LOCK_TTL_MS"); raw != "" {
		if n, err := strconv.Atoi(raw); err == nil {
			if n < 10000 {
				n = 10000
			}
			if n > 300000 {
				n = 300000
			}
			c.LockTTL = time.Duration(n) * time.Millisecond
		}
	}
	if c.CDPEndpoint != "" {
		u, err := url.Parse(c.CDPEndpoint)
		if err != nil || u.User != nil {
			return Config{}, errors.New("Dotway X-Ray CDP endpoint must be a valid local URL")
		}
		host := u.Hostname()
		ip := net.ParseIP(host)
		local := host == "localhost" || (ip != nil && ip.IsLoopback())
		switch u.Scheme {
		case "http", "https", "ws", "wss":
		default:
			local = false
		}
		if !local {
			return Config{}, errors.New("X-Ray CDP endpoint must be loopback-only and contain no credentials")
		}
	}
	return c, nil
}

func enabled(v string) bool {
	v = strings.ToLower(strings.TrimSpace(v))
	return v == "1" || v == "true"
}

func ValidateURL(raw string) (string, error) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Host == "" {
		return "", errors.New("url must be a valid HTTP or HTTPS URL")
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return "", errors.New("X-Ray navigation permits only HTTP or HTTPS URLs")
	}
	if u.User != nil {
		return "", errors.New("URL credentials are not permitted")
	}
	return u.String(), nil
}
