package tools

import (
	"context"
	"fmt"
	"io"
	"net"
	"sync"
	"sync/atomic"
	"time"

	"dotway.dev/agent/internal/policy"
	"golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/knownhosts"
)

// SSHOptions is supplied by the authenticated transport, never serialized into
// tool results. No insecure host-key callback or automatic command replay exists.
type SSHOptions struct {
	Address, User     string
	KnownHostsFiles   []string
	Auth              []ssh.AuthMethod
	Timeout           time.Duration
	Command, Terminal string
	Columns, Rows     int
}
type sshBackend struct {
	client  *ssh.Client
	conn    net.Conn
	session *ssh.Session
	in      io.WriteCloser
	out     *io.PipeReader
	writer  *io.PipeWriter
	once    sync.Once
}

func (b *sshBackend) Read(p []byte) (int, error)     { return b.out.Read(p) }
func (b *sshBackend) Write(p []byte) (int, error)    { return b.in.Write(p) }
func (b *sshBackend) Resize(width, height int) error { return b.session.WindowChange(height, width) }
func (b *sshBackend) Wait() error                    { err := b.session.Wait(); _ = b.writer.Close(); return err }
func (b *sshBackend) Terminate() error {
	// Closing an SSH session sends EOF/HUP to the remote PTY. Remote daemonized
	// descendants require server-side supervision; we do not claim remote tree kill.
	if b.conn != nil {
		_ = b.conn.SetDeadline(time.Now().Add(250 * time.Millisecond))
	}
	_ = b.session.Signal(ssh.SIGKILL)
	return b.Close()
}
func (b *sshBackend) Close() error {
	b.once.Do(func() {
		_ = b.client.Close()
		_ = b.in.Close()
		_ = b.session.Close()
		_ = b.writer.Close()
		_ = b.out.Close()
	})
	return nil
}

var sshSessionID atomic.Int64

func StartSSH(ctx context.Context, opts SSHOptions) (int, error) {
	if opts.User == "" || opts.Address == "" || len(opts.Auth) == 0 || len(opts.KnownHostsFiles) == 0 {
		return 0, fmt.Errorf("SSH requires address, user, authentication and known_hosts")
	}
	if _, _, err := net.SplitHostPort(opts.Address); err != nil {
		return 0, fmt.Errorf("SSH address must include host and port")
	}
	if opts.Timeout <= 0 || opts.Timeout > 30*time.Second {
		opts.Timeout = 10 * time.Second
	}
	if opts.Columns == 0 {
		opts.Columns = 120
	}
	if opts.Rows == 0 {
		opts.Rows = 40
	}
	if opts.Columns < 1 || opts.Columns > 1000 || opts.Rows < 1 || opts.Rows > 1000 {
		return 0, fmt.Errorf("invalid SSH terminal dimensions")
	}
	mgr, err := policy.Global()
	if err != nil {
		return 0, err
	}
	// Remote command filtering is not a local OS boundary. Apply configured
	// syntactic controls, including interactive inputs, consistently.
	if err = mgr.CheckCommand(opts.Command); err != nil {
		return 0, err
	}
	callback, err := knownhosts.New(opts.KnownHostsFiles...)
	if err != nil {
		return 0, fmt.Errorf("known_hosts: %w", err)
	}
	if err = reserveSession(); err != nil {
		return 0, err
	}
	defer releaseReservation()
	dialCtx, cancel := context.WithTimeout(ctx, opts.Timeout)
	defer cancel()
	conn, err := (&net.Dialer{}).DialContext(dialCtx, "tcp", opts.Address)
	if err != nil {
		return 0, err
	}
	keep := false
	defer func() {
		if !keep {
			_ = conn.Close()
		}
	}()
	deadline, _ := dialCtx.Deadline()
	_ = conn.SetDeadline(deadline)
	// Cancellation must also interrupt a peer that stalls SSH negotiation.
	stop := context.AfterFunc(dialCtx, func() { _ = conn.Close() })
	defer stop()
	config := &ssh.ClientConfig{User: opts.User, Auth: opts.Auth, HostKeyCallback: callback, Timeout: opts.Timeout}
	c, chans, requests, err := ssh.NewClientConn(conn, opts.Address, config)
	if err != nil {
		return 0, fmt.Errorf("SSH handshake: %w", err)
	}
	client := ssh.NewClient(c, chans, requests)
	session, err := client.NewSession()
	if err != nil {
		client.Close()
		return 0, err
	}
	term := opts.Terminal
	if term == "" {
		term = "xterm-256color"
	}
	if err = session.RequestPty(term, opts.Rows, opts.Columns, ssh.TerminalModes{ssh.ECHO: 1, ssh.TTY_OP_ISPEED: 14400, ssh.TTY_OP_OSPEED: 14400}); err != nil {
		session.Close()
		client.Close()
		return 0, err
	}
	stdin, err := session.StdinPipe()
	if err != nil {
		session.Close()
		client.Close()
		return 0, err
	}
	reader, writer := io.Pipe()
	session.Stdout = writer
	session.Stderr = writer
	// Attach a reader before Start: a very verbose server can fill its SSH window.
	backend := &sshBackend{conn: conn, client: client, session: session, in: stdin, out: reader, writer: writer}
	if opts.Command == "" {
		err = session.Shell()
	} else {
		err = session.Start(opts.Command)
	}
	if err != nil {
		backend.Close()
		return 0, err
	}
	if err = dialCtx.Err(); err != nil {
		backend.Close()
		return 0, err
	}
	stop()
	_ = conn.SetDeadline(time.Time{})
	keep = true
	id := int((1 << 30) + sshSessionID.Add(1))
	attachSession(id, backend, "/bin/sh", true)
	mgr.Audit("ssh.start", "allowed", map[string]any{"session": id})
	return id, nil
}
