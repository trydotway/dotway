package computer

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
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

// Windows shows these under a name in its own language.
var packagedAppPrefixes = map[string]string{
	"calculator":    "microsoft.windowscalculator_",
	"notepad":       "microsoft.windowsnotepad_",
	"paint":         "microsoft.paint_",
	"snipping tool": "microsoft.screensketch_",
	"settings":      "windows.immersivecontrolpanel_",
	"cài đặt":       "windows.immersivecontrolpanel_",
}

// A package family, its publisher and the application inside.
var packagedAppID = regexp.MustCompile(`^[A-Za-z0-9.\-]+_[a-z0-9]{13}![A-Za-z0-9._\-]+$`)

func sameAppID(a, b string) bool { return a != "" && strings.EqualFold(a, b) }

// Windows Security guards the computer. No action can be sent to it (see
// storeWindow), so opening it would only leave a window behind.
func protectedPackage(id string) bool {
	id = strings.ToLower(id)
	return strings.HasPrefix(id, "microsoft.sechealthui_")
}

// parsePackagedApp finds the one packaged application with this name. Entries
// for files, links and ordinary programs do not count.
func parsePackagedApp(app string, raw []byte) (string, error) {
	var records []startAppRecord
	if err := json.Unmarshal(raw, &records); err != nil {
		return "", ErrAppUnverifiable
	}
	want := strings.ToLower(strings.TrimSpace(app))
	if want == "" {
		return "", ErrAppNotFound
	}
	named, known := "", ""
	prefix := packagedAppPrefixes[want]
	for _, record := range records {
		id := strings.TrimSpace(record.AppID)
		if !packagedAppID.MatchString(id) || protectedPackage(id) {
			continue
		}
		if strings.EqualFold(strings.TrimSpace(record.Name), want) {
			if named != "" && !sameAppID(named, id) {
				return "", ErrAppAmbiguous
			}
			named = id
		}
		if prefix != "" && strings.HasPrefix(strings.ToLower(id), prefix) {
			known = id
		}
	}
	switch {
	case known != "":
		return known, nil
	case named != "":
		return named, nil
	}
	return "", ErrAppNotFound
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
	name := windowsSystemName(app)
	switch name {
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
