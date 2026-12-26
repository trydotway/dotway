package desktopruntime

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

const (
	CaptureWorkerProtocol uint16 = 1

	workerTypeHello     uint16 = 1
	workerTypeProbe     uint16 = 2
	workerTypeEnumerate uint16 = 3
	workerTypeCapture   uint16 = 4
	workerTypeReset     uint16 = 5
	workerTypeClose     uint16 = 6

	workerResponseBit uint16 = 0x8000
	workerTypeError   uint16 = 0xffff

	workerMaxRequestID = 128
	workerMaxMetadata  = 64 << 10
	workerMaxPayload   = uint64(32<<20) * 4
)

var workerMagic = [8]byte{'D', 'W', 'C', 'A', 'P', '0', '0', '1'}

type workerWireMessage struct {
	Type      uint16
	RequestID string
	Metadata  []byte
	Payload   []byte
}

type workerHeader struct {
	Magic        [8]byte
	Version      uint16
	Type         uint16
	RequestIDLen uint16
	MetadataLen  uint32
	PayloadLen   uint64
}

func writeWorkerMessage(w io.Writer, msg workerWireMessage) error {
	if len(msg.RequestID) == 0 || len(msg.RequestID) > workerMaxRequestID {
		return invalid("worker request id length is invalid")
	}
	if len(msg.Metadata) > workerMaxMetadata {
		return resourceLimit("worker metadata exceeds limit")
	}
	if uint64(len(msg.Payload)) > workerMaxPayload {
		return resourceLimit("worker payload exceeds limit")
	}
	h := workerHeader{
		Magic: workerMagic, Version: CaptureWorkerProtocol, Type: msg.Type,
		RequestIDLen: uint16(len(msg.RequestID)), MetadataLen: uint32(len(msg.Metadata)),
		PayloadLen: uint64(len(msg.Payload)),
	}
	if err := binary.Write(w, binary.BigEndian, h); err != nil {
		return err
	}
	if _, err := io.WriteString(w, msg.RequestID); err != nil {
		return err
	}
	if len(msg.Metadata) > 0 {
		if _, err := w.Write(msg.Metadata); err != nil {
			return err
		}
	}
	if len(msg.Payload) > 0 {
		if _, err := w.Write(msg.Payload); err != nil {
			return err
		}
	}
	return nil
}

func readWorkerMessage(r io.Reader) (workerWireMessage, error) {
	var h workerHeader
	if err := binary.Read(r, binary.BigEndian, &h); err != nil {
		return workerWireMessage{}, err
	}
	if h.Magic != workerMagic {
		return workerWireMessage{}, errors.New("capture worker protocol magic mismatch")
	}
	if h.Version != CaptureWorkerProtocol {
		return workerWireMessage{}, errors.New("capture worker protocol version mismatch")
	}
	if h.RequestIDLen == 0 || h.RequestIDLen > workerMaxRequestID {
		return workerWireMessage{}, errors.New("capture worker request id length invalid")
	}
	if h.MetadataLen > workerMaxMetadata {
		return workerWireMessage{}, errors.New("capture worker metadata length exceeds limit")
	}
	if h.PayloadLen > workerMaxPayload {
		return workerWireMessage{}, errors.New("capture worker payload length exceeds limit")
	}
	total := uint64(h.RequestIDLen) + uint64(h.MetadataLen) + h.PayloadLen
	if total > uint64(workerMaxRequestID+workerMaxMetadata)+workerMaxPayload {
		return workerWireMessage{}, errors.New("capture worker frame length overflow")
	}
	requestID := make([]byte, h.RequestIDLen)
	if _, err := io.ReadFull(r, requestID); err != nil {
		return workerWireMessage{}, err
	}
	meta := make([]byte, h.MetadataLen)
	if _, err := io.ReadFull(r, meta); err != nil {
		return workerWireMessage{}, err
	}
	payload := make([]byte, int(h.PayloadLen))
	if _, err := io.ReadFull(r, payload); err != nil {
		return workerWireMessage{}, err
	}
	return workerWireMessage{Type: h.Type, RequestID: string(requestID), Metadata: meta, Payload: payload}, nil
}

