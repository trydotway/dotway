package tools

import (
	"context"
	"os"
	"time"

	"dotway.dev/agent/internal/buildinfo"
	"dotway.dev/agent/internal/computer"
	"dotway.dev/agent/internal/desktopruntime"
)

func udrCaptureFence(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if computerUseBlocked() {
		return computer.ErrComputerUseDisabled
	}
	if !computerUseGranted(ctx) {
		return computer.ErrComputerUseDisabled
	}
	if _, ok := desktopScope(ctx); !ok {
		return computer.ErrScopeDenied
	}
	return nil
}

type udrFeatureState struct {
	CaptureRequested bool
	InputRequested   bool
	CaptureActive    bool
	InputActive      bool
	Reason           string
}

func envEnabled(name string) bool { return os.Getenv(name) == "1" }

func desktopBackendForSession(ctx context.Context, legacy computer.Backend) (computer.Backend, *computer.UDRAdapter, udrFeatureState) {
	state := udrFeatureState{
		CaptureRequested: envEnabled("DOTWAY_UDR_CAPTURE"),
		InputRequested:   envEnabled("DOTWAY_UDR_INPUT"),
	}
	if legacy == nil || (!state.CaptureRequested && !state.InputRequested) {
		return legacy, nil, state
	}
	if ctx == nil {
		state.Reason = "UDR feature gate requires a session lifecycle context"
		return legacy, nil, state
	}

	var worker *desktopruntime.CaptureWorkerProcess
	var captureClient desktopruntime.CaptureClient
	if state.CaptureRequested {
		var err error
		worker, err = desktopruntime.StartCaptureWorkerProcess(ctx, buildinfo.Agent(), 1)
		if err != nil {
			state.Reason = "UDR capture worker could not start"
			return legacy, nil, state
		}
		captureClient = worker.Client()
		state.CaptureActive = true
	}

	var inputBackend desktopruntime.InputBackend
	if state.InputRequested && state.CaptureActive {
		var err error
		inputBackend, err = computer.NewNativeUDRInputBackend(ctx)
		if err == nil && inputBackend != nil {
			state.InputActive = true
		} else {
			state.Reason = "UDR input adapter is unavailable for the current native session"
		}
	} else if state.InputRequested {
		state.Reason = "UDR input requires the UDR observation gate"
	}

	adapter, err := computer.NewUDRAdapter(ctx, legacy, computer.UDRAdapterOptions{
		CaptureEnabled: state.CaptureActive,
		InputEnabled:   state.InputActive,
		CaptureClient:  captureClient,
		InputBackend:   inputBackend,
		InputFence:     computer.UDRInputFence,
		CaptureFence:   udrCaptureFence,
	})
	if err != nil {
		if worker != nil {
			closeCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			_ = worker.Close(closeCtx)
			cancel()
		}
		state.CaptureActive, state.InputActive = false, false
		state.Reason = "UDR compatibility adapter could not initialize"
		return legacy, nil, state
	}
	go func() {
		<-ctx.Done()
		_ = adapter.CloseUDR()
	}()
	return legacy, adapter, state
}
