//go:build linux && !android

package computer

import (
	"context"
	"sync/atomic"
)

// AskOwnQuestion shows a question of Dotway itself: on the badge where this
// desktop has one, and otherwise as a notification with buttons.
func AskOwnQuestion(ctx context.Context, title string, vietnamese *atomic.Bool, prompt *PromptDecision) (OwnQuestion, error) {
	if ctx = WithLocalQuestion(ctx); waylandQuestion(ctx) {
		lease, err := beginWaylandBadge(ctx, ControlIndicatorRequest{Mode: ControlObserving, TaskTitle: title, Vietnamese: vietnamese, Prompt: prompt})
		if err != nil {
			return nil, err
		}
		if badge, ok := lease.(PromptCollapseLease); ok {
			return linuxQuestion{badge}, nil
		}
		_ = lease.Close()
	}
	return askByNotification(ctx, prompt)
}

type linuxQuestion struct{ PromptCollapseLease }

func (linuxQuestion) Failed() bool { return false }
