package tools

import (
	"context"
	"fmt"
	"runtime"

	"dotway.dev/agent/internal/broker"
	"dotway.dev/agent/internal/engine"
)

func registerPrivileged(r *engine.Registry) error {
	cfg, ok, err := broker.ClientConfig()
	if err != nil {
		return err
	}
	if !ok {
		return nil
	}
	client, err := broker.NewClient(cfg)
	if err != nil {
		return err
	}
	if err := r.Register("privileged_process", func(ctx context.Context, args map[string]any) (any, error) {
		command, err := strArg(args, "command")
		if err != nil {
			return nil, err
		}
		meta := engine.ExecutionMetaFromContext(ctx)
		req := broker.RunRequest{
			Capability: "process.run", Command: command, Shell: optString(args, "shell", ""), CWD: optString(args, "cwd", ""),
			TimeoutMS: intArg(args, "timeout_ms", 60000),
			Context: broker.ExecutionContext{
				CorrelationID: meta.CorrelationID, JobID: meta.JobID, Actor: meta.Actor,
				DeviceID: meta.DeviceID, IdempotencyKey: meta.IdempotencyKey,
			},
		}
		result, err := client.Run(ctx, req)
		if err != nil {
			return nil, err
		}
		return broker.FormatResult(result), nil
	}); err != nil {
		return err
	}
	if err := r.Register("system_reboot", func(ctx context.Context, _ map[string]any) (any, error) {
		return invokePower(ctx, client, "reboot")
	}); err != nil {
		return err
	}
	if err := r.Register("system_shutdown", func(ctx context.Context, _ map[string]any) (any, error) {
		return invokePower(ctx, client, "shutdown")
	}); err != nil {
		return err
	}
	return nil
}

func invokePower(ctx context.Context, client *broker.Client, action string) (any, error) {
	var command, shell string
	switch runtime.GOOS {
	case "windows":
		shell = "cmd"
		if action == "reboot" {
			command = "shutdown.exe /r /t 0 /f"
		} else {
			command = "shutdown.exe /s /t 0 /f"
		}
	case "darwin":
		shell = "sh"
		if action == "reboot" {
			command = "/sbin/shutdown -r now"
		} else {
			command = "/sbin/shutdown -h now"
		}
	default:
		shell = "bash"
		if action == "reboot" {
			command = "systemctl reboot"
		} else {
			command = "systemctl poweroff"
		}
	}
	meta := engine.ExecutionMetaFromContext(ctx)
	result, err := client.Run(ctx, broker.RunRequest{
		Capability: "system." + action, Command: command, Shell: shell, TimeoutMS: 15000,
		Context: broker.ExecutionContext{
			CorrelationID: meta.CorrelationID, JobID: meta.JobID, Actor: meta.Actor,
			DeviceID: meta.DeviceID, IdempotencyKey: meta.IdempotencyKey,
		},
	})
	if err != nil {
		return nil, fmt.Errorf("%s failed: %w", action, err)
	}
	return broker.FormatResult(result), nil
}
