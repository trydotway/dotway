package tools

import (
	"context"
	"time"

	"dotway.dev/agent/internal/computer"
	"dotway.dev/agent/internal/engine"
)

const (
	// A Gateway that does not say which app calls leaves only the conversation
	// to tell two agents apart, and some apps begin a new one with every call.
	namelessStay = 10 * time.Second
	// A player thinks for a while, and its pointer rests on its last move.
	playerStay = 5 * time.Minute
)

// agentOf is whose pointer moves during a call. One app has one pointer, also
// with several chats.
func agentOf(ctx context.Context) computer.AgentIdentity {
	meta := engine.ExecutionMetaFromContext(ctx)
	name, err := normalizeTaskTitle(meta.AgentName)
	if err != nil || name == "" {
		return computer.AgentIdentity{Key: "chat " + meta.SessionID, Name: "AI", Stay: namelessStay}
	}
	return computer.AgentIdentity{Key: "app " + name, Name: name, App: name, Stay: computer.IndicatorStandby}
}

// playerOf shows the name that the person has read in the question about the
// game. The colour still belongs to the app, if it is known.
func playerOf(ctx context.Context, player string) context.Context {
	id := agentOf(ctx)
	if name, err := normalizeTaskTitle(player); err == nil && name != "" {
		id.Name = name
		if id.App == "" {
			id.Key, id.App = "player "+name, name
		}
	}
	id.Stay = playerStay
	return computer.WithAgentIdentity(ctx, id)
}
