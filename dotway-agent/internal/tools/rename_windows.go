//go:build windows

package tools

import (
	"fmt"
	"os"
)

func renameScoped(sourceRoot *os.Root, source string, destRoot *os.Root, destination string) error {
	if sourceRoot.Name() != destRoot.Name() {
		return fmt.Errorf("cross-root Windows move requires native handle-relative rename adapter")
	}
	return sourceRoot.Rename(source, destination)
}
