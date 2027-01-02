//go:build linux && !android && !(cgo && pipewire)

package computer

import (
	"context"
	"fmt"
)

func beginWaylandBadge(context.Context, ControlIndicatorRequest) (ControlLease, error) {
	return nil, fmt.Errorf("%w: the Dotway badge is not available in a Wayland session", ErrUnavailable)
}
