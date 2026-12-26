package computer

import (
	"context"
	"image"
)

// CheckInputForTest lets a synthetic backend outside this package run the
// target check that native backends run before input.
func CheckInputForTest(ctx context.Context, p image.Point) error {
	return checkInitialInput(ctx, &p)
}
