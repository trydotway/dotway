package desktopruntime

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"sync"
	"sync/atomic"
	"time"
)

const (
	modeAuto      = "auto"
	modeSynthetic = "synthetic"
)

type workerTargetBinding struct {
	worker            WorkerTarget
	workerGeneration  uint64
	sessionGeneration uint64
}

type Runtime struct {
	mu sync.RWMutex

	cfg                Config
	closed             bool
	sessionGen         uint64
	topologyGen        uint64
	targets            map[string]Target
	workerTargets      map[string]workerTargetBinding
	frames             map[string]FrameRef
	frameOrder         []string
	sem                chan struct{}
	captureClient      CaptureClient
	inputLane          chan struct{}
	inputQueue         chan struct{}
	inputBackend       InputBackend
	inputStateMu       sync.Mutex
	activeOwned        *ownedInputState
	activeInputBackend InputBackend
	activeInputTarget  Target
	activeInputCancel  context.CancelFunc
	closeCh            chan struct{}
	captureCount       atomic.Uint64
	encodeCount        atomic.Uint64
	fallbackIDSeq      atomic.Uint64
}

func Open(ctx context.Context, cfg Config) (*Runtime, error) {
	if err := contextError(ctx); err != nil {
		return nil, err
	}
	if cfg.Mode == "" {
		cfg.Mode = modeAuto
	}
	if cfg.Mode != modeAuto && cfg.Mode != modeSynthetic {
		return nil, invalid("unsupported runtime mode")
	}
	if cfg.MaxConcurrent <= 0 {
		cfg.MaxConcurrent = 4
	}
	if cfg.MaxConcurrent > 32 {
		return nil, invalid("max_concurrent exceeds 32")
	}
	if cfg.MaxInputQueue <= 0 {
		cfg.MaxInputQueue = 16
	}
	if cfg.MaxInputQueue > 64 {
		return nil, invalid("max_input_queue exceeds 64")
	}
	if cfg.DefaultTimeout <= 0 {
		cfg.DefaultTimeout = 2 * time.Second
	}
	if cfg.DefaultTimeout > 30*time.Second {
		return nil, invalid("default timeout exceeds 30 seconds")
	}
	if cfg.MaxPixels <= 0 {
		cfg.MaxPixels = 32 << 20
	}
	r := &Runtime{
		cfg:           cfg,
		sessionGen:    1,
		topologyGen:   1,
		targets:       make(map[string]Target),
		workerTargets: make(map[string]workerTargetBinding),
		frames:        make(map[string]FrameRef),
		sem:           make(chan struct{}, cfg.MaxConcurrent),
		captureClient: cfg.CaptureClient,
		inputLane:     make(chan struct{}, 1),
		inputQueue:    make(chan struct{}, cfg.MaxInputQueue),
		inputBackend:  cfg.InputBackend,
		closeCh:       make(chan struct{}),
	}
	if cfg.Mode == modeSynthetic {
		r.addSyntheticTargetLocked()
		if r.inputBackend == nil {
			r.inputBackend = newSyntheticInputBackend()
		}
	}
	return r, nil
}

func (r *Runtime) addSyntheticTargetLocked() {
	id := r.newID("t")
	r.targets[id] = Target{
		ID: id, Kind: "display", Bounds: Rect{X: 0, Y: 0, Width: 1280, Height: 720},
		Primary: true, ScaleX: 1, ScaleY: 1, Rotation: 0,
		SessionGeneration: r.sessionGen, TopologyGeneration: r.topologyGen,
		Label: "Synthetic Display",
	}
}

func (r *Runtime) newID(prefix string) string {
	var b [16]byte
	if _, err := rand.Read(b[:]); err == nil {
		return prefix + "_" + hex.EncodeToString(b[:])
	}
	n := r.fallbackIDSeq.Add(1)
	var seq [8]byte
	for i := range seq {
		seq[len(seq)-1-i] = byte(n >> (8 * i))
	}
	return prefix + "_" + hex.EncodeToString(seq[:])
}

