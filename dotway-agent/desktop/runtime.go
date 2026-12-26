package desktop

import (
	"context"
	"runtime"
	"time"

	"dotway.dev/agent/internal/desktopruntime"
)

const MaxCapturePixels = 32 << 20

type RuntimeMode string

const (
	ModeAuto      RuntimeMode = "auto"
	ModeSynthetic RuntimeMode = "synthetic"
)

type Options struct {
	Mode           RuntimeMode
	MaxConcurrent  int
	MaxInputQueue  int
	DefaultTimeout time.Duration
	InputFence     InputFence
}

type Runtime interface {
	Capabilities(context.Context) (Capabilities, error)
	Targets(context.Context, TargetQuery) ([]Target, error)
	Display() DisplayRuntime
	Input() InputRuntime
	Close() error
}

type DisplayRuntime interface {
	Capture(context.Context, CaptureRequest) (CaptureResult, error)
}

type InputRuntime interface {
	Move(context.Context, MoveRequest) (InputReceipt, error)
	Click(context.Context, ClickRequest) (InputReceipt, error)
	Scroll(context.Context, ScrollRequest) (InputReceipt, error)
	Drag(context.Context, DragRequest) (InputReceipt, error)
	Key(context.Context, KeyRequest) (InputReceipt, error)
	TypeText(context.Context, TypeTextRequest) (InputReceipt, error)
}

func Open(ctx context.Context, opts Options) (Runtime, error) {
	if ctx == nil {
		return nil, &Error{Category: CategoryInvalidRequest, Message: "context is nil"}
	}
	if err := ctx.Err(); err != nil {
		return nil, mapError(err)
	}
	mode := string(opts.Mode)
	if mode == "" {
		mode = string(ModeAuto)
	}
	var fence desktopruntime.InputFence
	if opts.InputFence != nil {
		fence = func(ctx context.Context, check desktopruntime.FenceCheck) error {
			err := opts.InputFence(ctx, InputFenceCheck{
				Stage: InputFenceStage(check.Stage), ActionKind: ActionKind(check.ActionKind),
				Target: TargetID(check.TargetID), Frame: FrameID(check.FrameID),
				SessionGeneration: check.SessionGeneration, TopologyGeneration: check.TopologyGeneration,
				ExpectedContext: check.ExpectedContext, FenceGeneration: check.FenceGeneration,
				SequenceIndex: check.SequenceIndex,
			})
			if err == nil {
				return nil
			}
			if e, ok := err.(*Error); ok {
				return &desktopruntime.Error{
					Category: string(e.Category), Message: e.Message, Retryable: e.Retryable, Cause: e.Cause,
				}
			}
			return &desktopruntime.Error{Category: string(CategoryScopeDenied), Message: "input integration fence rejected context"}
		}
	}
	core, err := desktopruntime.Open(ctx, desktopruntime.Config{
		Mode:           mode,
		MaxConcurrent:  opts.MaxConcurrent,
		MaxInputQueue:  opts.MaxInputQueue,
		DefaultTimeout: opts.DefaultTimeout,
		MaxPixels:      MaxCapturePixels,
		Platform:       runtime.GOOS,
		Architecture:   runtime.GOARCH,
		InputFence:     fence,
	})
	if err != nil {
		return nil, mapError(err)
	}
	return &runtimeImpl{core: core}, nil
}

type runtimeImpl struct{ core *desktopruntime.Runtime }

func (r *runtimeImpl) Capabilities(ctx context.Context) (Capabilities, error) {
	c, err := r.core.Capabilities(ctx)
	if err != nil {
		return Capabilities{}, mapError(err)
	}
	return convertCapabilities(c), nil
}

func (r *runtimeImpl) Targets(ctx context.Context, query TargetQuery) ([]Target, error) {
	kinds := make([]string, 0, len(query.Kinds))
	for _, k := range query.Kinds {
		kinds = append(kinds, string(k))
	}
	targets, err := r.core.Targets(ctx, desktopruntime.TargetQuery{Kinds: kinds, PrimaryOnly: query.PrimaryOnly})
	if err != nil {
		return nil, mapError(err)
	}
	out := make([]Target, 0, len(targets))
	for _, t := range targets {
		out = append(out, convertTarget(t))
	}
	return out, nil
}

func (r *runtimeImpl) Display() DisplayRuntime { return displayImpl{r: r} }
func (r *runtimeImpl) Input() InputRuntime     { return inputImpl{r: r} }

func (r *runtimeImpl) Close() error { return mapError(r.core.Close()) }

type displayImpl struct{ r *runtimeImpl }

