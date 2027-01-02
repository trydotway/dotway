package computer

import "context"

type portalDisplayObservationKey struct{}

// WithPortalDisplayObservation marks the one call that may ask the local user,
// through the operating system's own screen share dialog, for a single picture
// of one whole monitor. It grants nothing. Calls without the mark (input,
// window or region capture, element lists, watching) never reach that dialog.
func WithPortalDisplayObservation(ctx context.Context) context.Context {
	return context.WithValue(ctx, portalDisplayObservationKey{}, true)
}

// PortalDisplayObservation reports the mark of WithPortalDisplayObservation.
func PortalDisplayObservation(ctx context.Context) bool {
	marked, _ := ctx.Value(portalDisplayObservationKey{}).(bool)
	return marked
}
