package tools

import (
	"bytes"
	"compress/flate"
	"encoding/base64"
	"errors"
	"io"
)

// A chunk may travel packed with DEFLATE. The source packs, the target unpacks
// and compares the digest of the whole file; the Gateway only passes it on.
const transferDeflate = "deflate"

var errTransferChunk = errors.New("invalid transfer chunk")

// packer is kept for one file: a new flate.Writer costs almost a megabyte.
type packer struct {
	writer *flate.Writer
	out    bytes.Buffer
}

// pack returns the chunk itself when packing does not make it smaller, as with
// archives, pictures and films.
func (p *packer) pack(chunk []byte) (data []byte, encoding string) {
	p.out.Reset()
	if p.writer == nil {
		p.writer, _ = flate.NewWriter(&p.out, flate.DefaultCompression) // the level is valid
	} else {
		p.writer.Reset(&p.out)
	}
	if _, err := p.writer.Write(chunk); err != nil || p.writer.Close() != nil || p.out.Len() >= len(chunk) {
		return chunk, ""
	}
	return bytes.Clone(p.out.Bytes()), transferDeflate
}

// readTransferChunk returns the plain bytes of a write. room is what the file
// still lacks, and nothing beyond it is unpacked.
func readTransferChunk(args map[string]any, room int64) ([]byte, error) {
	room = min(room, TransferChunkSize)
	data, binary := args["data"].([]byte)
	if !binary {
		text, _ := args["data"].(string)
		if len(text) > base64.StdEncoding.EncodedLen(TransferChunkSize) {
			return nil, errors.New("transfer chunk too large")
		}
		var err error
		if data, err = base64.StdEncoding.DecodeString(text); err != nil {
			return nil, errTransferChunk
		}
	}
	switch encoding, _ := args["encoding"].(string); encoding {
	case "":
	case transferDeflate:
		plain, ok := args["plain_bytes"].(float64)
		if !ok || plain < 1 || plain > float64(room) || plain != float64(int64(plain)) {
			return nil, errTransferChunk
		}
		packed := bytes.NewReader(data)
		reader := flate.NewReader(packed)
		unpacked := make([]byte, int64(plain))
		if _, err := io.ReadFull(reader, unpacked); err != nil {
			return nil, errTransferChunk
		}
		if n, err := reader.Read(make([]byte, 1)); n != 0 || err != io.EOF || packed.Len() != 0 {
			return nil, errTransferChunk
		}
		return unpacked, nil
	default:
		return nil, errors.New("unknown transfer encoding")
	}
	if len(data) == 0 || int64(len(data)) > room {
		return nil, errTransferChunk
	}
	return data, nil
}
