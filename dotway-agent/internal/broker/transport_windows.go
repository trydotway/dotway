//go:build windows

package broker

import (
	"context"
	"net"

	"github.com/Microsoft/go-winio"
)

func listenEndpoint(c Config) (net.Listener, error) {
	return winio.ListenPipe(c.Endpoint, &winio.PipeConfig{
		SecurityDescriptor: "D:P(A;;GA;;;SY)(A;;GA;;;BA)(A;;GRGW;;;IU)",
		MessageMode:        false,
		InputBufferSize:    65536,
		OutputBufferSize:   65536,
	})
}

func removeEndpoint(Config) {}

func dialEndpoint(ctx context.Context, endpoint string) (net.Conn, error) {
	return winio.DialPipeContext(ctx, endpoint)
}
