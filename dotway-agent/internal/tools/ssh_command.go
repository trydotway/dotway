package tools

import (
	"context"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"time"

	"golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/agent"
	"mvdan.cc/sh/v3/syntax"
)

// Intercept a direct ssh invocation without introducing new public tool schemas.
// OpenSSH config/proxy/options are deliberately not approximated.
func nativeSSH(ctx context.Context, command string) (any, bool, error) {
	tree, err := syntax.NewParser().Parse(strings.NewReader(command), "")
	if err != nil || len(tree.Stmts) != 1 {
		return nil, false, nil
	}
	stmt := tree.Stmts[0]
	call, ok := stmt.Cmd.(*syntax.CallExpr)
	if !ok || len(call.Args) == 0 {
		return nil, false, nil
	}
	first, static := staticSSHWord(call.Args[0])
	if !static || filepathBase(first) != "ssh" {
		return nil, false, nil
	}
	if stmt.Background || stmt.Negated || len(stmt.Redirs) > 0 || len(call.Assigns) > 0 {
		return nil, true, fmt.Errorf("native SSH requires a direct invocation; use a separate terminal session for shell composition")
	}
	args := make([]string, 0, len(call.Args)-1)
	for _, word := range call.Args[1:] {
		value, static := staticSSHWord(word)
		if !static {
			return nil, true, fmt.Errorf("native SSH requires static connection arguments")
		}
		args = append(args, value)
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return nil, true, err
	}
	opts := SSHOptions{Timeout: 10 * time.Second, KnownHostsFiles: []string{filepath.Join(home, ".ssh", "known_hosts")}}
	port := "22"
	var keyfiles []string
	destination := ""
	for len(args) > 0 {
		arg := args[0]
		args = args[1:]
		if arg == "--" {
			if len(args) == 0 {
				return nil, true, fmt.Errorf("SSH destination required")
			}
			destination = args[0]
			args = args[1:]
			break
		}
		if !strings.HasPrefix(arg, "-") {
			destination = arg
			break
		}
		switch arg {
		case "-t", "-tt":
		case "-p", "-l", "-i":
			if len(args) == 0 {
				return nil, true, fmt.Errorf("missing SSH option argument")
			}
			switch arg {
			case "-p":
				port = args[0]
			case "-l":
				opts.User = args[0]
			case "-i":
				keyfiles = append(keyfiles, args[0])
			}
			args = args[1:]
		default:
			return nil, true, fmt.Errorf("unsupported native SSH option %q; use the authenticated SSHOptions adapter for advanced connections", arg)
		}
	}
	if destination == "" {
		return nil, true, fmt.Errorf("SSH destination required")
	}
	if at := strings.LastIndex(destination, "@"); at >= 0 {
		opts.User = destination[:at]
		destination = destination[at+1:]
	}
	if opts.User == "" {
		opts.User = os.Getenv("USER")
		if opts.User == "" {
			opts.User = os.Getenv("USERNAME")
		}
	}
	opts.Address = net.JoinHostPort(strings.Trim(destination, "[]"), port)
	opts.Command = strings.Join(args, " ")
	var agentConn net.Conn
	if socket := os.Getenv("SSH_AUTH_SOCK"); socket != "" {
		dialCtx, cancel := context.WithTimeout(ctx, time.Second)
		agentConn, err = (&net.Dialer{}).DialContext(dialCtx, "unix", socket)
		cancel()
		if err == nil {
			defer agentConn.Close()
			stopAgent := context.AfterFunc(ctx, func() { _ = agentConn.Close() })
			defer stopAgent()
			_ = agentConn.SetDeadline(time.Now().Add(time.Second))
			signers, signErr := agent.NewClient(agentConn).Signers()
			if signErr == nil && len(signers) > 0 {
				opts.Auth = append(opts.Auth, ssh.PublicKeys(signers...))
			}
			_ = agentConn.SetDeadline(time.Now().Add(opts.Timeout))
		}
	}
	explicitKeys := len(keyfiles) > 0
	if !explicitKeys {
		for _, name := range []string{"id_ed25519", "id_ecdsa", "id_rsa"} {
			keyfiles = append(keyfiles, filepath.Join(home, ".ssh", name))
		}
	}
	for _, path := range keyfiles {
		f, err := os.Open(path)
		if err != nil {
			if explicitKeys {
				return nil, true, fmt.Errorf("SSH identity unavailable")
			}
			continue
		}
		raw, err := io.ReadAll(io.LimitReader(f, 64*1024+1))
		f.Close()
		if err != nil || len(raw) > 64*1024 {
			return nil, true, fmt.Errorf("SSH identity exceeds bounded input")
		}
		signer, err := ssh.ParsePrivateKey(raw)
		for i := range raw {
			raw[i] = 0
		}
		if err != nil {
			if explicitKeys {
				return nil, true, fmt.Errorf("SSH identity needs an agent-managed signer or is invalid")
			}
			continue
		}
		opts.Auth = append(opts.Auth, ssh.PublicKeys(signer))
	}
	if len(opts.Auth) == 0 {
		return nil, true, fmt.Errorf("SSH authentication unavailable; configure ssh-agent or a broker-managed SSHOptions signer")
	}
	pid, err := StartSSH(ctx, opts)
	if err != nil {
		return nil, true, err
	}
	s := getSession(pid)
	if err = waitSession(ctx, s, 0, 500*time.Millisecond, false); err != nil {
		_ = s.terminate()
		return nil, true, err
	}
	s.readMu.Lock()
	page := s.Output.page(s.Cursor, 0, readLineLimit())
	s.Cursor = page.NextByte
	s.readMu.Unlock()
	return processResult(s, page, true), true, nil
}
func staticSSHWord(w *syntax.Word) (string, bool) {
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
			v, ok := staticSSHWord(&syntax.Word{Parts: p.Parts})
			if !ok {
				return "", false
			}
			b.WriteString(v)
		default:
			return "", false
		}
	}
	return b.String(), true
}
