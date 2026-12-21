package computer

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
)

type appLookup func(string) (string, error)

type resolvedWindowsApp struct {
	path     string
	shortcut bool
	aumid    bool
}

// Scoped callers pass a shortcut lookup that returns the shortcut's target
// executable (never the .lnk, whose arguments and launcher indirection are
// dropped) and no AUMID lookup, because an AUMID does not by itself prove the
// executable image whose scope identity is checked before launch.
func resolveWindowsApp(ctx context.Context, app string, registered, shortcuts, aumids appLookup) (resolvedWindowsApp, error) {
	if err := ctx.Err(); err != nil {
		return resolvedWindowsApp{}, err
	}
	if app == "" || strings.ContainsAny(app, "/\\:\x00") {
		return resolvedWindowsApp{}, ErrAppNotFound
	}
	var path string
	var err error
	// Friendly names may differ from App Paths executable keys. Try only
	// fixed aliases through the installed-app registry; never infer a path.
	for _, name := range windowsRegisteredNames(app) {
		path, err = registered(name)
		if ctxErr := ctx.Err(); ctxErr != nil {
			return resolvedWindowsApp{}, ctxErr
		}
		if err == nil && path != "" {
			return resolvedWindowsApp{path: path}, nil
		}
		if err != nil && !errors.Is(err, ErrAppNotFound) {
			return resolvedWindowsApp{}, err
		}
	}
	for _, fallback := range []struct {
		lookup appLookup
		make   func(string) resolvedWindowsApp
	}{
		{shortcuts, func(value string) resolvedWindowsApp { return resolvedWindowsApp{path: value, shortcut: true} }},
		{aumids, func(value string) resolvedWindowsApp { return resolvedWindowsApp{path: value, aumid: true} }},
	} {
		if fallback.lookup == nil {
			continue
		}
		path, err = fallback.lookup(app)
		if ctxErr := ctx.Err(); ctxErr != nil {
			return resolvedWindowsApp{}, ctxErr
		}
		if err == nil && path != "" {
			return fallback.make(path), nil
		}
		if err != nil && !errors.Is(err, ErrAppNotFound) {
			return resolvedWindowsApp{}, err
		}
	}
	return resolvedWindowsApp{}, ErrAppNotFound
}

type startAppRecord struct {
	Name  string `json:"Name"`
	AppID string `json:"AppID"`
}

func parseStartAppsAUMID(app string, raw []byte) (string, error) {
	if len(raw) == 0 {
		return "", ErrAppNotFound
	}
	var records []startAppRecord
	if err := json.Unmarshal(raw, &records); err != nil {
		var one startAppRecord
		if singleErr := json.Unmarshal(raw, &one); singleErr != nil {
			return "", ErrAppUnverifiable
		}
		records = []startAppRecord{one}
	}
	want := strings.TrimSpace(app)
	var match string
	for _, record := range records {
		if !strings.EqualFold(strings.TrimSpace(record.Name), want) {
			continue
		}
		id := strings.TrimSpace(record.AppID)
		if !validWindowsAppID(id) {
			return "", ErrAppUnverifiable
		}
		if match == "" {
			match = id
			continue
		}
		if !strings.EqualFold(match, id) {
			return "", ErrAppAmbiguous
		}
	}
	if match == "" {
		return "", ErrAppNotFound
	}
	return match, nil
}

func validWindowsAppID(value string) bool {
	if value == "" || len(value) > 512 || strings.HasPrefix(strings.ToLower(value), "shell:") {
		return false
	}
	for _, r := range value {
		if r < 0x20 || r == 0x7f || strings.ContainsRune("/\\:\"'", r) {
			return false
		}
	}
	return true
}

// These aliases identify installed apps or existing windows. Resolution still
// requires an existing registry executable; no shell command or inferred path.
func windowsActivationName(app string) string {
	name := strings.ToLower(strings.TrimSpace(app))
	switch name {
	case "windows powershell":
		return "powershell"
	case "paint":
		return "mspaint"
	case "microsoft edge", "edge":
		return "msedge"
	case "brave browser":
		return "brave"
	}
	return name
}

var errWindowsMultipleMatches = fmt.Errorf("multiple windows match: activate the exact observed window_id: %w", ErrAppAmbiguous)

// windowsRegisteredNames keeps the exact registration first and adds only a
// known executable alias. Start Menu names are always resolved as supplied.
func windowsRegisteredNames(app string) []string {
	names := []string{app}
	switch strings.ToLower(strings.TrimSpace(app)) {
	case "microsoft edge", "edge":
		names = append(names, "msedge")
	case "brave browser":
		names = append(names, "brave")
	}
	return names
}
