package policy

import (
	"fmt"
	"mvdan.cc/sh/v3/syntax"
	"path/filepath"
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
		for _, marker := range []string{"$(", "invoke-expression", "iex ", "start-process", "invoke-command", "scriptblock", "&("} {
			if strings.Contains(lower, marker) {
				return fmt.Errorf("dynamic PowerShell execution denied in restricted mode")
			}
		}
	} else if strings.ContainsAny(command, "%!") {
		return fmt.Errorf("dynamic cmd expansion denied in restricted mode")
	}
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
			case "find":
				err = fmt.Errorf("indirect execution %q denied in restricted mode; use list_directory, start_search or read_file for authorized file audits", name)
			case "eval", "source", ".", "xargs", "busybox", "parallel", "alias", "shopt":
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
