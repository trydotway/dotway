package computer

import (
	"context"
	"errors"
	"sync/atomic"
)

// AskOwnQuestion shows a question of Dotway itself on the badge. It reads
// nothing of the screen and never stands for a permission to control it.
func AskOwnQuestion(ctx context.Context, title string, vietnamese *atomic.Bool, prompt *PromptDecision) (OwnQuestion, error) {
	lease, err := winDesktop{}.BeginControl(WithLocalQuestion(ctx), ControlIndicatorRequest{
		Mode: ControlObserving, TaskTitle: title, Vietnamese: vietnamese, Prompt: prompt,
	})
	if err != nil {
		return nil, err
	}
	badge, ok := lease.(*windowsGoldenLease)
	if !ok {
		return nil, errors.Join(ErrUnavailable, lease.Close())
	}
	return badge, nil
}

var _ OwnQuestion = (*windowsGoldenLease)(nil)

// Failed: the window went away although nobody pressed Stop.
func (l *windowsGoldenLease) Failed() bool { return l.lost.Load() }
