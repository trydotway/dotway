//go:build !linux || android

package tools

import (
	"context"
	"os"
)

const e2eeStageAccess = os.O_WRONLY

func (*e2eeTransferFile) verifyStaged(context.Context) error { return nil }
