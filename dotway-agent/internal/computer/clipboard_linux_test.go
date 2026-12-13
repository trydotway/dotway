//go:build linux && !android

package computer

import (
	"context"
	"errors"
	"image"
	"strings"
	"testing"
	"time"

	"github.com/jezek/xgb"
	"github.com/jezek/xgb/xproto"
)

type clipboardTestTransfer struct {
	chunks  [][]byte
	hint    uint32
	stalled bool
	nonText bool
	latin1  bool
}

func TestX11ClipboardIncremental(t *testing.T) {
	xvfbFixture(t)
	exact := strings.Repeat("x", MaxClipboardBytes)
	for _, tc := range []struct {
		name string
		clipboardTestTransfer
		want      string
		wantError string
	}{
		{
			name:                  "Unicode splits across chunks",
			clipboardTestTransfer: clipboardTestTransfer{chunks: [][]byte{[]byte("caf\xc3"), []byte("\xa9 中")}},
			want:                  "café 中",
		},
		{
			name:                  "legacy Latin-1 fallback",
			clipboardTestTransfer: clipboardTestTransfer{latin1: true, chunks: [][]byte{[]byte("caf\xe9")}},
			want:                  "café",
		},
		{
			name:                  "exact byte limit",
			clipboardTestTransfer: clipboardTestTransfer{chunks: [][]byte{[]byte(exact[:16384]), []byte(exact[16384:])}},
			want:                  exact,
		},
		{
			name:                  "empty non-text clipboard",
			clipboardTestTransfer: clipboardTestTransfer{nonText: true},
		},
		{
			name:                  "oversized lower bound",
			clipboardTestTransfer: clipboardTestTransfer{hint: MaxClipboardBytes + 1},
			wantError:             "oversized X11 clipboard transfer header",
		},
		{
			name:                  "oversized accumulated chunks",
			clipboardTestTransfer: clipboardTestTransfer{chunks: [][]byte{[]byte(exact), []byte("extra")}},
			wantError:             "oversized X11 clipboard transfer chunk",
		},
		{
			name:                  "invalid Unicode",
			clipboardTestTransfer: clipboardTestTransfer{chunks: [][]byte{{0xff}}},
			wantError:             "invalid or oversized text",
		},
		{
			name:                  "cancel after transfer acknowledgement",
			clipboardTestTransfer: clipboardTestTransfer{stalled: true},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, stop := context.WithCancel(t.Context())
			defer stop()
			startClipboardTestOwner(t, tc.clipboardTestTransfer, stop)
			value, err := New().ReadClipboard(ctx)
			switch {
			case tc.stalled:
				if value != "" || !errors.Is(err, context.Canceled) {
					t.Fatalf("canceled clipboard read length=%d, error=%v", len(value), err)
				}
			case tc.wantError != "":
				if value != "" || err == nil || !strings.Contains(err.Error(), tc.wantError) {
					t.Fatalf("clipboard read length=%d, error=%v, want %q", len(value), err, tc.wantError)
				}
			case err != nil || value != tc.want:
				t.Fatalf("clipboard read length=%d, want length=%d, error=%v", len(value), len(tc.want), err)
			}
		})
	}
}

func startClipboardTestOwner(t *testing.T, transfer clipboardTestTransfer, cancel context.CancelFunc) {
	t.Helper()
	c, err := openClipboard(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	conn := c.client.conn
	if err := xproto.SetSelectionOwnerChecked(conn, c.window, c.selection, 0).Check(); err != nil {
		c.client.close()
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		err := serveClipboardTest(c, transfer, cancel)
		c.client.close()
		done <- err
	}()
	t.Cleanup(func() {
		_ = c.client.wire.Close()
		select {
		case err := <-done:
			if err != nil {
				t.Errorf("synthetic clipboard owner: %v", err)
			}
		case <-time.After(time.Second):
			t.Error("synthetic clipboard owner did not stop")
		}
	})
}

func serveClipboardTest(c *xClipboard, transfer clipboardTestTransfer, cancel context.CancelFunc) error {
	conn := c.client.conn
	var reader xproto.Window
	var prop, dataType xproto.Atom
	chunkIndex := 0
	for {
		event, err := conn.WaitForEvent()
		if err != nil {
			return err
		}
		if event == nil {
			return nil
		}
		switch msg := event.(type) {
		case xproto.SelectionRequestEvent:
			notice := xproto.SelectionNotifyEvent{
				Time: msg.Time, Requestor: msg.Requestor, Selection: msg.Selection, Target: msg.Target,
			}
			dataType = c.utf8
			if transfer.latin1 {
				dataType = xproto.AtomString
			}
			if !transfer.nonText && msg.Target == dataType {
				reader, prop = msg.Requestor, msg.Property
				if err := xproto.ChangeWindowAttributesChecked(conn, reader, xproto.CwEventMask,
					[]uint32{xproto.EventMaskPropertyChange}).Check(); err != nil {
					return err
				}
				header := make([]byte, 4)
				xgb.Put32(header, transfer.hint)
				if err := xproto.ChangePropertyChecked(conn, xproto.PropModeReplace, reader,
					prop, c.incr, 32, 1, header).Check(); err != nil {
					return err
				}
				notice.Property = prop
			}
			if err := xproto.SendEventChecked(conn, false, msg.Requestor, 0, string(notice.Bytes())).Check(); err != nil {
				return err
			}
		case xproto.PropertyNotifyEvent:
			if msg.State != xproto.PropertyDelete || msg.Window != reader || msg.Atom != prop {
				continue
			}
			if transfer.hint > MaxClipboardBytes || chunkIndex > len(transfer.chunks) {
				return nil
			}
			if transfer.stalled {
				cancel()
				return nil
			}
			var chunk []byte
			if chunkIndex < len(transfer.chunks) {
				chunk = transfer.chunks[chunkIndex]
			}
			chunkIndex++
			if err := xproto.ChangePropertyChecked(conn, xproto.PropModeReplace, reader,
				prop, dataType, 8, uint32(len(chunk)), chunk).Check(); err != nil {
				return err
			}
		}
	}
}

func TestX11HeadlessDesktopDenies(t *testing.T) {
	for _, tc := range []struct{ name, display, wayland string }{
		{name: "no display"},
		{name: "remote display", display: "unapproved.invalid:0"},
		{name: "Wayland", display: ":65535", wayland: "wayland-test"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("DISPLAY", tc.display)
			t.Setenv("WAYLAND_DISPLAY", tc.wayland)
			t.Setenv("XDG_SESSION_TYPE", "")
			ctx := t.Context()
			backend := New()
			for _, op := range []struct {
				name string
				run  func() error
			}{
				{"capture consent", func() error { return backend.CheckCaptureSession(ctx) }},
				{"screen capture", func() error { _, err := backend.Capture(ctx, nil); return err }},
				{"active window", func() error { _, err := backend.ActiveWindow(ctx); return err }},
				{"display list", func() error { _, err := backend.Displays(ctx); return err }},
				{"mouse", func() error { return backend.Click(ctx, image.Pt(1, 1), "left", false) }},
				{"keyboard", func() error { return backend.Type(ctx, "synthetic", 0) }},
				{"clipboard read", func() error { _, err := backend.ReadClipboard(ctx); return err }},
				{"clipboard write", func() error { return backend.WriteClipboard(ctx, "synthetic") }},
			} {
				if err := op.run(); !errors.Is(err, ErrUnavailable) {
					t.Errorf("%s returned %v, expected unavailable", op.name, err)
				}
			}
		})
	}
}
