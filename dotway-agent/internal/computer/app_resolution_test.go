package computer

import (
	"context"
	"errors"
	"reflect"
	"testing"
)

func TestDesktopWindowsAppResolutionOrder(t *testing.T) {
	for _, tc := range []struct {
		name       string
		registered string
		shortcut   string
		aumid      string
		want       resolvedWindowsApp
		calls      []string
	}{
		{"registered", "installed-exe", "start-menu-link", "package!app", resolvedWindowsApp{path: "installed-exe"}, []string{"App Paths"}},
		{"shortcut fallback", "", "start-menu-link", "package!app", resolvedWindowsApp{path: "start-menu-link", shortcut: true}, []string{"App Paths", "Start Menu"}},
		{"aumid fallback", "", "", "package!app", resolvedWindowsApp{path: "package!app", aumid: true}, []string{"App Paths", "Start Menu", "AppsFolder"}},
		{"scoped missing", "", "", "", resolvedWindowsApp{}, []string{"App Paths"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var calls []string
			registered := func(app string) (string, error) {
				if app != "Spreadsheet" {
					t.Fatal("application name changed during resolution")
				}
				calls = append(calls, "App Paths")
				if tc.registered == "" {
					return "", ErrAppNotFound
				}
				return tc.registered, nil
			}
			var shortcut, aumid appLookup
			if tc.name != "scoped missing" {
				shortcut = func(app string) (string, error) {
					if app != "Spreadsheet" {
						t.Fatal("shortcut received a different application name")
					}
					calls = append(calls, "Start Menu")
					if tc.shortcut == "" {
						return "", ErrAppNotFound
					}
					return tc.shortcut, nil
				}
				aumid = func(app string) (string, error) {
					if app != "Spreadsheet" {
						t.Fatal("AppsFolder received a different application name")
					}
					calls = append(calls, "AppsFolder")
					if tc.aumid == "" {
						return "", ErrAppNotFound
					}
					return tc.aumid, nil
				}
			}
			result, err := resolveWindowsApp(t.Context(), "Spreadsheet", registered, shortcut, aumid)
			if result != tc.want || !reflect.DeepEqual(calls, tc.calls) {
				t.Fatalf("resolved %+v with %v, calls %v", result, err, calls)
			}
			if (tc.want.path == "" && !errors.Is(err, ErrAppNotFound)) || (tc.want.path != "" && err != nil) {
				t.Fatalf("unexpected resolver result: %v", err)
			}
		})
	}
}

func TestDesktopWindowsAppResolutionRejectsPathAndCancellation(t *testing.T) {
	for _, name := range []string{"", "C:\\tools\\app.exe", "folder/app.exe", "bad\x00name"} {
		never := func(string) (string, error) {
			t.Fatalf("invalid display name entered the installed app resolver: %q", name)
			return "", ErrAppNotFound
		}
		if _, err := resolveWindowsApp(t.Context(), name, never, never, never); !errors.Is(err, ErrAppNotFound) {
			t.Fatalf("invalid name returned %v", err)
		}
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	result, err := resolveWindowsApp(ctx, "Spreadsheet", func(string) (string, error) {
		cancel()
		return "installed-exe", nil
	}, nil, nil)
	if result.path != "" || !errors.Is(err, context.Canceled) {
		t.Fatalf("resolved after cancellation: %+v / %v", result, err)
	}
}

func TestParseStartAppsAUMID(t *testing.T) {
	for _, tc := range []struct {
		name string
		app  string
		raw  string
		want string
		err  error
	}{
		{"exact case insensitive", "Calculator", `[{"Name":"calculator","AppID":"Microsoft.WindowsCalculator_8wekyb3d8bbwe!App"}]`, "Microsoft.WindowsCalculator_8wekyb3d8bbwe!App", nil},
		{"single object", "Calculator", `{"Name":"Calculator","AppID":"package!App"}`, "package!App", nil},
		{"same id duplicate", "Calculator", `[{"Name":"Calculator","AppID":"package!App"},{"Name":"CALCULATOR","AppID":"package!App"}]`, "package!App", nil},
		{"ambiguous exact name", "Calculator", `[{"Name":"Calculator","AppID":"one!App"},{"Name":"Calculator","AppID":"two!App"}]`, "", ErrAppAmbiguous},
		{"path-like app id", "Legacy", `[{"Name":"Legacy","AppID":"C:\\\\Tools\\\\app.exe"}]`, "", ErrAppUnverifiable},
		{"shell namespace injection", "Bad", `[{"Name":"Bad","AppID":"shell:AppsFolder"}]`, "", ErrAppUnverifiable},
		{"partial does not match", "Calc", `[{"Name":"Calculator","AppID":"package!App"}]`, "", ErrAppNotFound},
		{"malformed", "Calc", `{"Name":`, "", ErrAppUnverifiable},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := parseStartAppsAUMID(tc.app, []byte(tc.raw))
			if got != tc.want || (tc.err == nil && err != nil) || (tc.err != nil && !errors.Is(err, tc.err)) {
				t.Fatalf("parseStartAppsAUMID()=(%q,%v), want (%q,%v)", got, err, tc.want, tc.err)
			}
		})
	}
}

