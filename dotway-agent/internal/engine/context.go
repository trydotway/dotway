package engine

import "context"

type ExecutionMeta struct {
	CorrelationID  string
	JobID          string
	Actor          string
	DeviceID       string
	IdempotencyKey string
	// ComputerUse is true only when the Gateway asserted, on this request
	// frame, that the device owner turned on Computer Use for this device.
	// Tool arguments can never set it.
	ComputerUse bool
	// Lifetime signal only. Never grants Computer Use or extends a request.
	SessionDone <-chan struct{} `json:"-"`
}

type executionMetaKey struct{}

func WithExecutionMeta(ctx context.Context, meta ExecutionMeta) context.Context {
	return context.WithValue(ctx, executionMetaKey{}, meta)
}

func ExecutionMetaFromContext(ctx context.Context) ExecutionMeta {
	if v, ok := ctx.Value(executionMetaKey{}).(ExecutionMeta); ok {
		return v
	}
	return ExecutionMeta{}
}
