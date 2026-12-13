//go:build qualification && linux

package main

// Test-only Core initialization fixture (Spec001 T066/T072; G13). Built only
// with `-tags qualification`, never in shipped binaries, and selected by its
// first argument before main runs, so shipped code is unchanged.
//
// `dotway-agent qualify-idle` performs the same bootstrap as `serve` (state
// directory resolution, tool registry and HTTP handler) but never opens a
// listener. When initialization completes it writes
// "core-initialized <CLOCK_MONOTONIC ns> <tools>" to the inherited pipe named
// by DOTWAY_QUAL_READY_FD, then idles until SIGTERM or SIGINT.

import (
	"fmt"
	"log"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"syscall"
	"time"

	"golang.org/x/sys/unix"

	"dotway.dev/agent/internal/engine"
)

func init() {
	if len(os.Args) < 2 || os.Args[1] != "qualify-idle" {
		return
	}
	os.Exit(qualifyIdle())
}

func monotonicNanos() int64 {
	var ts unix.Timespec
	if err := unix.ClockGettime(unix.CLOCK_MONOTONIC, &ts); err != nil {
		return -1
	}
	return ts.Nano()
}

func qualifyIdle() int {
	stop := make(chan os.Signal, 1)
	signal.Notify(stop, syscall.SIGTERM, os.Interrupt)
	reg, err := registry("")
	if err != nil {
		fmt.Fprintln(os.Stderr, "qualify-idle:", err)
		return 1
	}
	logger := log.New(os.Stderr, "dotway-agent ", log.LstdFlags|log.Lmicroseconds)
	server := &http.Server{
		Handler:           (&engine.Server{Registry: reg, Logger: logger}).Handler(),
		ReadHeaderTimeout: 5 * time.Second, IdleTimeout: 60 * time.Second,
	}
	ready := monotonicNanos()
	logger.Printf("mode=qualification-idle listener=none tools=%d", len(reg.Tools()))
	if fd, err := strconv.Atoi(os.Getenv("DOTWAY_QUAL_READY_FD")); err == nil && fd > 2 {
		pipe := os.NewFile(uintptr(fd), "ready")
		fmt.Fprintf(pipe, "core-initialized %d %d\n", ready, len(reg.Tools()))
		_ = pipe.Close()
	}
	<-stop
	_ = server.Close()
	return 0
}