func TestValidWindowsAppID(t *testing.T) {
	for _, value := range []string{"package!App", "308046B0AF4A39CB;PrivateBrowsingAUMID", "Chrome._crx_fhbjgbifliehcddcbncdddomop"} {
		if !validWindowsAppID(value) {
			t.Fatalf("valid AppID rejected: %q", value)
		}
	}
	for _, value := range []string{"", "C:\\app.exe", "shell:AppsFolder", "bad/name", "bad\\name", "bad\nname"} {
		if validWindowsAppID(value) {
			t.Fatalf("invalid AppID accepted: %q", value)
		}
	}
}

func TestWindowsActivationNames(t *testing.T) {
	for input, want := range map[string]string{" Windows PowerShell ": "powershell", "PowerShell": "powershell", "paint": "mspaint", "mspaint.exe": "mspaint", "File Explorer": "explorer", "Command Prompt": "cmd", "Paint Tool": "paint tool", "Windows PowerShell ISE": "windows powershell ise"} {
		if got := windowsActivationName(input); got != want {
			t.Errorf("%q resolved to %q", input, got)
		}
	}
	if !errors.Is(errWindowsMultipleMatches, ErrAppAmbiguous) {
		t.Fatal("ambiguous activation must never launch")
	}
}

func TestDesktopBrowserFriendlyNamesUseInstalledRegistryOnly(t *testing.T) {
	for _, tc := range []struct{ name, alias string }{
		{"Microsoft Edge", "msedge"}, {"Edge", "msedge"}, {"Brave Browser", "brave"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var names []string
			got, err := resolveWindowsApp(t.Context(), tc.name, func(name string) (string, error) {
				names = append(names, name)
				if name == tc.alias {
					return "verified-installed-browser.exe", nil
				}
				return "", ErrAppNotFound
			}, nil, nil)
			if err != nil || got.path != "verified-installed-browser.exe" ||
				!reflect.DeepEqual(names, []string{tc.name, tc.alias}) {
				t.Fatalf("friendly-name lookup=%v result=%+v err=%v", names, got, err)
			}
			got, err = resolveWindowsApp(t.Context(), tc.name, func(string) (string, error) {
				return "", ErrAppNotFound
			}, nil, nil)
			if !errors.Is(err, ErrAppNotFound) || got.path != "" {
				t.Fatalf("missing registration must not invent a path: %+v %v", got, err)
			}
		})
	}
}

func TestParsePackagedApp(t *testing.T) {
	const calc, settings, notepad = "Microsoft.WindowsCalculator_8wekyb3d8bbwe!App", "windows.immersivecontrolpanel_cw5n1h2txyewy!microsoft.windows.immersivecontrolpanel", "Microsoft.WindowsNotepad_8wekyb3d8bbwe!App"
	list := `[{"Name":"M\u00e1y t\u00ednh","AppID":"` + calc + `"},
		{"Name":"Windows Security","AppID":"Microsoft.SecHealthUI_8wekyb3d8bbwe!SecHealthUI"},
		{"Name":"Settings","AppID":"Microsoft.AutoGenerated.{8E66BD49-EE30-5B64-E59D-4838E1A8063F}"},
		{"Name":"C\u00e0i \u0111\u1eb7t","AppID":"` + settings + `"},
		{"Name":"Notepad","AppID":"` + notepad + `"},
		{"Name":"Notes","AppID":"file://C:\\notes.html"},
		{"Name":"Tool","AppID":"{6D809377-6AF0-444B-8957-A3773F02200E}\\tool\\tool.exe"},
		{"Name":"Twin","AppID":"One.App_8wekyb3d8bbwe!App"},{"Name":"Twin","AppID":"Two.App_8wekyb3d8bbwe!App"}]`
	for _, test := range []struct {
		app, want string
		err       error
	}{
		{"Calculator", calc, nil},
		{" calculator ", calc, nil},
		{"M\u00e1y t\u00ednh", calc, nil}, // the name is in the language of Windows
		{"Settings", settings, nil},
		{"C\u00e0i \u0111\u1eb7t", settings, nil},
		{"Windows Security", "", ErrAppNotFound}, // protected
		{"notepad", notepad, nil},
		{"Notes", "", ErrAppNotFound},
		{"Tool", "", ErrAppNotFound},
		{"Twin", "", ErrAppAmbiguous},
		{"Calc", "", ErrAppNotFound},
		{"", "", ErrAppNotFound},
	} {
		if got, err := parsePackagedApp(test.app, []byte(list)); got != test.want || !errors.Is(err, test.err) {
			t.Errorf("%q: %q %v, want %q %v", test.app, got, err, test.want, test.err)
		}
	}
	if _, err := parsePackagedApp("Calculator", []byte("no list")); !errors.Is(err, ErrAppUnverifiable) {
		t.Errorf("a broken list: %v", err)
	}
}
