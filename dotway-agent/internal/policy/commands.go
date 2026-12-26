package policy

import (
	"fmt"
	"mvdan.cc/sh/v3/syntax"
	"path/filepath"
	"regexp"
	"strings"
)

// Optional administrative policy; never an OS sandbox.
func (m *Manager) CheckCommand(command string) error {
	return m.CheckCommandForShell(command, "/bin/bash")
}
func (m *Manager) CheckCommandForShell(command, shell string) error {
	cfg := m.Config()
	if len(cfg.BlockedCommands) == 0 {
		return nil
	}
	blocked := map[string]bool{}
	for _, s := range cfg.BlockedCommands {
		blocked[programName(s)] = true
	}
	name := programName(shell)
	var err error
	switch {
	case supportsPOSIXRestrictedShell(shell):
		err = inspectCommand(command, blocked, 0)
	case name == "powershell" || name == "pwsh":
		err = inspectWindowsCommand(command, blocked, true)
	case name == "cmd":
		err = inspectWindowsCommand(command, blocked, false)
	default:
		m.Audit("command.execute", "denied", map[string]any{"reason": "unsupported_shell"})
		return fmt.Errorf("blockedCommands cannot inspect %q; unsupported in restricted mode", name)
	}
	outcome := "allowed"
	if err != nil {
		outcome = "denied"
	}
	m.Audit("command.execute", outcome, map[string]any{"shell": name})
	return err
}

func supportsRestrictedShell(shell string) bool {
	name := programName(shell)
	return supportsPOSIXRestrictedShell(shell) || name == "powershell" || name == "pwsh" || name == "cmd"
}

func supportsPOSIXRestrictedShell(shell string) bool {
	switch programName(shell) {
	case "bash", "sh", "dash", "ksh":
		return true
	default:
		return false
	}
}

func inspectWindowsCommand(command string, blocked map[string]bool, powershell bool) error {
	if len(command) > 1024*1024 {
		return fmt.Errorf("restricted command exceeds inspection budget")
	}
	lower := strings.ToLower(command)
	if strings.IndexByte(command, 0) >= 0 {
		return fmt.Errorf("restricted command contains NUL")
	}
	if powershell {
		if strings.ContainsRune(command, rune(96)) {
			return fmt.Errorf("dynamic PowerShell execution denied in restricted mode")
		}
		lower = plainSubexpression.ReplaceAllString(lower, "")
		for _, marker := range []string{"$(", "invoke-expression", "iex ", "start-process", "invoke-command", "scriptblock", "&("} {
			if strings.Contains(lower, marker) {
				return fmt.Errorf("dynamic PowerShell execution denied in restricted mode")
			}
		}
	} else if strings.ContainsAny(command, "%!") {
		return fmt.Errorf("dynamic cmd expansion denied in restricted mode")
	}
	command = developerSubcommand.ReplaceAllString(command, "$1$2$3")
	fields := strings.FieldsFunc(command, func(r rune) bool {
		switch r {
		case ' ', '\t', '\r', '\n', ';', '|', '&', '(', ')', '{', '}', ',', '"', '\'', '=':
			return true
		default:
			return false
		}
	})
	for _, field := range fields {
		name := programName(strings.Trim(field, "[]"))
		if blocked[name] {
			return fmt.Errorf("Command not allowed: %q is in the blockedCommands setting", name)
		}
		switch name {
		case "powershell", "pwsh", "cmd", "wscript", "cscript":
			return fmt.Errorf("nested shell %q denied in restricted mode", name)
		}
	}
	return nil
}

