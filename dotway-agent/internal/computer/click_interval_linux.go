//go:build linux && !android

package computer

import (
	"encoding/binary"
	"fmt"
	"time"

	"github.com/jezek/xgb/xproto"
)

func (x *xClient) clickInterval() time.Duration {
	const fallback = 90 * time.Millisecond
	for i, screen := range x.setup.Roots {
		if screen.Root != x.root {
			continue
		}
		selection, err := x.atom(fmt.Sprintf("_XSETTINGS_S%d", i), true)
		if err != nil || selection == 0 {
			return fallback
		}
		reply, err := xproto.GetSelectionOwner(x.conn, selection).Reply()
		if err != nil || reply.Owner == 0 {
			return fallback
		}
		raw, err := x.property(reply.Owner, "_XSETTINGS_SETTINGS", xproto.AtomAny, 4096)
		if err == nil {
			if milliseconds := xSettingsDoubleClick(raw); milliseconds >= 50 && milliseconds <= 5000 {
				return time.Duration(milliseconds) * time.Millisecond / 4
			}
		}
	}
	return fallback
}

// xSettingsDoubleClick reads the integer Net/DoubleClickTime from a bounded
// XSettings property. An absent, partial or malformed property yields zero.
func xSettingsDoubleClick(data []byte) uint32 {
	if len(data) < 12 || data[0] > 1 {
		return 0
	}
	var order binary.ByteOrder = binary.LittleEndian
	if data[0] == 1 {
		order = binary.BigEndian
	}
	count := order.Uint32(data[8:12])
	data = data[12:]
	for range count {
		if len(data) < 4 {
			return 0
		}
		kind, size := data[0], int(order.Uint16(data[2:4]))
		padded := (size + 3) &^ 3
		if len(data) < 8+padded {
			return 0
		}
		name := string(data[4 : 4+size])
		data = data[8+padded:] // name padding and setting change serial
		switch kind {
		case 0:
			if len(data) < 4 {
				return 0
			}
			if name == "Net/DoubleClickTime" {
				return order.Uint32(data[:4])
			}
			data = data[4:]
		case 1:
			if len(data) < 4 {
				return 0
			}
			size := (uint64(order.Uint32(data[:4])) + 3) &^ 3
			if size > uint64(len(data)-4) {
				return 0
			}
			data = data[4+int(size):]
		case 2:
			if len(data) < 8 {
				return 0
			}
			data = data[8:]
		default:
			return 0
		}
	}
	return 0
}
