package desktopruntime

import (
	"context"
	"sync"
)

type SyntheticInputEvent struct {
	Kind   string
	Point  InputPoint
	Button string
	Down   bool
	DX     int
	DY     int
	Key    string
	Text   string
}

type syntheticInputFault struct {
	At                int
	MayHaveDispatched bool
	Category          string
	Used              bool
}

type syntheticInputBackend struct {
	mu sync.Mutex

	events   []SyntheticInputEvent
	physical PhysicalInputState
	fault    syntheticInputFault
	effects  int
	block    <-chan struct{}
	closed   bool
}

func newSyntheticInputBackend() *syntheticInputBackend {
	return &syntheticInputBackend{
		physical: PhysicalInputState{
			Supported: true,
			Buttons:   map[string]bool{},
			Modifiers: map[string]bool{},
		},
	}
}

func (b *syntheticInputBackend) ID() string { return "synthetic" }

func (b *syntheticInputBackend) Capabilities() InputBackendCapabilities {
	return InputBackendCapabilities{
		Move: true, Click: true, Scroll: true, Drag: true, KeyChord: true, TypeText: true,
		PhysicalConflictDetection: true, AbsolutePointer: true, ExactTargetFence: true,
		UnicodeText: true, IME: false, MaxTextBytes: 64 << 10,
	}
}

func copyBoolMap(in map[string]bool) map[string]bool {
	out := make(map[string]bool, len(in))
	for k, v := range in {
		out[k] = v
	}
	return out
}

func (b *syntheticInputBackend) PhysicalState(context.Context, Target) (PhysicalInputState, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.closed {
		return PhysicalInputState{}, sessionUnavailable("synthetic input backend closed")
	}
	return PhysicalInputState{
		Supported: b.physical.Supported,
		Buttons:   copyBoolMap(b.physical.Buttons),
		Modifiers: copyBoolMap(b.physical.Modifiers),
	}, nil
}

func (b *syntheticInputBackend) emit(ctx context.Context, event SyntheticInputEvent) (InputEffectResult, error) {
	b.mu.Lock()
	block := b.block
	closed := b.closed
	b.mu.Unlock()
	if closed {
		return InputEffectResult{}, sessionUnavailable("synthetic input backend closed")
	}
	if block != nil {
		select {
		case <-ctx.Done():
			return InputEffectResult{}, contextError(ctx)
		case <-block:
		}
	}
	if err := contextError(ctx); err != nil {
		return InputEffectResult{}, err
	}

	b.mu.Lock()
	defer b.mu.Unlock()
	if b.closed {
		return InputEffectResult{}, sessionUnavailable("synthetic input backend closed")
	}
	b.effects++
	if b.fault.At > 0 && b.effects == b.fault.At && !b.fault.Used {
		b.fault.Used = true
		category := b.fault.Category
		if category == "" {
			category = "BACKEND_FAILED"
		}
		if b.fault.MayHaveDispatched {
			b.events = append(b.events, event)
		}
		return InputEffectResult{
			MayHaveDispatched: b.fault.MayHaveDispatched,
			Completed:         false,
		}, &Error{Category: category, Message: "synthetic input fault"}
	}
	b.events = append(b.events, event)
	return InputEffectResult{MayHaveDispatched: true, Completed: true}, nil
}

func (b *syntheticInputBackend) Move(ctx context.Context, _ Target, point InputPoint) (InputEffectResult, error) {
	return b.emit(ctx, SyntheticInputEvent{Kind: "move", Point: point})
}

func (b *syntheticInputBackend) Button(ctx context.Context, _ Target, button string, down bool) (InputEffectResult, error) {
	return b.emit(ctx, SyntheticInputEvent{Kind: "button", Button: button, Down: down})
}

func (b *syntheticInputBackend) Scroll(ctx context.Context, _ Target, dx, dy int) (InputEffectResult, error) {
	return b.emit(ctx, SyntheticInputEvent{Kind: "scroll", DX: dx, DY: dy})
}

func (b *syntheticInputBackend) Key(ctx context.Context, _ Target, key string, down bool) (InputEffectResult, error) {
	return b.emit(ctx, SyntheticInputEvent{Kind: "key", Key: key, Down: down})
}

func (b *syntheticInputBackend) Text(ctx context.Context, _ Target, text string) (InputEffectResult, error) {
	return b.emit(ctx, SyntheticInputEvent{Kind: "text", Text: text})
}

func (b *syntheticInputBackend) Close() error {
	b.mu.Lock()
	b.closed = true
	b.mu.Unlock()
	return nil
}

func (b *syntheticInputBackend) eventsSnapshot() []SyntheticInputEvent {
	b.mu.Lock()
	defer b.mu.Unlock()
	return append([]SyntheticInputEvent(nil), b.events...)
}

func (b *syntheticInputBackend) setPhysical(state PhysicalInputState) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.physical = PhysicalInputState{
		Supported: state.Supported,
		Buttons:   copyBoolMap(state.Buttons),
		Modifiers: copyBoolMap(state.Modifiers),
	}
}

func (b *syntheticInputBackend) setFault(at int, mayHaveDispatched bool, category string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.fault = syntheticInputFault{
		At: at, MayHaveDispatched: mayHaveDispatched, Category: category,
	}
	b.effects = 0
}

func (b *syntheticInputBackend) setBlock(block <-chan struct{}) {
	b.mu.Lock()
	b.block = block
	b.mu.Unlock()
}
