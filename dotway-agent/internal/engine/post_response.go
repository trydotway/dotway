package engine

// PostResponseAction is an internal Agent transport instruction. It is never
// part of the MCP result sent to the Gateway and cannot be supplied through
// tool arguments.
type PostResponseAction string

const (
	PostResponseNone              PostResponseAction = ""
	PostResponseDisconnectSession PostResponseAction = "disconnect_session"
	postResponseActionKey                            = "_dotway_internal_post_response_action"
)

// WithPostResponseAction attaches an internal action to a tool result. The
// transport MUST call TakePostResponseAction before serializing the result.
func WithPostResponseAction(result map[string]any, action PostResponseAction) map[string]any {
	if result == nil {
		result = map[string]any{}
	}
	if action != PostResponseNone {
		result[postResponseActionKey] = action
	}
	return result
}

// TakePostResponseAction removes and returns a recognized internal action.
// Unknown or externally synthesized string values are discarded and do not
// trigger lifecycle behavior.
func TakePostResponseAction(result map[string]any) PostResponseAction {
	if result == nil {
		return PostResponseNone
	}
	raw, ok := result[postResponseActionKey]
	delete(result, postResponseActionKey)
	if !ok {
		return PostResponseNone
	}
	action, ok := raw.(PostResponseAction)
	if !ok {
		return PostResponseNone
	}
	switch action {
	case PostResponseDisconnectSession:
		return action
	default:
		return PostResponseNone
	}
}
