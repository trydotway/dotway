package computer

import (
	"context"
	"errors"
	"time"
)

// badgePatchBound limits how long a finished screenshot may wait for the
// windows behind the Agent's badge to be rendered again.
const badgePatchBound = 500 * time.Millisecond

// hideBadge removes the Agent's own badge from a finished full-display image.
// The badge shows only Dotway's status and the title that the AI client sent,
// so a slow, hung or moving window behind it must not cost the caller the
// whole screenshot. After one retry the image is returned with the badge.
func hideBadge(ctx context.Context, patch func(context.Context) error) error {
	bounded, cancel := context.WithTimeout(ctx, badgePatchBound)
	defer cancel()
	for range 2 {
		if err := patch(bounded); err == nil || !errors.Is(err, ErrWindowChanging) || bounded.Err() != nil {
			break
		}
	}
	return ctx.Err()
}
