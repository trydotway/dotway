package computer

import (
	"context"
	"errors"
)

// PersonAsker asks the person at this computer a question with Yes and No. The
// question is a window of Dotway itself, which no tool can control, and it does
// not take the keyboard from another program. Without an answer in time it is
// No, with ErrNoAnswer.
type PersonAsker interface {
	AskPerson(ctx context.Context, title, text string) (bool, error)
}

var ErrNoAnswer = errors.New("nobody answered the question on the screen")