func (r *Runtime) bounded(ctx context.Context) (context.Context, context.CancelFunc, error) {
	if err := contextError(ctx); err != nil {
		return nil, nil, err
	}
	if _, ok := ctx.Deadline(); ok {
		return ctx, func() {}, nil
	}
	c, cancel := context.WithTimeout(ctx, r.cfg.DefaultTimeout)
	return c, cancel, nil
}

func applyInputCapabilities(c *Capabilities, backend InputBackend) {
	if backend == nil {
		c.InputReason = "input backend unavailable"
		return
	}
	ic := backend.Capabilities()
	c.InputReady = ic.Move || ic.Click || ic.Scroll || ic.Drag || ic.KeyChord || ic.TypeText
	c.InputBackend = backend.ID()
	c.InputMove = ic.Move
	c.InputClick = ic.Click
	c.InputScroll = ic.Scroll
	c.InputDrag = ic.Drag
	c.InputKeyChord = ic.KeyChord
	c.InputTypeText = ic.TypeText
	c.InputPhysicalConflict = ic.PhysicalConflictDetection
	c.InputAbsolutePointer = ic.AbsolutePointer
	c.InputExactTargetFence = ic.ExactTargetFence
	c.InputUnicodeText = ic.UnicodeText
	c.InputIME = ic.IME
	c.InputMaxTextBytes = ic.MaxTextBytes
	if !c.InputReady {
		c.InputReason = "input backend reports no qualified primitives"
	}
}

func (r *Runtime) Capabilities(ctx context.Context) (Capabilities, error) {
	if err := contextError(ctx); err != nil {
		return Capabilities{}, err
	}
	r.mu.RLock()
	closed := r.closed
	mode := r.cfg.Mode
	platform, architecture := r.cfg.Platform, r.cfg.Architecture
	sessionGen, topologyGen := r.sessionGen, r.topologyGen
	captureClient, inputBackend := r.captureClient, r.inputBackend
	cachedTargets := make([]Target, 0, len(r.targets))
	for _, target := range r.targets {
		cachedTargets = append(cachedTargets, target)
	}
	r.mu.RUnlock()

	c := Capabilities{
		Platform: platform, Architecture: architecture,
		SessionGeneration: sessionGen, TopologyGeneration: topologyGen,
		DisplayConsent: "unknown", InputConsent: "unknown",
		DisplayFormats: []string{"raw_rgba8", "png", "jpeg"},
	}
	if closed {
		c.SessionState = "closed"
		c.DisplayReason = "runtime closed"
		c.InputReason = "runtime closed"
		return c, nil
	}
	if mode == modeSynthetic {
		c.SessionState = "ready"
		c.DisplayReady = true
		c.DisplayBackend = "synthetic"
		c.DisplayConsent = "not_required"
		c.TargetKinds = []string{"display"}
		c.NativePixels = true
		c.InputConsent = "not_required"
		applyInputCapabilities(&c, inputBackend)
		return c, nil
	}

	if captureClient != nil {
		bounded, cancel, err := r.bounded(ctx)
		if err != nil {
			return Capabilities{}, err
		}
		probe, probeErr := captureClient.Probe(bounded)
		cancel()
		if probeErr == nil {
			c.DisplayBackend = probe.Backend
			c.DisplayReady = probe.Ready
			c.DisplayConsent = probe.Consent
			c.DisplayReason = probe.Reason
			c.NativePixels = probe.Ready
			seen := map[string]bool{}
			for _, target := range cachedTargets {
				if !seen[target.Kind] {
					seen[target.Kind] = true
					c.TargetKinds = append(c.TargetKinds, target.Kind)
				}
			}
		} else {
			c.DisplayReason = "capture worker probe failed"
		}
	} else {
		c.DisplayReason = "capture worker unavailable"
	}
	applyInputCapabilities(&c, inputBackend)
	if c.InputReady {
		c.InputConsent = "os_managed"
	}
	if c.DisplayReady || c.InputReady {
		c.SessionState = "ready"
	} else {
		c.SessionState = "unavailable"
	}
	return c, nil
}

