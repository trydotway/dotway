//go:build (!linux || android) && !windows && !darwin

package computer

import (
	"context"
	"fmt"

	"dotway.dev/agent/internal/desktopruntime"
)

func NewNativeUDRInputBackend(context.Context) (desktopruntime.InputBackend, error) {
	return nil, fmt.Errorf("%w: native UDR input is unavailable on this platform", ErrUnavailable)
}