func (d displayImpl) Capture(ctx context.Context, req CaptureRequest) (CaptureResult, error) {
	var region *desktopruntime.Rect
	if req.Region != nil {
		region = &desktopruntime.Rect{X: req.Region.X, Y: req.Region.Y, Width: req.Region.Width, Height: req.Region.Height}
	}
	got, err := d.r.core.Capture(ctx, desktopruntime.CaptureRequest{
		RequestID: req.RequestID,
		TargetID:  string(req.Target),
		Region:    region,
		Output: desktopruntime.Output{
			Format: string(req.Output.Format), MaxWidth: req.Output.MaxWidth,
			MaxHeight: req.Output.MaxHeight, Quality: req.Output.Quality,
		},
	})
	if err != nil {
		return CaptureResult{}, mapError(err)
	}
	return convertCapture(got), nil
}

type inputImpl struct{ r *runtimeImpl }

func internalActionContext(ac ActionContext) desktopruntime.InputActionContext {
	return desktopruntime.InputActionContext{
		TargetID: string(ac.Target), SessionGeneration: ac.SessionGeneration,
		TopologyGeneration: ac.TopologyGeneration, FrameID: string(ac.Frame),
		ExpectedContext: ac.ExpectedContext, FenceGeneration: ac.FenceGeneration,
	}
}

func modifierStrings(mods Modifier) []string {
	known := ModCtrl | ModAlt | ModShift | ModMeta
	if mods&^known != 0 {
		return []string{"__invalid_modifier__"}
	}
	out := make([]string, 0, 4)
	if mods&ModCtrl != 0 {
		out = append(out, "ctrl")
	}
	if mods&ModAlt != 0 {
		out = append(out, "alt")
	}
	if mods&ModShift != 0 {
		out = append(out, "shift")
	}
	if mods&ModMeta != 0 {
		out = append(out, "meta")
	}
	return out
}

func (i inputImpl) Move(ctx context.Context, req MoveRequest) (InputReceipt, error) {
	rec, err := i.r.core.Move(ctx, desktopruntime.MoveInputRequest{
		RequestID: req.RequestID, Context: internalActionContext(req.Context),
		Point: desktopruntime.InputPoint{X: req.Point.X, Y: req.Point.Y},
	})
	return convertReceipt(rec), mapError(err)
}

func (i inputImpl) Click(ctx context.Context, req ClickRequest) (InputReceipt, error) {
	rec, err := i.r.core.Click(ctx, desktopruntime.ClickInputRequest{
		RequestID: req.RequestID, Context: internalActionContext(req.Context),
		Point:  desktopruntime.InputPoint{X: req.Point.X, Y: req.Point.Y},
		Button: string(req.Button), Count: req.Count,
	})
	return convertReceipt(rec), mapError(err)
}

func (i inputImpl) Scroll(ctx context.Context, req ScrollRequest) (InputReceipt, error) {
	rec, err := i.r.core.Scroll(ctx, desktopruntime.ScrollInputRequest{
		RequestID: req.RequestID, Context: internalActionContext(req.Context),
		Point: desktopruntime.InputPoint{X: req.Point.X, Y: req.Point.Y},
		DX:    req.DX, DY: req.DY,
	})
	return convertReceipt(rec), mapError(err)
}

func (i inputImpl) Drag(ctx context.Context, req DragRequest) (InputReceipt, error) {
	rec, err := i.r.core.Drag(ctx, desktopruntime.DragInputRequest{
		RequestID: req.RequestID, Context: internalActionContext(req.Context),
		From:   desktopruntime.InputPoint{X: req.From.X, Y: req.From.Y},
		To:     desktopruntime.InputPoint{X: req.To.X, Y: req.To.Y},
		Button: string(req.Button), Duration: req.Duration, Steps: req.Steps,
	})
	return convertReceipt(rec), mapError(err)
}

func (i inputImpl) Key(ctx context.Context, req KeyRequest) (InputReceipt, error) {
	rec, err := i.r.core.Key(ctx, desktopruntime.KeyInputRequest{
		RequestID: req.RequestID, Context: internalActionContext(req.Context),
		Chord:  desktopruntime.KeyChord{Key: req.Chord.Key, Modifiers: modifierStrings(req.Chord.Mods)},
		Repeat: req.Repeat,
	})
	return convertReceipt(rec), mapError(err)
}

func (i inputImpl) TypeText(ctx context.Context, req TypeTextRequest) (InputReceipt, error) {
	rec, err := i.r.core.TypeText(ctx, desktopruntime.TypeTextInputRequest{
		RequestID: req.RequestID, Context: internalActionContext(req.Context),
		Text: req.Text, Delay: req.Delay,
	})
	return convertReceipt(rec), mapError(err)
}

