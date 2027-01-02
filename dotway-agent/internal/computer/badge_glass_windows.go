//go:build windows

package computer

import (
	"image"
	"unsafe"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"
)

const badgeMaterialAlpha = 60

var badgeSetLayerAlpha = user32.NewProc("SetLayeredWindowAttributes")

// badgeTransparency reads two settings of the person: contrast themes, and
// "Transparency effects". known is false when Windows does not tell.
func badgeTransparency() (on, known bool) {
	var contrast struct {
		size, flags uint32
		scheme      *uint16
	}
	contrast.size = uint32(unsafe.Sizeof(contrast))
	if ok, _, _ := goldenSystemParametersInfo.Call(0x0042, uintptr(contrast.size), uintptr(unsafe.Pointer(&contrast)), 0); ok == 0 { // SPI_GETHIGHCONTRAST
		return false, false
	} else if contrast.flags&1 != 0 {
		return false, true
	}
	key, err := registry.OpenKey(registry.CURRENT_USER, `Software\Microsoft\Windows\CurrentVersion\Themes\Personalize`, registry.QUERY_VALUE)
	if err != nil {
		return false, false
	}
	defer key.Close()
	value, _, err := key.GetIntegerValue("EnableTransparency")
	return value == 1, err == nil
}

// Acrylic may become an opaque fill even when DwmSetWindowAttribute succeeds.
// In that case, or if the preference is unknown, retain just the RGBA pill.
func badgeCanUseAcrylic() bool {
	on, known := badgeTransparency()
	return on && known && winMetric(0x1000) == 0 // SM_REMOTESESSION
}

// The layered logo and controls never receive a full-window system backdrop.
// DWM paints only a click-through surface inside the straight part of the pill. Any
// failure leaves the primary HWND and its translucent rendering intact.
func (s *goldenWindowState) attachGlass(hwnd uintptr) {
	if s.glass != 0 || goldenDWMSetWindowAttribute.Find() != nil {
		return
	}
	r := s.glassBounds(goldenBounds(hwnd).Min)
	ex := uintptr(goldenWS_EX_TOPMOST | goldenWS_EX_TOOLWINDOW | goldenWS_EX_NOACTIVATE | goldenWS_EX_LAYERED | goldenWS_EX_TRANSPARENT)
	h, _, _ := goldenCreateWindowEx.Call(ex, uintptr(unsafe.Pointer(goldenClassName)), 0, goldenWS_POPUP,
		uintptr(r.Min.X), uintptr(r.Min.Y), uintptr(r.Dx()), uintptr(r.Dy()), 0, 0, 0, 0)
	if h == 0 {
		return
	}
	defer func() {
		if s.glass == 0 {
			goldenDestroyWindow.Call(h)
		}
	}()
	// Match the blue tint even when the desktop uses a light theme.
	dark := uint32(1)
	goldenDWMSetWindowAttribute.Call(h, 20, uintptr(unsafe.Pointer(&dark)), unsafe.Sizeof(dark)) // DWMWA_USE_IMMERSIVE_DARK_MODE
	if ok, _, _ := badgeSetLayerAlpha.Call(h, 0, badgeMaterialAlpha, 2); ok == 0 {
		return
	}
	backdrop := uint32(goldenDWMSBT_TRANSIENTWINDOW)
	if hr, _, _ := goldenDWMSetWindowAttribute.Call(h, goldenDWMWA_SYSTEMBACKDROP_TYPE, uintptr(unsafe.Pointer(&backdrop)), unsafe.Sizeof(backdrop)); int32(hr) < 0 {
		return
	}
	pid := windows.GetCurrentProcessId()
	tid, _, _ := goldenGetCurrentThreadID.Call()
	goldenStates.Store(h, &goldenWindowState{registration: goldenRegistration{hwnd: h, pid: int(pid), windowID: windowHandleID(h, pid, tid)}})
	if ok, _, _ := goldenSetWindowPos.Call(h, hwnd, uintptr(r.Min.X), uintptr(r.Min.Y), uintptr(r.Dx()), uintptr(r.Dy()), goldenSWP_NOACTIVATE|goldenSWP_SHOWWINDOW); ok == 0 {
		goldenStates.Delete(h)
		return
	}
	s.glass = h
}

func (s *goldenWindowState) glassBounds(pos image.Point) image.Rectangle {
	px := func(n int) int { return goldenScale(n, s.dpi) }
	// System backdrops can paint the full HWND even with SetWindowRgn.
	// Keep the entire rectangle within the two 20 DIP end caps. Only
	// the original per-pixel layer paints the rim and curved edges.
	return image.Rect(px(20), px(41), px(168), px(79)).Add(pos)
}

// Extend the dark material tint under the round ends. Use only the
// existing alpha coverage, never pixels from the underlying application.
func (s *goldenWindowState) tintGlassEnds(im *image.RGBA) {
	r := s.glassBounds(image.Point{})
	for _, span := range [][2]int{{0, r.Min.X}, {r.Max.X, im.Rect.Dx()}} {
		for y := r.Min.Y; y < r.Max.Y; y++ {
			for x := span[0]; x < span[1]; x++ {
				c := im.RGBAAt(x, y)
				if c.A == 0 || c.A == 255 {
					continue
				}
				// Composite a neutral dark tint behind the premultiplied
				// foreground, tapering at antialiased boundary pixels.
				a := (badgeMaterialAlpha*int(255-c.A)*min(144, int(c.A)) + 255*72) / (255 * 144)
				tint := uint8((a*86 + 127) / 255)
				c.R += tint
				c.G += tint
				c.B += tint
				c.A += uint8(a)
				im.SetRGBA(x, y, c)
			}
		}
	}
}

func (s *goldenWindowState) moveGlass(hwnd uintptr) {
	if s.glass == 0 {
		return
	}
	at := s.glassBounds(goldenBounds(hwnd).Min).Min
	if ok, _, _ := goldenSetWindowPos.Call(s.glass, hwnd, uintptr(at.X), uintptr(at.Y), 0, 0, 1|goldenSWP_NOACTIVATE); ok == 0 {
		s.dropGlass()
	}
}

func (s *goldenWindowState) dropGlass() {
	if s.glass != 0 {
		goldenStates.Delete(s.glass)
		goldenDestroyWindow.Call(s.glass)
		s.glass = 0
	}
}
