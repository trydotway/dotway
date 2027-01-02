//go:build linux && !android && cgo && pipewire

package computer

import (
	"encoding/binary"
	"errors"
	"fmt"
	"math"
	"net"
	"os"
	"path/filepath"
	"time"

	"golang.org/x/sys/unix"
)

// wlConn speaks the small part of the Wayland wire protocol that the Dotway
// badge needs. It never binds a keyboard, clipboard, capture or input
// injection interface, so it cannot read or send anything of the user.
type wlConn struct {
	sock   *net.UnixConn
	last   uint32 // object IDs are never reused: a badge lives for minutes
	out    []byte
	events chan wlEvent
	stop   chan struct{}
	err    error
}

type wlEvent struct {
	object uint32
	opcode uint16
	body   []byte
}

const wlMaxMessage = 1 << 16

func dialWayland() (*wlConn, error) {
	name := os.Getenv("WAYLAND_DISPLAY")
	if name == "" {
		name = "wayland-0"
	}
	if !filepath.IsAbs(name) {
		dir := os.Getenv("XDG_RUNTIME_DIR")
		if !filepath.IsAbs(dir) {
			return nil, fmt.Errorf("%w: no Wayland runtime directory", ErrUnavailable)
		}
		name = filepath.Join(dir, name)
	}
	sock, err := net.DialUnix("unix", nil, &net.UnixAddr{Name: name, Net: "unix"})
	if err != nil {
		return nil, fmt.Errorf("%w: the Wayland compositor is unreachable", ErrUnavailable)
	}
	c := &wlConn{sock: sock, last: 1, events: make(chan wlEvent, 64), stop: make(chan struct{})}
	go c.read()
	return c, nil
}

func (c *wlConn) read() {
	defer close(c.events)
	buf := make([]byte, 0, 4096)
	chunk := make([]byte, 4096)
	for {
		n, err := c.sock.Read(chunk)
		if n == 0 || err != nil {
			return
		}
		buf = append(buf, chunk[:n]...)
		for len(buf) >= 8 {
			word := binary.NativeEndian.Uint32(buf[4:])
			size := int(word >> 16)
			if size < 8 || size%4 != 0 {
				return
			}
			if len(buf) < size {
				break
			}
			event := wlEvent{object: binary.NativeEndian.Uint32(buf), opcode: uint16(word), body: append([]byte(nil), buf[8:size]...)}
			buf = buf[size:]
			select {
			case c.events <- event:
			case <-c.stop:
				return
			}
		}
	}
}

func (c *wlConn) id() uint32 {
	c.last++
	return c.last
}

type wlFixed float64

func wlMessage(object uint32, opcode uint16, args ...any) ([]byte, error) {
	b := make([]byte, 8, 64)
	for _, arg := range args {
		switch v := arg.(type) {
		case uint32:
			b = binary.NativeEndian.AppendUint32(b, v)
		case int:
			b = binary.NativeEndian.AppendUint32(b, uint32(int32(v)))
		case wlFixed:
			b = binary.NativeEndian.AppendUint32(b, uint32(int32(math.Round(float64(v)*256))))
		case string:
			b = binary.NativeEndian.AppendUint32(b, uint32(len(v)+1))
			b = append(b, v...)
			b = append(b, make([]byte, 4-len(v)%4)...)
		default:
			return nil, fmt.Errorf("unsupported Wayland argument %T", arg)
		}
	}
	if len(b) >= wlMaxMessage {
		return nil, errors.New("Wayland message is too long")
	}
	binary.NativeEndian.PutUint32(b, object)
	binary.NativeEndian.PutUint32(b[4:], uint32(len(b))<<16|uint32(opcode))
	return b, nil
}

// send queues a request. flush sends the queue; the first error is kept.
func (c *wlConn) send(object uint32, opcode uint16, args ...any) {
	if c.err != nil {
		return
	}
	b, err := wlMessage(object, opcode, args...)
	if err != nil {
		c.err = err
		return
	}
	c.out = append(c.out, b...)
}

func (c *wlConn) sendFD(fd int, object uint32, opcode uint16, args ...any) {
	c.send(object, opcode, args...)
	c.write(unix.UnixRights(fd))
}

func (c *wlConn) flush() error {
	c.write(nil)
	return c.err
}

func (c *wlConn) write(rights []byte) {
	if c.err != nil || len(c.out) == 0 {
		return
	}
	if err := c.sock.SetWriteDeadline(time.Now().Add(2 * time.Second)); err != nil {
		c.err = err
		return
	}
	n, _, err := c.sock.WriteMsgUnix(c.out, rights, nil)
	if err == nil && n < len(c.out) {
		_, err = c.sock.Write(c.out[n:])
	}
	c.out = c.out[:0]
	c.err = err
}

func (c *wlConn) close() {
	close(c.stop)
	_ = c.sock.Close()
}

// wlArgs decodes one event. A short or broken event sets bad and gives zeros.
type wlArgs struct {
	b   []byte
	bad bool
}

func (a *wlArgs) uint() uint32 {
	if len(a.b) < 4 {
		a.bad = true
		return 0
	}
	v := binary.NativeEndian.Uint32(a.b)
	a.b = a.b[4:]
	return v
}

func (a *wlArgs) int() int       { return int(int32(a.uint())) }
func (a *wlArgs) fixed() float64 { return float64(int32(a.uint())) / 256 }

func (a *wlArgs) array() []byte {
	n := int(a.uint())
	padded := (n + 3) &^ 3
	if a.bad || n < 0 || padded > len(a.b) {
		a.bad = true
		return nil
	}
	v := a.b[:n]
	a.b = a.b[padded:]
	return v
}

func (a *wlArgs) string() string {
	v := a.array()
	if len(v) == 0 {
		return ""
	}
	return string(v[:len(v)-1])
}

// wlBuffer is one shared memory picture. busy is true while the compositor
// may read it.
type wlBuffer struct {
	id            uint32
	width, height int
	pix           []byte
	busy          bool
}

func (c *wlConn) buffer(shm uint32, width, height int) (*wlBuffer, error) {
	size := width * height * 4
	if width <= 0 || height <= 0 || size > 64<<20 {
		return nil, fmt.Errorf("%w: badge picture size", ErrUnavailable)
	}
	fd, err := unix.MemfdCreate("dotway-badge", unix.MFD_CLOEXEC|unix.MFD_ALLOW_SEALING)
	if err != nil {
		return nil, err
	}
	defer unix.Close(fd)
	if err := unix.Ftruncate(fd, int64(size)); err != nil {
		return nil, err
	}
	// The compositor may not be hurt by a file that shrinks under it.
	_, _ = unix.FcntlInt(uintptr(fd), unix.F_ADD_SEALS, unix.F_SEAL_SHRINK|unix.F_SEAL_GROW|unix.F_SEAL_SEAL)
	pix, err := unix.Mmap(fd, 0, size, unix.PROT_READ|unix.PROT_WRITE, unix.MAP_SHARED)
	if err != nil {
		return nil, err
	}
	pool, buffer := c.id(), c.id()
	c.sendFD(fd, shm, 0, pool, size)                              // wl_shm.create_pool
	c.send(pool, 0, buffer, 0, width, height, width*4, uint32(0)) // create_buffer, ARGB8888
	c.send(pool, 1)                                               // wl_shm_pool.destroy
	return &wlBuffer{id: buffer, width: width, height: height, pix: pix}, nil
}

func (c *wlConn) release(b *wlBuffer) {
	c.send(b.id, 0) // wl_buffer.destroy
	_ = unix.Munmap(b.pix)
	b.pix = nil
}
