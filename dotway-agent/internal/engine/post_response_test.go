package engine

import "testing"

func TestPostResponseActionIsRemovedBeforeSerialization(t *testing.T) {
	result := WithPostResponseAction(map[string]any{"status": "disconnecting"}, PostResponseDisconnectSession)
	if action := TakePostResponseAction(result); action != PostResponseDisconnectSession {
		t.Fatalf("action=%q, want disconnect", action)
	}
	if _, ok := result[postResponseActionKey]; ok {
		t.Fatal("internal post-response action remained in the public result")
	}
	if result["status"] != "disconnecting" {
		t.Fatalf("public result changed: %+v", result)
	}
	if action := TakePostResponseAction(result); action != PostResponseNone {
		t.Fatalf("post-response action replayed: %q", action)
	}
}

func TestPostResponseActionRejectsSynthesizedAndUnknownValues(t *testing.T) {
	for _, result := range []map[string]any{
		{postResponseActionKey: string(PostResponseDisconnectSession)},
		{postResponseActionKey: PostResponseAction("unknown")},
	} {
		if action := TakePostResponseAction(result); action != PostResponseNone {
			t.Fatalf("unrecognized internal action accepted: %q", action)
		}
		if _, ok := result[postResponseActionKey]; ok {
			t.Fatal("unrecognized internal action was not removed")
		}
	}
}
