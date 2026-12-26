package remote

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"maps"

	"github.com/coder/websocket"
)

// BinaryFrameFeature tells the Gateway that file data may travel as it is. In
// JSON it grows by a third. Such a message is binary: four bytes with the
// length of the frame, the frame in JSON, the data. The data belongs to
// payload.data of a request and to response.data of a result.
const BinaryFrameFeature = "binary_frame_v1"

const binaryFrameHead = 4

var errInvalidBinaryFrame = errors.New("Dotway Gateway sent an invalid binary frame")

// encodeFrame keeps to JSON for a Gateway that did not offer binary frames.
// There encoding/json writes the same bytes as base64.
func encodeFrame(frame Frame, binaryFrames bool) (websocket.MessageType, []byte, error) {
	data, ok := frame.Response["data"].([]byte)
	if !binaryFrames || !ok {
		message, err := json.Marshal(frame)
		return websocket.MessageText, message, err
	}
	frame.Response = maps.Clone(frame.Response)
	delete(frame.Response, "data")
	head, err := json.Marshal(frame)
	if err != nil {
		return 0, nil, err
	}
	message := make([]byte, binaryFrameHead, binaryFrameHead+len(head)+len(data))
	binary.BigEndian.PutUint32(message, uint32(len(head)))
	return websocket.MessageBinary, append(append(message, head...), data...), nil
}

func decodeFrame(kind websocket.MessageType, message []byte, binaryFrames bool, frame *Frame) error {
	if kind == websocket.MessageText {
		return json.Unmarshal(message, frame)
	}
	if !binaryFrames || len(message) < binaryFrameHead {
		return errInvalidBinaryFrame
	}
	size, rest := uint64(binary.BigEndian.Uint32(message)), message[binaryFrameHead:]
	if size > uint64(len(rest)) {
		return errInvalidBinaryFrame
	}
	if err := json.Unmarshal(rest[:size], frame); err != nil {
		return err
	}
	if _, twice := frame.Payload["data"]; twice || frame.Type != "request" || frame.Endpoint != "file-transfer" {
		return errInvalidBinaryFrame
	}
	if frame.Payload == nil {
		frame.Payload = map[string]any{}
	}
	frame.Payload["data"] = rest[size:]
	return nil
}

func (s *session) readFrame(ctx context.Context, frame *Frame) error {
	kind, message, err := s.conn.Read(ctx)
	if err != nil {
		return err
	}
	if err = decodeFrame(kind, message, s.binaryFrames, frame); err != nil {
		_ = s.conn.Close(websocket.StatusInvalidFramePayloadData, "invalid frame")
	}
	return err
}