func programName(s string) string {
	s = strings.ToLower(filepath.Base(strings.ReplaceAll(s, `\`, "/")))
	for _, ext := range []string{".exe", ".cmd", ".bat", ".com", ".ps1"} {
		s = strings.TrimSuffix(s, ext)
	}
	return s
}
func staticWord(w *syntax.Word) (string, bool) {
	var b strings.Builder
	for _, part := range w.Parts {
		switch p := part.(type) {
		case *syntax.Lit:
			for i := 0; i < len(p.Value); i++ {
				if p.Value[i] == '\\' && i+1 < len(p.Value) {
					i++
				}
				b.WriteByte(p.Value[i])
			}
		case *syntax.SglQuoted:
			if p.Dollar {
				return "", false
			}
			b.WriteString(p.Value)
		case *syntax.DblQuoted:
			text, ok := staticWord(&syntax.Word{Parts: p.Parts})
			if !ok {
				return "", false
			}
			b.WriteString(text)
		default:
			return "", false
		}
	}
	return b.String(), true
}
func inspectCommand(command string, blocked map[string]bool, depth int) error {
	if depth > 8 || len(command) > 1024*1024 {
		return fmt.Errorf("restricted command exceeds inspection budget")
	}
	tree, err := syntax.NewParser(syntax.Variant(syntax.LangBash)).Parse(strings.NewReader(command), "")
	if err != nil {
		return fmt.Errorf("restricted command cannot be parsed: %w", err)
	}
	syntax.Walk(tree, func(n syntax.Node) bool {
		if err != nil {
			return false
		}
		call, ok := n.(*syntax.CallExpr)
		if !ok || len(call.Args) == 0 {
			return true
		}
		args := make([]string, len(call.Args))
		for i, w := range call.Args {
			value, static := staticWord(w)
			if i == 0 && !static {
				err = fmt.Errorf("dynamic command name denied in restricted mode")
				return false
			}
			if !static {
				value = ""
			}
			args[i] = value
		}
		for len(args) > 0 {
			if args[0] == "" || strings.ContainsAny(args[0], "*?[") {
				err = fmt.Errorf("dynamic wrapper or globbed command denied in restricted mode")
				return false
			}
			name := programName(args[0])
			if blocked[name] {
				err = fmt.Errorf("Command not allowed: %q is in the blockedCommands setting", name)
				return false
			}
			if name == "env" || name == "command" || name == "exec" || name == "builtin" {
				args = args[1:]
				for len(args) > 0 && (strings.HasPrefix(args[0], "-") || (name == "env" && strings.Contains(args[0], "="))) {
					if strings.HasPrefix(args[0], "-") && args[0] != "--" && args[0] != "-i" && args[0] != "--ignore-environment" {
						err = fmt.Errorf("opaque wrapper option denied in restricted mode")
						return false
					}
					args = args[1:]
				}
				continue
			}
			switch name {
			case "find", "xargs":
				inner, reason := indirectCommands(name, args[1:])
				if reason != "" {
					err = fmt.Errorf("indirect execution %q denied in restricted mode: %s", name, reason)
				}
				for _, command := range inner {
					if blocked[command] {
						err = fmt.Errorf("Command not allowed: %q is in the blockedCommands setting", command)
					}
				}
			case "eval", "source", ".", "busybox", "parallel", "alias", "shopt":
				err = fmt.Errorf("indirect execution %q denied in restricted mode", name)
			case "bash", "sh", "dash", "ksh":
				// Starting an interactive shell is a supported Dotway workflow.
				// When a nested shell executes a static -c payload, recursively
				// inspect that payload so quoting/chaining cannot bypass the deny set.
				for i := 1; i+1 < len(args); i++ {
					if args[i] == "-c" && args[i+1] != "" {
						err = inspectCommand(args[i+1], blocked, depth+1)
						break
					}
				}
			case "python", "python3", "node", "perl", "ruby", "php":
				// Interpreter source is not shell syntax. Treat blockedCommands as
				// a command-launch policy, not a language sandbox; privileged
				// operations remain isolated behind the authenticated broker.
			case "zsh", "fish", "cmd", "powershell", "pwsh", "wscript", "cscript":
				err = fmt.Errorf("unsupported nested shell denied in restricted mode")
			}
			break
		}
		return err == nil
	})
	return err
}

// plainFileTools run nothing else, whatever arguments they are given. Only
// these may follow "find -exec" and "xargs", because their arguments come from
// file names and input that nobody has inspected.
var plainFileTools = map[string]bool{
	"basename": true, "cat": true, "chmod": true, "cksum": true, "cp": true, "cut": true, "dirname": true, "du": true,
	"echo": true, "egrep": true, "fgrep": true, "file": true, "gofmt": true, "grep": true, "head": true, "jq": true,
	"ls": true, "md5sum": true, "mkdir": true, "mv": true, "printf": true, "readlink": true, "realpath": true, "rm": true,
	"sha1sum": true, "sha256sum": true, "stat": true, "tail": true, "touch": true, "tr": true, "uniq": true, "wc": true,
}

// indirectCommands returns the commands that find or xargs start, or the
// reason why that cannot be told.
func indirectCommands(name string, args []string) ([]string, string) {
	if name == "find" {
		var found []string
		for i, arg := range args {
			switch arg {
			case "-exec", "-execdir", "-ok", "-okdir":
				if i+1 >= len(args) || !plainFileTools[args[i+1]] {
					return nil, arg + " may only start a plain file tool such as grep, cat or rm"
				}
				found = append(found, args[i+1])
			case "": // not static, it could be -exec
				return nil, "an argument is computed"
			}
		}
		return found, ""
	}
	for i := 0; i < len(args); i++ {
		arg := args[i]
		switch {
		case arg == "":
			return nil, "an argument is computed"
		case arg == "-n" || arg == "-P" || arg == "-L" || arg == "-I" || arg == "-d" || arg == "-s":
			i++
		case arg == "-0" || arg == "-r" || arg == "-t" || arg == "-x" || arg == "-0r" || arg == "-r0" ||
			arg == "--null" || arg == "--no-run-if-empty" || arg == "--verbose":
		case len(arg) > 2 && arg[0] == '-' && strings.ContainsRune("nPLId", rune(arg[1])):
		case strings.HasPrefix(arg, "-"):
			return nil, "unknown option " + arg
		case plainFileTools[arg]:
			return []string{arg}, ""
		default:
			return nil, "it may only start a plain file tool such as grep, cat or rm"
		}
	}
	return nil, "" // xargs alone echoes
}

// "$($p.Id)" in a string reads a variable or its properties and runs nothing.
var plainSubexpression = regexp.MustCompile(`\$\(\s*\$[A-Za-z_][\w:]*(?:\.[A-Za-z_]\w*|\[\s*-?\d+\s*\])*\s*\)`)

// "git init" and "dotnet format" are not the programs init and format: the word
// stands right behind the tool, so it can only be its argument.
var developerSubcommand = regexp.MustCompile(`(?i)(^|[\s;|&({])((?:bun|cargo|dart|deno|docker|dotnet|flutter|git|go mod|gradle|npm|pnpm|poetry|terraform|tofu|uv|yarn)(?:\.exe|\.cmd)?[ \t]+)(?:init|format)($|[\s;|&)}])`)