func encodeWorkerMetadata(v any) ([]byte, error) {
	b, err := json.Marshal(v)
	if err != nil {
		return nil, err
	}
	if len(b) > workerMaxMetadata {
		return nil, resourceLimit("worker metadata exceeds limit")
	}
	return b, nil
}

func decodeWorkerMetadata(data []byte, dst any) error {
	if len(data) > workerMaxMetadata {
		return resourceLimit("worker metadata exceeds limit")
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(dst); err != nil {
		return err
	}
	var extra any
	if err := dec.Decode(&extra); !errors.Is(err, io.EOF) {
		if err == nil {
			return errors.New("worker metadata contains trailing JSON")
		}
		return err
	}
	return nil
}

type WorkerConfig struct {
	Build             string
	SessionGeneration uint64
	MaxPixels         int
	MaxFrameAge       time.Duration
	Generation        uint64
}

type WorkerHelloRequest struct {
	Protocol          uint16
	Build             string
	SessionGeneration uint64
}

type WorkerHelloResponse struct {
	Protocol          uint16
	Build             string
	WorkerGeneration  uint64
	SessionGeneration uint64
}

type WorkerProbe struct {
	Backend string
	Ready   bool
	Consent string
	Reason  string
}

type WorkerEnumerateRequest struct {
	Kinds []string
}

type WorkerNativeTarget struct {
	NativeID           string
	Kind               string
	Bounds             Rect
	Primary            bool
	ScaleX             float64
	ScaleY             float64
	Rotation           int
	TopologyGeneration uint64
	Label              string
}

type WorkerTarget struct {
	Token              string
	Kind               string
	Bounds             Rect
	Primary            bool
	ScaleX             float64
	ScaleY             float64
	Rotation           int
	TopologyGeneration uint64
	Label              string
}

type WorkerEnumerateResponse struct {
	WorkerGeneration  uint64
	SessionGeneration uint64
	Targets           []WorkerTarget
}

type WorkerCaptureRequest struct {
	Token               string
	ExpectedWorkerGen   uint64
	ExpectedSessionGen  uint64
	ExpectedTopologyGen uint64
	Region              *Rect
	DeadlineUnixNano    int64
}

type WorkerCaptureResponse struct {
	Token              string
	WorkerGeneration   uint64
	SessionGeneration  uint64
	TopologyGeneration uint64
	Bounds             Rect
	Width              int
	Height             int
	Stride             int
	Format             PixelFormat
	ColorSpace         ColorSpace
	Rotation           int
	CapturedUnixNano   int64
	Initialized        bool
	Protected          bool
	Backend            string
	FallbackReason     string
}

type WorkerResetRequest struct {
	Reason string
}

type WorkerResetResponse struct {
	WorkerGeneration uint64
}

type workerErrorResponse struct {
	Category  string
	Message   string
	Retryable bool
}

type CaptureWorkerBackend interface {
	Probe(context.Context) (WorkerProbe, error)
	Enumerate(context.Context, WorkerEnumerateRequest) ([]WorkerNativeTarget, error)
	Capture(context.Context, WorkerNativeTarget, WorkerCaptureRequest) (NativeFrame, error)
	Reset(context.Context, string) error
	Close() error
}

type workerToken struct {
	Native             WorkerNativeTarget
	WorkerGeneration   uint64
	SessionGeneration  uint64
	TopologyGeneration uint64
}

type captureWorkerServer struct {
	cfg        WorkerConfig
	backend    CaptureWorkerBackend
	generation uint64
	tokens     map[string]workerToken
}

var workerFallbackGen atomic.Uint64

func randomWorkerGeneration() uint64 {
	var b [8]byte
	if _, err := rand.Read(b[:]); err == nil {
		n := binary.BigEndian.Uint64(b[:])
		if n != 0 {
			return n
		}
	}
	return workerFallbackGen.Add(1)
}

func randomWorkerToken(prefix string, n int) string {
	b := make([]byte, n)
	if _, err := rand.Read(b); err == nil {
		return prefix + hex.EncodeToString(b)
	}
	var fallback [8]byte
	binary.BigEndian.PutUint64(fallback[:], randomWorkerGeneration())
	return prefix + hex.EncodeToString(fallback[:])
}

func ServeCaptureWorker(r io.Reader, w io.Writer, cfg WorkerConfig, backend CaptureWorkerBackend) error {
	if backend == nil {
		return errors.New("capture worker backend is required")
	}
	if strings.TrimSpace(cfg.Build) == "" || cfg.SessionGeneration == 0 {
		return errors.New("capture worker build/session identity is required")
	}
	if cfg.MaxPixels <= 0 {
		cfg.MaxPixels = 32 << 20
	}
	if cfg.MaxFrameAge <= 0 {
		cfg.MaxFrameAge = 2 * time.Second
	}
	gen := cfg.Generation
	if gen == 0 {
		gen = randomWorkerGeneration()
	}
	s := &captureWorkerServer{
		cfg: cfg, backend: backend, generation: gen, tokens: make(map[string]workerToken),
	}
	defer backend.Close()

	hello, err := readWorkerMessage(r)
	if err != nil {
		return err
	}
	if hello.Type != workerTypeHello || len(hello.Payload) != 0 {
		return errors.New("capture worker requires HELLO as first message")
	}
	var hr WorkerHelloRequest
	if err := decodeWorkerMetadata(hello.Metadata, &hr); err != nil {
		return fmt.Errorf("capture worker HELLO metadata: %w", err)
	}
	if hr.Protocol != CaptureWorkerProtocol || hr.Build != cfg.Build || hr.SessionGeneration != cfg.SessionGeneration {
		return errors.New("capture worker HELLO identity mismatch")
	}
	if err := s.respond(w, hello.RequestID, workerTypeHello, WorkerHelloResponse{
		Protocol: CaptureWorkerProtocol, Build: cfg.Build, WorkerGeneration: s.generation,
		SessionGeneration: cfg.SessionGeneration,
	}, nil); err != nil {
		return err
	}

	for {
		msg, err := readWorkerMessage(r)
		if err != nil {
			if errors.Is(err, io.EOF) {
				return nil
			}
			return err
		}
		if msg.Type < workerTypeProbe || msg.Type > workerTypeClose {
			_ = s.respondError(w, msg.RequestID, invalid("unsupported capture-worker operation"))
			return errors.New("capture worker protocol violation")
		}
		if len(msg.Payload) != 0 {
			_ = s.respondError(w, msg.RequestID, invalid("capture-worker request payload is not allowed"))
			return errors.New("capture worker protocol violation")
		}
		closeAfter, err := s.handle(w, msg)
		if err != nil {
			return err
		}
		if closeAfter {
			return nil
		}
	}
}

func (s *captureWorkerServer) handle(w io.Writer, msg workerWireMessage) (bool, error) {
	switch msg.Type {
	case workerTypeProbe:
		var empty struct{}
		if err := decodeWorkerMetadata(msg.Metadata, &empty); err != nil {
			_ = s.respondError(w, msg.RequestID, invalid("invalid PROBE metadata"))
			return false, err
		}
		probe, err := s.backend.Probe(context.Background())
		if err != nil {
			return false, s.writeBackendError(w, msg.RequestID, err)
		}
		return false, s.respond(w, msg.RequestID, msg.Type, probe, nil)

	case workerTypeEnumerate:
		var req WorkerEnumerateRequest
		if err := decodeWorkerMetadata(msg.Metadata, &req); err != nil {
			_ = s.respondError(w, msg.RequestID, invalid("invalid ENUMERATE metadata"))
			return false, err
		}
		native, err := s.backend.Enumerate(context.Background(), req)
		if err != nil {
			return false, s.writeBackendError(w, msg.RequestID, err)
		}
		resp := WorkerEnumerateResponse{
			WorkerGeneration: s.generation, SessionGeneration: s.cfg.SessionGeneration,
			Targets: make([]WorkerTarget, 0, len(native)),
		}
		// Only the queried kinds are replaced. Tokens of other kinds stay
		// valid until their own geometry or the worker generation changes.
		for token, existing := range s.tokens {
			if len(req.Kinds) == 0 || slices.Contains(req.Kinds, existing.Native.Kind) {
				delete(s.tokens, token)
			}
		}
		for _, n := range native {
			if n.NativeID == "" || n.Kind == "" || n.Bounds.empty() || n.TopologyGeneration == 0 {
				return false, s.writeBackendError(w, msg.RequestID, &Error{
					Category: "FRAME_INVALID", Message: "backend returned invalid target descriptor",
				})
			}
			token := randomWorkerToken("wt_", 16)
			s.tokens[token] = workerToken{
				Native: n, WorkerGeneration: s.generation, SessionGeneration: s.cfg.SessionGeneration,
				TopologyGeneration: n.TopologyGeneration,
			}
			resp.Targets = append(resp.Targets, WorkerTarget{
				Token: token, Kind: n.Kind, Bounds: n.Bounds, Primary: n.Primary, ScaleX: n.ScaleX, ScaleY: n.ScaleY,
				Rotation: n.Rotation, TopologyGeneration: n.TopologyGeneration, Label: n.Label,
			})
		}
		return false, s.respond(w, msg.RequestID, msg.Type, resp, nil)

	case workerTypeCapture:
		var req WorkerCaptureRequest
		if err := decodeWorkerMetadata(msg.Metadata, &req); err != nil {
			_ = s.respondError(w, msg.RequestID, invalid("invalid CAPTURE metadata"))
			return false, err
		}
		token, ok := s.tokens[req.Token]
		if !ok || token.WorkerGeneration != s.generation ||
			req.ExpectedWorkerGen != s.generation ||
			req.ExpectedSessionGen != s.cfg.SessionGeneration ||
			req.ExpectedTopologyGen != token.TopologyGeneration {
			return false, s.writeBackendError(w, msg.RequestID, targetChanged("worker target token is stale"))
		}
		ctx := context.Background()
		cancel := func() {}
		if req.DeadlineUnixNano != 0 {
			deadline := time.Unix(0, req.DeadlineUnixNano)
			if !deadline.After(time.Now()) {
				return false, s.writeBackendError(w, msg.RequestID, &Error{
					Category: "DEADLINE_EXCEEDED", Message: "capture deadline expired", Retryable: true,
				})
			}
			ctx, cancel = context.WithDeadline(ctx, deadline)
		}
		frame, err := s.backend.Capture(ctx, token.Native, req)
		cancel()
		if err != nil {
			return false, s.writeBackendError(w, msg.RequestID, err)
		}
		now := time.Now()
		if err := ValidateNativeFrame(
			frame, s.cfg.MaxPixels, token.Native.NativeID, s.cfg.SessionGeneration,
			token.TopologyGeneration, now, s.cfg.MaxFrameAge,
		); err != nil {
			return false, s.writeBackendError(w, msg.RequestID, err)
		}
		resp := WorkerCaptureResponse{
			Token: req.Token, WorkerGeneration: s.generation, SessionGeneration: s.cfg.SessionGeneration,
			TopologyGeneration: token.TopologyGeneration, Bounds: frame.Bounds, Width: frame.Width, Height: frame.Height,
			Stride: frame.Stride, Format: frame.Format, ColorSpace: frame.ColorSpace, Rotation: frame.Rotation,
			CapturedUnixNano: frame.CapturedAt.UnixNano(), Initialized: frame.Initialized, Protected: frame.Protected,
			Backend: frame.Backend, FallbackReason: frame.FallbackReason,
		}
		err = s.respond(w, msg.RequestID, msg.Type, resp, frame.Pixels)
		clear(frame.Pixels)
		return false, err

	case workerTypeReset:
		var req WorkerResetRequest
		if err := decodeWorkerMetadata(msg.Metadata, &req); err != nil {
			_ = s.respondError(w, msg.RequestID, invalid("invalid RESET metadata"))
			return false, err
		}
		if err := s.backend.Reset(context.Background(), req.Reason); err != nil {
			return false, s.writeBackendError(w, msg.RequestID, err)
		}
		s.generation = randomWorkerGeneration()
		clear(s.tokens)
		return false, s.respond(w, msg.RequestID, msg.Type, WorkerResetResponse{WorkerGeneration: s.generation}, nil)

	case workerTypeClose:
		var empty struct{}
		if err := decodeWorkerMetadata(msg.Metadata, &empty); err != nil {
			_ = s.respondError(w, msg.RequestID, invalid("invalid CLOSE metadata"))
			return false, err
		}
		return true, s.respond(w, msg.RequestID, msg.Type, struct{}{}, nil)
	}
	return false, errors.New("unreachable capture worker operation")
}

func (s *captureWorkerServer) writeBackendError(w io.Writer, requestID string, err error) error {
	return s.respondError(w, requestID, err)
}

func (s *captureWorkerServer) respond(w io.Writer, requestID string, typ uint16, metadata any, payload []byte) error {
	meta, err := encodeWorkerMetadata(metadata)
	if err != nil {
		return err
	}
	return writeWorkerMessage(w, workerWireMessage{
		Type: typ | workerResponseBit, RequestID: requestID, Metadata: meta, Payload: payload,
	})
}

func (s *captureWorkerServer) respondError(w io.Writer, requestID string, err error) error {
	e := sanitizeWorkerError(err)
	meta, encodeErr := encodeWorkerMetadata(workerErrorResponse{
		Category: e.Category, Message: e.Message, Retryable: e.Retryable,
	})
	if encodeErr != nil {
		return encodeErr
	}
	return writeWorkerMessage(w, workerWireMessage{
		Type: workerTypeError, RequestID: requestID, Metadata: meta,
	})
}

func sanitizeWorkerError(err error) *Error {
	var e *Error
	if errors.As(err, &e) {
		out := *e
		out.Message = strings.TrimSpace(out.Message)
		if len(out.Message) > 512 {
			out.Message = out.Message[:512]
		}
		out.Cause = nil
		return &out
	}
	msg := "capture backend failed"
	if err != nil {
		msg = strings.TrimSpace(err.Error())
		if len(msg) > 512 {
			msg = msg[:512]
		}
	}
	return &Error{Category: "BACKEND_FAILED", Message: msg}
}

// UnavailableCaptureWorkerBackend is the safe hidden-command backend until a
// platform workstream injects a qualified native capture implementation.
type UnavailableCaptureWorkerBackend struct{}

func (UnavailableCaptureWorkerBackend) Probe(context.Context) (WorkerProbe, error) {
	return WorkerProbe{Backend: "none", Ready: false, Consent: "unknown", Reason: "native capture backend unavailable"}, nil
}

func (UnavailableCaptureWorkerBackend) Enumerate(context.Context, WorkerEnumerateRequest) ([]WorkerNativeTarget, error) {
	return nil, backendUnavailable("native capture backend unavailable")
}

func (UnavailableCaptureWorkerBackend) Capture(context.Context, WorkerNativeTarget, WorkerCaptureRequest) (NativeFrame, error) {
	return NativeFrame{}, backendUnavailable("native capture backend unavailable")
}

func (UnavailableCaptureWorkerBackend) Reset(context.Context, string) error { return nil }
func (UnavailableCaptureWorkerBackend) Close() error                        { return nil }

type CaptureClient interface {
	Probe(context.Context) (WorkerProbe, error)
	Enumerate(context.Context, WorkerEnumerateRequest) (WorkerEnumerateResponse, error)
	Capture(context.Context, WorkerCaptureRequest) (NativeFrame, error)
	Close(context.Context) error
}

// WorkerClient serializes requests on one inherited-pipe worker channel.
type WorkerClient struct {
	mu         sync.Mutex
	r          io.Reader
	w          io.Writer
	abort      func()
	closed     bool
	workerGen  uint64
	sessionGen uint64
}

func NewWorkerClient(r io.Reader, w io.Writer, abort func()) *WorkerClient {
	if abort == nil {
		abort = func() {}
	}
	return &WorkerClient{r: r, w: w, abort: abort}
}

func (c *WorkerClient) call(ctx context.Context, typ uint16, requestID string, metadata any, payload []byte) (workerWireMessage, error) {
	if ctx == nil {
		return workerWireMessage{}, invalid("context is nil")
	}
	meta, err := encodeWorkerMetadata(metadata)
	if err != nil {
		return workerWireMessage{}, err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed {
		return workerWireMessage{}, sessionUnavailable("capture worker client closed")
	}

	type result struct {
		msg workerWireMessage
		err error
	}
	ch := make(chan result, 1)
	go func() {
		if err := writeWorkerMessage(c.w, workerWireMessage{
			Type: typ, RequestID: requestID, Metadata: meta, Payload: payload,
		}); err != nil {
			ch <- result{err: err}
			return
		}
		msg, err := readWorkerMessage(c.r)
		ch <- result{msg: msg, err: err}
	}()

	select {
	case <-ctx.Done():
		c.abort()
		c.closed = true
		return workerWireMessage{}, contextError(ctx)
	case res := <-ch:
		if res.err != nil {
			c.closed = true
			return workerWireMessage{}, backendFailed("capture worker transport failed", res.err)
		}
		if res.msg.RequestID != requestID {
			c.abort()
			c.closed = true
			return workerWireMessage{}, backendFailed("capture worker response request id mismatch", nil)
		}
		if res.msg.Type == workerTypeError {
			var wireErr workerErrorResponse
			if err := decodeWorkerMetadata(res.msg.Metadata, &wireErr); err != nil {
				c.abort()
				c.closed = true
				return workerWireMessage{}, backendFailed("capture worker returned malformed error", err)
			}
			return workerWireMessage{}, &Error{
				Category: wireErr.Category, Message: wireErr.Message, Retryable: wireErr.Retryable,
			}
		}
		if res.msg.Type != typ|workerResponseBit {
			c.abort()
			c.closed = true
			return workerWireMessage{}, backendFailed("capture worker response type mismatch", nil)
		}
		return res.msg, nil
	}
}

func (c *WorkerClient) Hello(ctx context.Context, build string, sessionGen uint64) (WorkerHelloResponse, error) {
	msg, err := c.call(ctx, workerTypeHello, "hello", WorkerHelloRequest{
		Protocol: CaptureWorkerProtocol, Build: build, SessionGeneration: sessionGen,
	}, nil)
	if err != nil {
		return WorkerHelloResponse{}, err
	}
	var resp WorkerHelloResponse
	if err := decodeWorkerMetadata(msg.Metadata, &resp); err != nil {
		return WorkerHelloResponse{}, backendFailed("capture worker HELLO response invalid", err)
	}
	if resp.Protocol != CaptureWorkerProtocol || resp.Build != build ||
		resp.SessionGeneration != sessionGen || resp.WorkerGeneration == 0 {
		return WorkerHelloResponse{}, backendFailed("capture worker HELLO response identity mismatch", nil)
	}
	c.workerGen, c.sessionGen = resp.WorkerGeneration, resp.SessionGeneration
	return resp, nil
}

func (c *WorkerClient) Probe(ctx context.Context) (WorkerProbe, error) {
	msg, err := c.call(ctx, workerTypeProbe, randomWorkerToken("probe_", 8), struct{}{}, nil)
	if err != nil {
		return WorkerProbe{}, err
	}
	var resp WorkerProbe
	if err := decodeWorkerMetadata(msg.Metadata, &resp); err != nil {
		return WorkerProbe{}, backendFailed("capture worker PROBE response invalid", err)
	}
	return resp, nil
}

func (c *WorkerClient) Enumerate(ctx context.Context, req WorkerEnumerateRequest) (WorkerEnumerateResponse, error) {
	msg, err := c.call(ctx, workerTypeEnumerate, randomWorkerToken("enum_", 8), req, nil)
	if err != nil {
		return WorkerEnumerateResponse{}, err
	}
	var resp WorkerEnumerateResponse
	if err := decodeWorkerMetadata(msg.Metadata, &resp); err != nil {
		return WorkerEnumerateResponse{}, backendFailed("capture worker ENUMERATE response invalid", err)
	}
	if resp.WorkerGeneration != c.workerGen || resp.SessionGeneration != c.sessionGen {
		return WorkerEnumerateResponse{}, targetChanged("capture worker generation changed")
	}
	return resp, nil
}

func (c *WorkerClient) Capture(ctx context.Context, req WorkerCaptureRequest) (NativeFrame, error) {
	if deadline, ok := ctx.Deadline(); ok {
		req.DeadlineUnixNano = deadline.UnixNano()
	}
	msg, err := c.call(ctx, workerTypeCapture, randomWorkerToken("capture_", 8), req, nil)
	if err != nil {
		return NativeFrame{}, err
	}
	var resp WorkerCaptureResponse
	if err := decodeWorkerMetadata(msg.Metadata, &resp); err != nil {
		return NativeFrame{}, backendFailed("capture worker CAPTURE response invalid", err)
	}
	if resp.WorkerGeneration != c.workerGen || resp.SessionGeneration != c.sessionGen {
		return NativeFrame{}, targetChanged("capture worker generation changed")
	}
	if uint64(len(msg.Payload)) > workerMaxPayload ||
		int64(resp.Stride)*int64(resp.Height) != int64(len(msg.Payload)) {
		return NativeFrame{}, &Error{
			Category: "FRAME_INVALID", Message: "capture worker payload length does not match frame metadata",
		}
	}
	return NativeFrame{
		TargetID: req.Token, SessionGeneration: resp.SessionGeneration,
		TopologyGeneration: resp.TopologyGeneration, Bounds: resp.Bounds,
		Width: resp.Width, Height: resp.Height, Stride: resp.Stride, Pixels: msg.Payload,
		Format: resp.Format, ColorSpace: resp.ColorSpace, Rotation: resp.Rotation,
		CapturedAt: time.Unix(0, resp.CapturedUnixNano), Initialized: resp.Initialized, Protected: resp.Protected,
		Backend: resp.Backend, FallbackReason: resp.FallbackReason,
	}, nil
}

func (c *WorkerClient) Reset(ctx context.Context, reason string) (WorkerResetResponse, error) {
	msg, err := c.call(ctx, workerTypeReset, randomWorkerToken("reset_", 8), WorkerResetRequest{Reason: reason}, nil)
	if err != nil {
		return WorkerResetResponse{}, err
	}
	var resp WorkerResetResponse
	if err := decodeWorkerMetadata(msg.Metadata, &resp); err != nil {
		return WorkerResetResponse{}, backendFailed("capture worker RESET response invalid", err)
	}
	if resp.WorkerGeneration == 0 || resp.WorkerGeneration == c.workerGen {
		return WorkerResetResponse{}, backendFailed("capture worker reset did not change generation", nil)
	}
	c.workerGen = resp.WorkerGeneration
	return resp, nil
}

func (c *WorkerClient) Close(ctx context.Context) error {
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return nil
	}
	c.mu.Unlock()
	_, err := c.call(ctx, workerTypeClose, randomWorkerToken("close_", 8), struct{}{}, nil)
	c.mu.Lock()
	c.closed = true
	c.mu.Unlock()
	return err
}
