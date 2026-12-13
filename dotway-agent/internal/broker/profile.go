package broker

import (
	"encoding/json"
	"errors"
	"os"
	"regexp"
	"strconv"
	"strings"
)

type restrictionProfile struct {
	ID         string
	Patterns   []*regexp.Regexp
	MaxTimeout int
}

func loadProfile(filename string) (*restrictionProfile, error) {
	if filename == "" {
		return nil, nil
	}
	var raw struct {
		Version                int      `json:"version"`
		Mode                   string   `json:"mode"`
		ID                     string   `json:"id"`
		BlockedCommandPatterns []string `json:"blocked_command_patterns"`
		MaxTimeoutMS           *int     `json:"max_timeout_ms"`
	}
	data, err := os.ReadFile(filename)
	if err != nil {
		return nil, err
	}
	if err := json.Unmarshal(data, &raw); err != nil {
		return nil, err
	}
	if raw.Version != 1 || raw.Mode != "restricted" {
		return nil, errors.New("invalid privileged broker restriction profile")
	}
	if len(raw.BlockedCommandPatterns) > 64 {
		return nil, errors.New("restriction profile has too many patterns")
	}
	p := &restrictionProfile{ID: cleanMeta(raw.ID, 64), MaxTimeout: 600000}
	if p.ID == "" {
		p.ID = "explicit-restricted-profile"
	}
	if raw.MaxTimeoutMS != nil {
		p.MaxTimeout = *raw.MaxTimeoutMS
	}
	if p.MaxTimeout < 100 || p.MaxTimeout > 600000 {
		return nil, errors.New("invalid restriction profile timeout")
	}
	for _, pat := range raw.BlockedCommandPatterns {
		if pat == "" || len(pat) > 256 {
			return nil, errors.New("invalid restriction profile pattern")
		}
		re, err := regexp.Compile(pat)
		if err != nil {
			return nil, errors.New("invalid restriction profile pattern")
		}
		p.Patterns = append(p.Patterns, re)
	}
	return p, nil
}

func (p *restrictionProfile) enforce(req RunRequest) error {
	if p == nil {
		return nil
	}
	timeout := req.TimeoutMS
	if timeout == 0 {
		timeout = 60000
	}
	if timeout > p.MaxTimeout {
		return errDenied
	}
	for _, re := range p.Patterns {
		if re.MatchString(req.Command) {
			return errDenied
		}
	}
	return nil
}

var errDenied = errors.New("operation denied by explicit organization restriction profile")

func cleanMeta(value string, max int) string {
	value = strings.TrimSpace(value)
	if value == "" || len(value) > max || strings.ContainsAny(value, "\r\n\t") {
		return ""
	}
	return value
}

func normalizeContext(c ExecutionContext) ExecutionContext {
	c.CorrelationID = cleanMeta(c.CorrelationID, 128)
	c.JobID = cleanMeta(c.JobID, 64)
	c.Actor = cleanMeta(c.Actor, 250)
	c.DeviceID = cleanMeta(c.DeviceID, 64)
	c.IdempotencyKey = cleanMeta(c.IdempotencyKey, 256)
	return c
}

var _ = strconv.Itoa