func sameWorkerTarget(target Target, worker WorkerTarget) bool {
	return target.Kind == worker.Kind &&
		target.Bounds == worker.Bounds &&
		target.Primary == worker.Primary &&
		target.ScaleX == worker.ScaleX &&
		target.ScaleY == worker.ScaleY &&
		target.Rotation == worker.Rotation &&
		target.Label == worker.Label
}

func (r *Runtime) Targets(ctx context.Context, query TargetQuery) ([]Target, error) {
	if err := contextError(ctx); err != nil {
		return nil, err
	}
	allowed := make(map[string]bool, len(query.Kinds))
	for _, k := range query.Kinds {
		switch k {
		case "display", "window", "region", "aggregate":
			allowed[k] = true
		default:
			return nil, invalid("unknown target kind")
		}
	}

	r.mu.RLock()
	if r.closed {
		r.mu.RUnlock()
		return nil, sessionUnavailable("runtime closed")
	}
	mode := r.cfg.Mode
	client := r.captureClient
	if mode == modeSynthetic {
		out := make([]Target, 0, len(r.targets))
		for _, target := range r.targets {
			if query.PrimaryOnly && !target.Primary {
				continue
			}
			if len(allowed) != 0 && !allowed[target.Kind] {
				continue
			}
			out = append(out, target)
		}
		r.mu.RUnlock()
		return out, nil
	}
	r.mu.RUnlock()
	if client == nil {
		// Preserve the standalone local API contract: auto mode without an
		// integration-injected native worker is simply unavailable and exposes
		// no targets; discovery itself is not an error.
		return []Target{}, nil
	}

	bounded, cancel, err := r.bounded(ctx)
	if err != nil {
		return nil, err
	}
	resp, err := client.Enumerate(bounded, WorkerEnumerateRequest{Kinds: query.Kinds})
	cancel()
	if err != nil {
		return nil, err
	}
	if resp.WorkerGeneration == 0 || resp.SessionGeneration == 0 {
		return nil, backendFailed("capture worker returned invalid generation", nil)
	}
	var topology uint64
	for _, worker := range resp.Targets {
		if worker.Token == "" || worker.Kind == "" || worker.Bounds.empty() || worker.TopologyGeneration == 0 {
			return nil, &Error{Category: "FRAME_INVALID", Message: "capture worker returned invalid target"}
		}
		if topology == 0 {
			topology = worker.TopologyGeneration
		} else if topology != worker.TopologyGeneration {
			return nil, &Error{Category: "FRAME_INVALID", Message: "capture worker returned inconsistent topology generations"}
		}
	}

	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closed {
		return nil, sessionUnavailable("runtime closed")
	}
	if resp.SessionGeneration != r.sessionGen {
		return nil, targetChanged("capture worker session generation changed")
	}
	topologyChanged := topology != 0 && topology != r.topologyGen
	if topologyChanged {
		r.topologyGen = topology
		r.forgetFramesLocked()
	}
	oldTargets := r.targets
	if topologyChanged {
		// A topology generation change invalidates every prior TargetID. Do not
		// preserve a cosmetically identical target across a monitor/scale/rotation
		// reset merely because its descriptor happens to compare equal.
		oldTargets = nil
	}
	newTargets := make(map[string]Target, len(resp.Targets))
	newBindings := make(map[string]workerTargetBinding, len(resp.Targets))
	used := make(map[string]bool, len(resp.Targets))
	for _, worker := range resp.Targets {
		id := ""
		for existingID, existing := range oldTargets {
			if !used[existingID] && sameWorkerTarget(existing, worker) {
				id = existingID
				break
			}
		}
		if id == "" {
			id = r.newID("t")
		}
		used[id] = true
		target := Target{
			ID: id, Kind: worker.Kind, Bounds: worker.Bounds, Primary: worker.Primary,
			ScaleX: worker.ScaleX, ScaleY: worker.ScaleY, Rotation: worker.Rotation,
			SessionGeneration: r.sessionGen, TopologyGeneration: r.topologyGen, Label: worker.Label,
		}
		newTargets[id] = target
		newBindings[id] = workerTargetBinding{
			worker: worker, workerGeneration: resp.WorkerGeneration, sessionGeneration: resp.SessionGeneration,
		}
	}
	out := make([]Target, 0, len(newTargets))
	for _, target := range newTargets {
		if query.PrimaryOnly && !target.Primary {
			continue
		}
		if len(allowed) != 0 && !allowed[target.Kind] {
			continue
		}
		out = append(out, target)
	}
	if !topologyChanged && len(allowed) != 0 {
		// The query covered some kinds only. Targets of the other kinds were
		// not re-enumerated and stay valid in the unchanged topology.
		for id, target := range r.targets {
			binding, bound := r.workerTargets[id]
			if allowed[target.Kind] || !bound || binding.workerGeneration != resp.WorkerGeneration {
				continue
			}
			newTargets[id], newBindings[id] = target, binding
		}
	}
	r.targets = newTargets
	r.workerTargets = newBindings
	return out, nil
}

