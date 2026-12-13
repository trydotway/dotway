//go:build !windows

package broker

import (
	"context"
	"net"
	"os"
)

func listenEndpoint(c Config) (net.Listener, error) {
	_ = os.Remove(c.Endpoint)
	ln, err := net.Listen("unix", c.Endpoint)
	if err != nil {
		return nil, err
	}
	if err := os.Chmod(c.Endpoint, 0o660); err != nil {
		_ = ln.Close()
		return nil, err
	}
	if c.SocketGID != nil {
		if err := os.Chown(c.Endpoint, 0, *c.SocketGID); err != nil {
			_ = ln.Close()
			return nil, err
		}
	}
	return ln, nil
}

func removeEndpoint(c Config) { _ = os.Remove(c.Endpoint) }

func dialEndpoint(ctx context.Context, endpoint string) (net.Conn, error) {
	var d net.Dialer
	return d.DialContext(ctx, "unix", endpoint)
}