func convertTarget(t desktopruntime.Target) Target {
	return Target{
		ID: TargetID(t.ID), Kind: TargetKind(t.Kind),
		Bounds:  Rect{X: t.Bounds.X, Y: t.Bounds.Y, Width: t.Bounds.Width, Height: t.Bounds.Height},
		Primary: t.Primary, Scale: Scale{X: t.ScaleX, Y: t.ScaleY}, Rotation: Rotation(t.Rotation),
		SessionGeneration: t.SessionGeneration, TopologyGeneration: t.TopologyGeneration, Label: t.Label,
	}
}

func convertCapabilities(c desktopruntime.Capabilities) Capabilities {
	formats := make([]ImageFormat, 0, len(c.DisplayFormats))
	for _, f := range c.DisplayFormats {
		formats = append(formats, ImageFormat(f))
	}
	kinds := make([]TargetKind, 0, len(c.TargetKinds))
	for _, k := range c.TargetKinds {
		kinds = append(kinds, TargetKind(k))
	}
	return Capabilities{
		Platform: c.Platform, Architecture: c.Architecture,
		SessionState: SessionState(c.SessionState), DisplayConsent: ConsentState(c.DisplayConsent),
		InputConsent: ConsentState(c.InputConsent), SessionGeneration: c.SessionGeneration,
		TopologyGeneration: c.TopologyGeneration,
		Display: DisplayCapabilities{
			Ready: c.DisplayReady, Backend: c.DisplayBackend, Formats: formats,
			TargetKinds: kinds, NativePixels: c.NativePixels, Reason: c.DisplayReason,
		},
		Input: InputCapabilities{
			Ready: c.InputReady, Backend: c.InputBackend, Move: c.InputMove, Click: c.InputClick,
			Scroll: c.InputScroll, Drag: c.InputDrag, KeyChord: c.InputKeyChord, TypeText: c.InputTypeText,
			PhysicalConflictDetection: c.InputPhysicalConflict, AbsolutePointer: c.InputAbsolutePointer,
			ExactTargetFence: c.InputExactTargetFence, UnicodeText: c.InputUnicodeText,
			IME: c.InputIME, MaxTextBytes: c.InputMaxTextBytes, Reason: c.InputReason,
		},
	}
}

func convertCapture(g desktopruntime.CaptureResult) CaptureResult {
	return CaptureResult{
		RequestID: g.RequestID, FrameID: FrameID(g.FrameID), Target: TargetID(g.TargetID),
		SessionGeneration: g.SessionGeneration, TopologyGeneration: g.TopologyGeneration,
		Backend: g.Backend, CapturedAt: g.CapturedAt, CompletedAt: g.CompletedAt,
		Source: SourceGeometry{
			Bounds: Rect{X: g.Source.X, Y: g.Source.Y, Width: g.Source.Width, Height: g.Source.Height},
			Scale:  Scale{X: g.ScaleX, Y: g.ScaleY}, Rotation: Rotation(g.Rotation),
		},
		Output: OutputGeometry{Width: g.OutputWidth, Height: g.OutputHeight},
		Transform: Transform{
			Source:      Rect{X: g.Source.X, Y: g.Source.Y, Width: g.Source.Width, Height: g.Source.Height},
			OutputWidth: g.OutputWidth, OutputHeight: g.OutputHeight, ScaleX: g.TransformScaleX, ScaleY: g.TransformScaleY,
		},
		Image:     Image{Format: ImageFormat(g.Format), Width: g.OutputWidth, Height: g.OutputHeight, Stride: g.Stride, Bytes: g.Bytes},
		Freshness: Freshness(g.Freshness), FallbackReason: g.FallbackReason,
	}
}

func convertReceipt(r desktopruntime.InputReceipt) InputReceipt {
	return InputReceipt{
		RequestID: r.RequestID, ActionID: r.ActionID, ActionKind: ActionKind(r.Kind),
		Target: TargetID(r.TargetID), Frame: FrameID(r.FrameID), SessionGeneration: r.SessionGeneration,
		TopologyGeneration: r.TopologyGeneration, Backend: r.Backend, Phase: DispatchPhase(r.Phase),
		Cleanup: CleanupStatus(r.Cleanup), StartedAt: r.StartedAt, CompletedAt: r.CompletedAt,
		Category: ErrorCategory(r.Category),
	}
}

func mapError(err error) error {
	if err == nil {
		return nil
	}
	if e, ok := err.(*desktopruntime.Error); ok {
		return &Error{Category: ErrorCategory(e.Category), Message: e.Message, Retryable: e.Retryable, Cause: e.Cause}
	}
	return &Error{Category: CategoryBackendFailed, Message: err.Error(), Cause: err}
}