// maxFrameRefs bounds how many observations can anchor an input action. Older
// ones are forgotten, so a long session does not grow without limit.
const maxFrameRefs = 64

func (r *Runtime) rememberFrameLocked(ref FrameRef) {
	r.frames[ref.ID] = ref
	r.frameOrder = append(r.frameOrder, ref.ID)
	for len(r.frameOrder) > maxFrameRefs {
		delete(r.frames, r.frameOrder[0])
		r.frameOrder = r.frameOrder[1:]
	}
}

func (r *Runtime) forgetFramesLocked() {
	clear(r.frames)
	r.frameOrder = nil
}

func (r *Runtime) Capture(ctx context.Context, req CaptureRequest) (CaptureResult, error) {
	bounded, cancel, err := r.bounded(ctx)
	if err != nil {
		return CaptureResult{}, err
	}
	defer cancel()

	select {
	case r.sem <- struct{}{}:
		defer func() { <-r.sem }()
	case <-bounded.Done():
		return CaptureResult{}, contextError(bounded)
	}

	if req.TargetID == "" {
		return CaptureResult{}, invalid("target is required")
	}
	r.mu.RLock()
	if r.closed {
		r.mu.RUnlock()
		return CaptureResult{}, sessionUnavailable("runtime closed")
	}
	target, ok := r.targets[req.TargetID]
	binding, hasBinding := r.workerTargets[req.TargetID]
	sessionGen, topologyGen := r.sessionGen, r.topologyGen
	mode := r.cfg.Mode
	client := r.captureClient
	r.mu.RUnlock()
	if !ok {
		return CaptureResult{}, targetChanged("target is unknown or stale")
	}
	if target.SessionGeneration != sessionGen || target.TopologyGeneration != topologyGen {
		return CaptureResult{}, targetChanged("target generation changed")
	}
	if err := contextError(bounded); err != nil {
		return CaptureResult{}, err
	}

	var native NativeFrame
	backend, fallbackReason := "", ""
	if mode == modeSynthetic {
		native = syntheticNativeFrame(target, time.Now())
		backend = "synthetic"
	} else {
		if client == nil || !hasBinding {
			return CaptureResult{}, backendUnavailable("capture worker target binding unavailable")
		}
		region := req.Region
		frame, captureErr := client.Capture(bounded, WorkerCaptureRequest{
			Token:               binding.worker.Token,
			ExpectedWorkerGen:   binding.workerGeneration,
			ExpectedSessionGen:  binding.sessionGeneration,
			ExpectedTopologyGen: binding.worker.TopologyGeneration,
			Region:              region,
		})
		if captureErr != nil {
			return CaptureResult{}, captureErr
		}
		if frame.TargetID != binding.worker.Token ||
			frame.SessionGeneration != binding.sessionGeneration ||
			frame.TopologyGeneration != binding.worker.TopologyGeneration {
			clear(frame.Pixels)
			return CaptureResult{}, targetChanged("capture worker frame identity changed")
		}
		// Worker tokens/native identifiers never leave the runtime contract.
		frame.TargetID = target.ID
		frame.SessionGeneration = sessionGen
		frame.TopologyGeneration = topologyGen
		native = frame
		backend, fallbackReason = frame.Backend, frame.FallbackReason
		if backend == "" {
			backend = "capture_worker"
		}
	}
	captured := native.CapturedAt
	processed, err := ProcessNativeFrame(
		native,
		target.ID,
		sessionGen,
		topologyGen,
		req.Region,
		req.Output,
		r.cfg.MaxPixels,
		time.Now(),
		2*time.Second,
	)
	if err != nil {
		return CaptureResult{}, err
	}
	if err := contextError(bounded); err != nil {
		return CaptureResult{}, err
	}
	r.captureCount.Add(1)
	if processed.Format != "raw_rgba8" {
		r.encodeCount.Add(1)
	}
	completed := time.Now()
	frameID := r.newID("f")
	ref := FrameRef{
		ID: frameID, TargetID: target.ID, SessionGeneration: sessionGen, TopologyGeneration: topologyGen,
		Source: processed.Source, OutputWidth: processed.Width, OutputHeight: processed.Height,
		TransformScaleX: processed.TransformScaleX,
		TransformScaleY: processed.TransformScaleY,
		CapturedAt:      captured,
	}
	r.mu.Lock()
	if r.closed || r.sessionGen != sessionGen || r.topologyGen != topologyGen {
		r.mu.Unlock()
		return CaptureResult{}, targetChanged("runtime generation changed before frame publication")
	}
	r.rememberFrameLocked(ref)
	r.mu.Unlock()

	return CaptureResult{
		RequestID: req.RequestID, FrameID: frameID, TargetID: target.ID,
		SessionGeneration: sessionGen, TopologyGeneration: topologyGen, Backend: backend,
		CapturedAt: captured, CompletedAt: completed, Source: processed.Source,
		ScaleX: target.ScaleX, ScaleY: target.ScaleY, Rotation: target.Rotation,
		OutputWidth: processed.Width, OutputHeight: processed.Height,
		TransformScaleX: ref.TransformScaleX, TransformScaleY: ref.TransformScaleY,
		Format: processed.Format, Stride: processed.Stride, Bytes: processed.Bytes, Freshness: "fresh",
		FallbackReason: fallbackReason,
	}, nil
}

