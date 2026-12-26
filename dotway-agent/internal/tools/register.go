package tools

import (
	"context"

	"dotway.dev/agent/internal/engine"
)

func RegisterCore(r *engine.Registry, stateDir string) error {
	return RegisterCoreForSession(nil, r, stateDir)
}

func RegisterCoreForSession(ctx context.Context, r *engine.Registry, stateDir string) error {
	return RegisterCoreForSessionWithTaskContext(ctx, r, stateDir, nil)
}

func RegisterCoreForSessionWithTaskContext(ctx context.Context, r *engine.Registry, stateDir string, taskContexts *TaskContextRegistry) error {
	pairs := map[string]engine.Handler{
		"read_file":           readFile,
		"read_multiple_files": readMultipleFiles,
		"write_file":          writeFile,
		"create_directory":    createDirectory,
		"list_directory":      listDirectory,
		"move_file":           moveFile,
		"get_file_info":       getFileInfo,
		"edit_block":          editBlock,
	}
	for name, h := range pairs {
		if err := r.Register(name, h); err != nil {
			return err
		}
	}
	registerSearch(r)
	registerProcess(r)
	registerState(r)
	checkpointStore{stateDir: stateDir}.register(r)
	registerVisionWithTaskContext(r, ctx, stateDir, taskContexts)
	registerPDF(r)
	if err := registerPrivileged(r); err != nil {
		return err
	}
	if err := registerXray(r); err != nil {
		return err
	}
	return nil
}
