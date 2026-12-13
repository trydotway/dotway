package tools

import (
	"context"
	"image"
	"testing"
	"time"

	"dotway.dev/agent/internal/computer"
)

type settleWatchFixture struct {
	*v2Fixture
	starts int
	watch  *settleWatch
}

type settleWatch struct {
	waits  int
	closed int
}

func (f *settleWatchFixture) StartDamageWatch(context.Context, computer.Window) (computer.DamageWatch, error) {
	f.starts++
	f.watch = &settleWatch{}
	return f.watch, nil
}

func (w *settleWatch) Wait(ctx context.Context, d time.Duration) (bool, error) {
	w.waits++
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return false, ctx.Err()
	case <-timer.C:
		return false, nil
	}
}

func (*settleWatch) Signal() string { return "scstream_status" }

func (w *settleWatch) Close() error {
	w.closed++
	return nil
}

func TestSettleReusesAndClosesDamageWatch(t *testing.T) {
	f := &settleWatchFixture{v2Fixture: newV2Fixture()}
	f.frames = func(int) image.Image { return solid(90) }
	v := &visionRuntime{backend: f}
	args := v2Args(map[string]any{"type": "click", "x": 10, "y": 10})
	args["settle"] = fastSettle
	_, _, receipts := runV2(t, v, args)
	settle := receipts[0]["settle"].(map[string]any)
	if f.starts != 1 || f.watch == nil || f.watch.waits < 1 || f.watch.closed != 1 {
		t.Fatalf("watch lifecycle starts=%d watch=%+v", f.starts, f.watch)
	}
	if settle["signal"] != "scstream_status" || settle["settled"] != true {
		t.Fatalf("settle did not use native watch: %#v", settle)
	}
}
