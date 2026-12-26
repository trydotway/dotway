package remote

import (
	"bytes"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"testing"

	"github.com/coder/websocket"
)

func binaryMessage(head string, data ...byte) []byte {
	return append(append(binary.BigEndian.AppendUint32(nil, uint32(len(head))), head...), data...)
}

func TestFileDataLeavesAsItIs(t *testing.T) {
	data := bytes.Repeat([]byte{0, 255, '"', '\\'}, 1000)
	response := map[string]any{"data": data, "encoding": "deflate", "plain_bytes": 9000}
	frame := Frame{Type: "result", ID: "1", Response: response}

	kind, message, err := encodeFrame(frame, true)
	if err != nil || kind != websocket.MessageBinary || !bytes.HasSuffix(message, data) || len(message) > len(data)+200 {
		t.Fatalf("%v, %d bytes, %v", kind, len(message), err)
	}
	var head Frame
	if err = json.Unmarshal(message[4:4+binary.BigEndian.Uint32(message)], &head); err != nil || head.ID != "1" || head.Response["encoding"] != "deflate" || head.Response["data"] != nil {
		t.Fatalf("%+v %v", head, err)
	}
	if len(response) != 3 {
		t.Error("the response of the caller was changed")
	}

	// An older Gateway gets what it knows.
	kind, message, err = encodeFrame(frame, false)
	if err != nil || kind != websocket.MessageText || json.Unmarshal(message, &head) != nil || head.Response["data"] != base64.StdEncoding.EncodeToString(data) {
		t.Fatalf("%v %v", kind, err)
	}
	// Everything else stays JSON.
	kind, _, err = encodeFrame(Frame{Type: "result", Response: map[string]any{"data": "text"}}, true)
	if err != nil || kind != websocket.MessageText {
		t.Fatalf("%v %v", kind, err)
	}
}

func TestBinaryFrameOfTheGateway(t *testing.T) {
	const request = `{"type":"request","endpoint":"file-transfer","payload":{"op":"write"}}`
	var frame Frame
	if err := decodeFrame(websocket.MessageBinary, binaryMessage(request, 0, 1, 2), true, &frame); err != nil ||
		!bytes.Equal(frame.Payload["data"].([]byte), []byte{0, 1, 2}) || frame.Payload["op"] != "write" {
		t.Fatalf("%+v %v", frame, err)
	}
	for name, message := range map[string][]byte{
		"nothing":             {},
		"no head":             {0, 0, 1},
		"longer than it is":   {0, 0, 0, 200, '{', '}'},
		"length of 4 GB":      {255, 255, 255, 255, '{', '}'},
		"no JSON":             binaryMessage("data"),
		"the data twice":      binaryMessage(`{"type":"request","endpoint":"file-transfer","payload":{"data":"AA=="}}`, 1),
		"data for a tool":     binaryMessage(`{"type":"request","endpoint":"call","payload":{}}`, 1),
		"data without a call": binaryMessage(`{"type":"badge_locale","payload":{}}`, 1),
	} {
		if err := decodeFrame(websocket.MessageBinary, message, true, new(Frame)); err == nil {
			t.Errorf("%s was accepted", name)
		}
	}
	if decodeFrame(websocket.MessageBinary, binaryMessage(request, 1), false, new(Frame)) == nil {
		t.Error("a Gateway that did not offer binary frames sent one")
	}
}
