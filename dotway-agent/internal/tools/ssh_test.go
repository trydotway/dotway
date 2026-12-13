package tools

import (
	"bufio"
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/pem"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"dotway.dev/agent/internal/policy"
	"golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/knownhosts"
)

func sshFixture(t *testing.T) (SSHOptions, <-chan bool) {
	t.Helper()
	_, private, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	signer, err := ssh.NewSignerFromKey(private)
	if err != nil {
		t.Fatal(err)
	}
	serverConfig := &ssh.ServerConfig{PublicKeyCallback: func(meta ssh.ConnMetadata, key ssh.PublicKey) (*ssh.Permissions, error) {
		if meta.User() != "fixture" || !bytes.Equal(key.Marshal(), signer.PublicKey().Marshal()) {
			return nil, fmt.Errorf("invalid fixture identity")
		}
		return nil, nil
	}}
	serverConfig.AddHostKey(signer)
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	resized := make(chan bool, 10)
	var wg sync.WaitGroup
	var connections sync.Map
	wg.Add(1)
	go func() {
		defer wg.Done()
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			connections.Store(conn, true)
			wg.Add(1)
			go func() {
				defer wg.Done()
				defer conn.Close()
				defer connections.Delete(conn)
				_, channels, requests, err := ssh.NewServerConn(conn, serverConfig)
				if err != nil {
					return
				}
				go ssh.DiscardRequests(requests)
				for incoming := range channels {
					if incoming.ChannelType() != "session" {
						incoming.Reject(ssh.UnknownChannelType, "session only")
						continue
					}
					ch, reqs, err := incoming.Accept()
					if err != nil {
						continue
					}
					wg.Add(1)
					go func() {
						defer wg.Done()
						defer ch.Close()
						for req := range reqs {
							switch req.Type {
							case "pty-req":
								_ = req.Reply(true, nil)
							case "window-change":
								select {
								case resized <- true:
								default:
								}
								_ = req.Reply(true, nil)
							case "shell":
								_ = req.Reply(true, nil)
								wg.Add(1)
								go func() {
									defer wg.Done()
									defer ch.Close()
									_, _ = ch.Write([]byte("fixture> "))
									scan := bufio.NewScanner(ch)
									for scan.Scan() {
										_, _ = fmt.Fprintf(ch, "RESULT:%s\nfixture> ", scan.Text())
									}
								}()
							default:
								_ = req.Reply(false, nil)
							}
						}
					}()
				}
			}()
		}
	}()
	t.Cleanup(func() {
		listener.Close()
		connections.Range(func(key, value any) bool { key.(net.Conn).Close(); return true })
		wg.Wait()
	})
	known := filepath.Join(t.TempDir(), "known_hosts")
	if err = os.WriteFile(known, []byte(knownhosts.Line([]string{listener.Addr().String()}, signer.PublicKey())+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	block, err := ssh.MarshalPrivateKey(private, "test fixture only")
	if err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(filepath.Join(filepath.Dir(known), "id_ed25519"), pem.EncodeToMemory(block), 0o600); err != nil {
		t.Fatal(err)
	}
	return SSHOptions{Address: listener.Addr().String(), User: "fixture", KnownHostsFiles: []string{known}, Auth: []ssh.AuthMethod{ssh.PublicKeys(signer)}, Timeout: time.Second}, resized
}
func TestSSHPTYLifecycleAndHostVerification(t *testing.T) {
	opts, resized := sshFixture(t)
	pid, err := StartSSH(context.Background(), opts)
	if err != nil {
		t.Fatal(err)
	}
	defer closeSession(t, pid)
	result, err := readProcessOutput(context.Background(), map[string]any{"pid": pid, "timeout_ms": 1000})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(extractText(result), "fixture>") {
		t.Fatal(result)
	}
	for i := 0; i < 3; i++ {
		result, err = interactWithProcess(context.Background(), map[string]any{"pid": pid, "input": fmt.Sprint(i), "timeout_ms": 1000})
		if err != nil || !strings.Contains(extractText(result), fmt.Sprint("RESULT:", i)) {
			t.Fatal(result, err)
		}
	}
	if err = ResizeSession(pid, 100, 32); err != nil {
		t.Fatal(err)
	}
	select {
	case <-resized:
	case <-time.After(time.Second):
		t.Fatal("missing SSH window-change")
	}
	unknown := filepath.Join(t.TempDir(), "known_hosts")
	if err = os.WriteFile(unknown, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	opts.KnownHostsFiles = []string{unknown}
	if _, err = StartSSH(context.Background(), opts); err == nil {
		t.Fatal("unknown host accepted")
	}
	opts.KnownHostsFiles = nil
	if _, err = StartSSH(context.Background(), opts); err == nil {
		t.Fatal("missing known_hosts accepted")
	}
}
func TestSSHHandshakeTimeout(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	done := make(chan struct{})
	go func() {
		defer close(done)
		conn, err := listener.Accept()
		if err != nil {
			return
		}
		defer conn.Close()
		var b [1024]byte
		for {
			if _, err = conn.Read(b[:]); err != nil {
				return
			}
		}
	}()
	known := filepath.Join(t.TempDir(), "known_hosts")
	os.WriteFile(known, nil, 0o600)
	start := time.Now()
	_, err = StartSSH(context.Background(), SSHOptions{Address: listener.Addr().String(), User: "fixture", KnownHostsFiles: []string{known}, Auth: []ssh.AuthMethod{ssh.Password("fixture-only")}, Timeout: 50 * time.Millisecond})
	if err == nil || time.Since(start) > time.Second {
		t.Fatal("unbounded handshake", err)
	}
	<-done
}

func TestNativeSSHStartProcessRoute(t *testing.T) {
	opts, _ := sshFixture(t)
	home := t.TempDir()
	if err := os.Mkdir(filepath.Join(home, ".ssh"), 0o700); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(opts.KnownHostsFiles[0])
	if err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(filepath.Join(home, ".ssh", "known_hosts"), raw, 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("SSH_AUTH_SOCK", "")
	host, port, err := net.SplitHostPort(opts.Address)
	if err != nil {
		t.Fatal(err)
	}
	key := filepath.Join(filepath.Dir(opts.KnownHostsFiles[0]), "id_ed25519")
	command := fmt.Sprintf("ssh -p %s -i '%s' fixture@%s", port, key, host)
	shells := []string{"ssh"}
	if runtime.GOOS != "windows" {
		shells = append(shells, "/bin/bash")
	}
	for _, shell := range shells {
		t.Run(shell, func(t *testing.T) {
			result, err := startProcess(t.Context(), map[string]any{"command": command, "shell": shell, "timeout_ms": 1000})
			if err != nil {
				t.Fatal(err)
			}
			pid := resultPID(t, result)
			defer closeSession(t, pid)
			if pid < 1<<30 || !strings.Contains(extractText(result), "fixture>") {
				t.Fatalf("native SSH route did not start the fixture PTY: %v", result)
			}
			_, err = interactWithProcess(t.Context(), map[string]any{
				"pid": pid, "input": "sudo fixture", "timeout_ms": 1000,
			})
			if err == nil || !strings.Contains(err.Error(), "blockedCommands setting") {
				t.Fatalf("remote terminal input did not retain policy enforcement: %v", err)
			}
		})
	}
	_, err = startProcess(t.Context(), map[string]any{
		"command": command + " 'sudo fixture'", "shell": "ssh", "timeout_ms": 1000,
	})
	if err == nil || !strings.Contains(err.Error(), "blockedCommands setting") {
		t.Fatalf("remote command did not retain policy enforcement: %v", err)
	}
	if err := os.WriteFile(filepath.Join(home, ".ssh", "known_hosts"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	_, err = startProcess(t.Context(), map[string]any{
		"command": command, "shell": "ssh", "timeout_ms": 1000,
	})
	if err == nil || !strings.Contains(err.Error(), "knownhosts: key is unknown") {
		t.Fatalf("explicit SSH transport accepted an untrusted host: %v", err)
	}
}

func TestNativeSSHTransportFailsClosed(t *testing.T) {
	tests := []struct {
		name    string
		shell   string
		command string
		want    string
	}{
		{"local command", "ssh", "printf fixture", "requires a direct ssh invocation"},
		{"shell composition", "ssh", "ssh fixture@127.0.0.1 && printf fixture", "requires a direct ssh invocation"},
		{"unsupported option", "ssh", "ssh -o fixture fixture@127.0.0.1", "unsupported native SSH option"},
		{"explicit PowerShell", "powershell.exe", "ssh fixture@127.0.0.1", "unsupported in restricted mode"},
		{"explicit zsh", "zsh", "printf fixture", "unsupported in restricted mode"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			_, err := startProcess(t.Context(), map[string]any{
				"command": test.command, "shell": test.shell, "timeout_ms": 1000,
			})
			if err == nil || !strings.Contains(err.Error(), test.want) {
				t.Fatalf("want %q denial, got %v", test.want, err)
			}
		})
	}
}

func TestNativeSSHTransportHonorsBlockedSSH(t *testing.T) {
	m, err := policy.Global()
	if err != nil {
		t.Fatal(err)
	}
	blocked := m.Config().BlockedCommands
	t.Cleanup(func() {
		if err := m.Set("blockedCommands", blocked); err != nil {
			t.Error(err)
		}
	})
	if err := m.Set("blockedCommands", append(m.Config().BlockedCommands, "ssh")); err != nil {
		t.Fatal(err)
	}
	_, err = startProcess(t.Context(), map[string]any{
		"command": "ssh fixture@127.0.0.1", "shell": "ssh", "timeout_ms": 1000,
	})
	if err == nil || !strings.Contains(err.Error(), "blockedCommands setting") {
		t.Fatalf("explicit transport did not honor the ssh deny: %v", err)
	}
}
