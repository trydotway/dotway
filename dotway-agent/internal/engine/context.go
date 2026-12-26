package engine

import (
	"context"
	"sync/atomic"
)

type ExecutionMeta struct {
	BadgeVietnamese *atomic.Bool `json:"-"`
	CorrelationID   string
	JobID           string
	Actor           string
	DeviceID        string
	// SessionID is a Gateway-authored, owner-bound opaque MCP session key.
	// It is not a bearer token and never comes from tool arguments.
	SessionID      string
	IdempotencyKey string
	// TaskTitle is what the caller says it works on, for the badge only. It is
	// shown on the owner's screen and never logged or sent back.
	TaskTitle string `json:"-"`
	// AgentName is the app the caller uses, like Claude or ChatGPT, for the
	// pointer on the owner's screen only. The Gateway knows it from the
	// connection; no tool argument can set it.
	AgentName string `json:"-"`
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
