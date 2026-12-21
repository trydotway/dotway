//go:build linux && !android && (!cgo || !pipewire)

package computer

func waylandPipeWireAvailable() bool {
	return false
}

func newWaylandPipeWireFrameSource() waylandPipeWireFrameSource {
	return nil
}
