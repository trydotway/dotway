//go:build android || (!darwin && !windows && !linux)

package computer

import (
	"context"
	"sync/atomic"
)

func AskOwnQuestion(context.Context, string, *atomic.Bool, *PromptDecision) (OwnQuestion, error) {
	return nil, ErrUnavailable
}
