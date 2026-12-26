package main

import (
	"errors"
	"io"
	"os"
	"strconv"
	"strings"

	"dotway.dev/agent/internal/buildinfo"
	"dotway.dev/agent/internal/desktopruntime"
)

func captureWorkerCommand(args []string) error {
	return captureWorkerCommandIO(args, os.Stdin, os.Stdout, os.Getenv)
}

func captureWorkerCommandIO(args []string, in io.Reader, out io.Writer, getenv func(string) string) error {
	if len(args) != 0 {
		return errors.New("capture-worker accepts no arguments")
	}
	if getenv == nil {
		return errors.New("capture-worker environment reader is unavailable")
	}
	raw := strings.TrimSpace(getenv(desktopruntime.CaptureWorkerSessionEnv))
	sessionGen, err := strconv.ParseUint(raw, 10, 64)
	if err != nil || sessionGen == 0 {
		return errors.New("capture-worker session generation is missing or invalid")
	}
	return desktopruntime.ServeCaptureWorker(
		in,
		out,
		desktopruntime.WorkerConfig{
			Build:             buildinfo.Agent(),
			SessionGeneration: sessionGen,
		},
		newNativeCaptureWorkerBackend(),
	)
}
