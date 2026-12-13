//go:build linux

package service

import (
	"context"
	"errors"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
)

func registeredConfig(ctx context.Context) (Config, error) {
	path, err := userUnitPath()
	if err != nil {
		return Config{}, err
	}
	raw, err := readRegistrationFile(path)
	if err != nil {
		return Config{}, err
	}
	cfg, err := parseSystemdRegistration(string(raw))
	if err != nil {
		return Config{}, err
	}
	// Check the effective manager registration before adopting the file's
	// profile. Drop-ins or a stale loaded unit could otherwise select another
	// profile even though the generated file still looks valid.
	out, err := exec.CommandContext(ctx, "systemctl", "--user", "show", Name+".service",
		"--no-pager", "--property=FragmentPath,DropInPaths,NeedDaemonReload").Output()
	if err != nil {
		if ctx.Err() != nil {
			return Config{}, ctx.Err()
		}
		return Config{}, errors.New("cannot verify the registered background profile")
	}
	if err = validateSystemdRegistrationSource(path, string(out)); err != nil {
		return Config{}, err
	}
	return cfg, nil
}

func validateSystemdRegistrationSource(path, properties string) error {
	values := map[string]string{}
	for _, line := range strings.Split(properties, "\n") {
		if k, v, ok := strings.Cut(line, "="); ok {
			if _, exists := values[k]; exists {
				return errors.New("ambiguous background registration metadata")
			}
			values[k] = v
		}
	}
	if values["FragmentPath"] == "" || filepath.Clean(values["FragmentPath"]) != filepath.Clean(path) ||
		values["NeedDaemonReload"] != "no" {
		return errors.New("background profile differs from its loaded registration")
	}
	if drops, present := values["DropInPaths"]; !present || strings.TrimSpace(drops) != "" {
		return errors.New("background overrides require an explicit Desktop profile")
	}
	return nil
}

func parseSystemdRegistration(unit string) (Config, error) {
	section, serviceSections, starts := "", 0, 0
	var args []string
	for _, source := range strings.Split(unit, "\n") {
		line := strings.TrimSpace(source)
		if line == "" || strings.HasPrefix(line, "#") || strings.HasPrefix(line, ";") {
			continue
		}
		if strings.HasPrefix(line, "[") {
			section = line
			if section == "[Service]" {
				serviceSections++
			}
			continue
		}
		key, value, ok := strings.Cut(line, "=")
		if !ok || section != "[Service]" || strings.TrimSpace(key) != "ExecStart" {
			continue
		}
		starts++
		var err error
		args, err = parseGeneratedSystemdArgs(strings.TrimSpace(value))
		if err != nil {
			return Config{}, err
		}
	}
	if serviceSections != 1 || starts != 1 {
		return Config{}, errors.New("background registration must have one service command")
	}
	return configFromServiceArgs(args)
}

// Accept the exact quoted argument format written by renderSystemd. Do not
// interpret a shell, environment expansion, or systemd specifier as a profile.
func parseGeneratedSystemdArgs(source string) ([]string, error) {
	var args []string
	for source = strings.TrimSpace(source); source != ""; source = strings.TrimSpace(source) {
		if source[0] != '"' {
			return nil, errors.New("background registration is not a generated command")
		}
		end, escaped := 0, false
		for i := 1; i < len(source); i++ {
			if escaped {
				escaped = false
				continue
			}
			if source[i] == '\\' {
				escaped = true
				continue
			}
			if source[i] == '"' {
				end = i + 1
				break
			}
		}
		if end == 0 || (end < len(source) && source[end] != ' ' && source[end] != '\t') {
			return nil, errors.New("invalid quoted background registration")
		}
		value, err := strconv.Unquote(source[:end])
		if err != nil || strings.Contains(value, "$") {
			return nil, errors.New("background command expansion requires an explicit profile")
		}
		var literal strings.Builder
		for i := 0; i < len(value); i++ {
			if value[i] == '%' {
				if i+1 >= len(value) || value[i+1] != '%' {
					return nil, errors.New("background specifiers require an explicit profile")
				}
				i++
			}
			literal.WriteByte(value[i])
		}
		args = append(args, literal.String())
		source = source[end:]
	}
	return args, nil
}
