package computer

import "context"

type localQuestionKey struct{}

// WithLocalQuestion marks the one call that may show a question to the person
// at this device. It allows the badge, never a capture and never an input.
func WithLocalQuestion(ctx context.Context) context.Context {
	return context.WithValue(ctx, localQuestionKey{}, true)
}

// LocalQuestion reports the mark of WithLocalQuestion.
func LocalQuestion(ctx context.Context) bool {
	marked, _ := ctx.Value(localQuestionKey{}).(bool)
	return marked
}