func validateOutput(out Output, sw, sh int) (format string, quality, ow, oh int, err error) {
	format = out.Format
	if format == "" {
		format = "raw_rgba8"
	}
	switch format {
	case "raw_rgba8", "png", "jpeg":
	default:
		return "", 0, 0, 0, invalid("unsupported image format")
	}
	if out.MaxWidth < 0 || out.MaxHeight < 0 || out.MaxWidth > 16384 || out.MaxHeight > 16384 {
		return "", 0, 0, 0, invalid("output dimensions are outside supported bounds")
	}
	quality = out.Quality
	if format == "jpeg" {
		if quality == 0 {
			quality = 85
		}
		if quality < 1 || quality > 100 {
			return "", 0, 0, 0, invalid("jpeg quality must be from 1 through 100")
		}
	} else if quality != 0 {
		return "", 0, 0, 0, invalid("quality is only valid for jpeg")
	}
	ow, oh = fit(sw, sh, out.MaxWidth, out.MaxHeight)
	if int64(ow)*int64(oh) <= 0 {
		return "", 0, 0, 0, invalid("invalid output dimensions")
	}
	return format, quality, ow, oh, nil
}

func fit(sw, sh, mw, mh int) (int, int) {
	if mw <= 0 {
		mw = sw
	}
	if mh <= 0 {
		mh = sh
	}
	if sw <= mw && sh <= mh {
		return sw, sh
	}
	rw := float64(mw) / float64(sw)
	rh := float64(mh) / float64(sh)
	ratio := min(rw, rh)
	ow := max(1, int(float64(sw)*ratio+0.5))
	oh := max(1, int(float64(sh)*ratio+0.5))
	return ow, oh
}

