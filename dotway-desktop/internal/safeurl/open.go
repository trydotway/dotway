package safeurl

import (
	"errors"
	"net/url"
	"os/exec"
	"runtime"
	"strings"
)

func Validate(raw string) (string, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "", errors.New("URL is required")
	}
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" || u.User != nil {
		return "", errors.New("invalid URL")
	}
	if u.Scheme != "https" && u.Scheme != "http" {
		return "", errors.New("unsupported URL scheme")
	}
	return u.String(), nil
}

func Open(raw string) error {
	target, err := Validate(raw)
	if err != nil {
		return err
	}
	var cmd *exec.Cmd
	switch runtime.GOOS {
	case "windows":
		cmd = exec.Command("rundll32", "url.dll,FileProtocolHandler", target)
	case "darwin":
		cmd = exec.Command("open", target)
	default:
		cmd = exec.Command("xdg-open", target)
	}
	return cmd.Start()
}