func syntheticNativeFrame(target Target, capturedAt time.Time) NativeFrame {
	w, h := target.Bounds.Width, target.Bounds.Height
	pixels := make([]byte, w*h*4)
	stride := w * 4
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			ax, ay := x+target.Bounds.X, y+target.Bounds.Y
			i := y*stride + x*4
			pixels[i] = byte((ax*17 + ay*3) & 0xff)
			pixels[i+1] = byte((ax*5 + ay*11) & 0xff)
			pixels[i+2] = byte((ax ^ ay) & 0xff)
			pixels[i+3] = 255
		}
	}
	return NativeFrame{
		TargetID: target.ID, SessionGeneration: target.SessionGeneration,
		TopologyGeneration: target.TopologyGeneration, Bounds: target.Bounds,
		Width: w, Height: h, Stride: stride, Pixels: pixels,
		Format: PixelRGBA8, ColorSpace: ColorSRGB, Rotation: target.Rotation,
		CapturedAt: capturedAt, Initialized: true,
	}
}

func (r *Runtime) Close() error {
	r.mu.Lock()
	if r.closed {
		r.mu.Unlock()
		return nil
	}
	r.closed = true
	r.sessionGen++
	r.topologyGen++
	clear(r.targets)
	clear(r.workerTargets)
	r.forgetFramesLocked()
	close(r.closeCh)
	backend := r.inputBackend
	captureClient := r.captureClient
	r.mu.Unlock()

	r.inputStateMu.Lock()
	cancel := r.activeInputCancel
	r.inputStateMu.Unlock()
	if cancel != nil {
		cancel()
	}

	timer := time.NewTimer(500 * time.Millisecond)
	defer timer.Stop()
	select {
	case r.inputLane <- struct{}{}:
		<-r.inputLane
	case <-timer.C:
		return &Error{
			Category: "INPUT_OUTCOME_UNKNOWN",
			Message:  "active input did not stop within close cleanup window",
		}
	}

	var closeErr error
	if backend != nil {
		if err := backend.Close(); err != nil {
			closeErr = backendFailed("close input backend", err)
		}
	}
	if captureClient != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		err := captureClient.Close(ctx)
		cancel()
		if err != nil {
			closeErr = errors.Join(closeErr, backendFailed("close capture worker client", err))
		}
	}
	return closeErr
}

func (r *Runtime) Stats() Stats {
	return Stats{Captures: r.captureCount.Load(), Encodes: r.encodeCount.Load()}
}

// ResetSyntheticTopology is internal-only and exists to verify generation
// invalidation before native monitor watchers are implemented.
func (r *Runtime) ResetSyntheticTopology() error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closed {
		return sessionUnavailable("runtime closed")
	}
	if r.cfg.Mode != modeSynthetic {
		return backendUnavailable("synthetic topology is not active")
	}
	r.topologyGen++
	clear(r.targets)
	r.forgetFramesLocked()
	r.addSyntheticTargetLocked()
	return nil
}

func contextError(ctx context.Context) error {
	if ctx == nil {
		return invalid("context is nil")
	}
	switch err := ctx.Err(); {
	case err == nil:
		return nil
	case errors.Is(err, context.Canceled):
		return &Error{Category: "CANCELED", Message: "operation canceled", Cause: err}
	case errors.Is(err, context.DeadlineExceeded):
		return &Error{Category: "DEADLINE_EXCEEDED", Message: "operation deadline exceeded", Retryable: true, Cause: err}
	default:
		return backendFailed("context failure", err)
	}
}

func invalid(message string) *Error {
	return &Error{Category: "INVALID_REQUEST", Message: message}
}
func resourceLimit(message string) *Error {
	return &Error{Category: "RESOURCE_LIMIT", Message: message}
}
func targetChanged(message string) *Error {
	return &Error{Category: "TARGET_CHANGED", Message: message, Retryable: true}
}
func backendUnavailable(message string) *Error {
	return &Error{Category: "BACKEND_UNAVAILABLE", Message: message, Retryable: true}
}
func sessionUnavailable(message string) *Error {
	return &Error{Category: "SESSION_UNAVAILABLE", Message: message}
}
func backendFailed(message string, cause error) *Error {
	return &Error{Category: "BACKEND_FAILED", Message: message, Cause: cause}
}
