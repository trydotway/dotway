// qa-chessboard is a chess board for two people at one computer, in a plain
// Windows window. It is a test program for task sessions (Spec 014,
// AC-014-08), not a part of Dotway: it knows nothing of the Agent, never moves
// by itself and takes a move only from two clicks. A pawn becomes a queen.
package main

import (
	"fmt"
	"os"
	"runtime"
	"slices"
	"strings"
	"syscall"
	"unsafe"

	"dotway.dev/agent/internal/chess"
)

const (
	cell   = 84
	edge   = 24
	side   = 330
	width  = edge + 8*cell + edge + side
	height = edge + 8*cell + edge
	title  = "Cờ vua hai người"

	newGameButton = 100
)

var (
	user32 = syscall.NewLazyDLL("user32.dll")
	gdi32  = syscall.NewLazyDLL("gdi32.dll")
	kernel = syscall.NewLazyDLL("kernel32.dll")

	game   *chess.Game
	picked = -1
	last   [2]int
	moves  []string

	glyphs, words, small uintptr
)

type (
	point struct{ X, Y int32 }
	rect  struct{ Left, Top, Right, Bottom int32 }
	paint struct {
		HDC      uintptr
		Erase    int32
		Paint    rect
		Restore  int32
		Update   int32
		Reserved [32]byte
	}
	message struct {
		HWND           uintptr
		Message        uint32
		WParam, LParam uintptr
		Time           uint32
		Point          point
		Private        uint32
	}
	windowClass struct {
		Size, Style                        uint32
		WndProc                            uintptr
		ClassExtra, WindowExtra            int32
		Instance, Icon, Cursor, Background uintptr
		MenuName, ClassName                *uint16
		SmallIcon                          uintptr
	}
)

func call(dll *syscall.LazyDLL, name string, args ...uintptr) uintptr {
	r, _, _ := dll.NewProc(name).Call(args...)
	return r
}

func utf16(s string) *uint16 {
	p, _ := syscall.UTF16PtrFromString(s)
	return p
}

func color(r, g, b uint32) uintptr { return uintptr(r | g<<8 | b<<16) }

func font(size int, bold bool, name string) uintptr {
	weight := uintptr(400)
	if bold {
		weight = 700
	}
	// ANTIALIASED_QUALITY: no coloured edges around the pieces.
	return call(gdi32, "CreateFontW", uintptr(-size), 0, 0, 0, weight, 0, 0, 0, 1, 0, 0, 4, 0, uintptr(unsafe.Pointer(utf16(name))))
}

func fill(dc uintptr, r rect, c uintptr) {
	brush := call(gdi32, "CreateSolidBrush", c)
	call(user32, "FillRect", dc, uintptr(unsafe.Pointer(&r)), brush)
	call(gdi32, "DeleteObject", brush)
}

func text(dc, face uintptr, r rect, s string, c, flags uintptr) {
	old := call(gdi32, "SelectObject", dc, face)
	call(gdi32, "SetTextColor", dc, c)
	call(user32, "DrawTextW", dc, uintptr(unsafe.Pointer(utf16(s))), ^uintptr(0), uintptr(unsafe.Pointer(&r)), flags)
	call(gdi32, "SelectObject", dc, old)
}

func start() {
	game, picked, last, moves = chess.NewGame(chess.Start()), -1, [2]int{-1, -1}, nil
}

// Squares count from a1 along the rank. White sits at the bottom.
func squareRect(s int) rect {
	x, y := int32(edge+s%8*cell), int32(edge+(7-s/8)*cell)
	return rect{x, y, x + cell, y + cell}
}

func status() string {
	if result, reason := game.Result(); result != "" {
		return "Hết ván " + result + " (" + reason + ")"
	}
	s := "Lượt Trắng"
	if game.Turn == chess.Black {
		s = "Lượt Đen"
	}
	if game.InCheck() {
		s += ", chiếu"
	}
	return s
}

func moveList() string {
	var b strings.Builder
	first := max(0, (len(moves)-60+1)/2*2)
	for i := first; i < len(moves); i++ {
		if i%2 == 0 {
			fmt.Fprintf(&b, "%d. ", i/2+1)
		}
		b.WriteString(moves[i] + " ")
	}
	return b.String()
}

func draw(dc uintptr) {
	fill(dc, rect{0, 0, width, height}, color(0xF5, 0xF1, 0xEB))
	frame := squareRect(56)
	fill(dc, rect{frame.Left - 6, frame.Top - 6, frame.Left + 8*cell + 6, frame.Top + 8*cell + 6}, color(0x5D, 0x43, 0x37))
	call(gdi32, "SetBkMode", dc, 1)
	for s := range 64 {
		r := squareRect(s)
		ground := color(0xF0, 0xD9, 0xB5)
		if (s/8+s%8)%2 == 0 {
			ground = color(0xB5, 0x88, 0x63)
		}
		if s == last[0] || s == last[1] {
			ground = color(0xDF, 0xCF, 0x6D)
		}
		if s == picked {
			ground = color(0x86, 0xA6, 0x66)
		}
		fill(dc, r, ground)
		piece := game.Board[s]
		if piece == 0 {
			continue
		}
		// The solid shapes for both sides, White filled with white.
		shape := map[byte]string{'k': "♚", 'q': "♛", 'r': "♜", 'b': "♝", 'n': "♞", 'p': "♟"}[piece|0x20]
		inside, line := color(0x1A, 0x1A, 0x1A), color(0x1A, 0x1A, 0x1A)
		if chess.SideOf(piece) == chess.White {
			inside = color(0xFF, 0xFF, 0xFF)
		}
		pen, brush := call(gdi32, "CreatePen", 0, 2, line), call(gdi32, "CreateSolidBrush", inside)
		oldPen, oldBrush := call(gdi32, "SelectObject", dc, pen), call(gdi32, "SelectObject", dc, brush)
		call(gdi32, "BeginPath", dc)
		text(dc, glyphs, r, shape, 0, 0x1|0x4|0x20|0x800) // centre, middle, one line, no prefix
		call(gdi32, "EndPath", dc)
		call(gdi32, "StrokeAndFillPath", dc)
		call(gdi32, "SelectObject", dc, oldPen)
		call(gdi32, "SelectObject", dc, oldBrush)
		call(gdi32, "DeleteObject", pen)
		call(gdi32, "DeleteObject", brush)
	}
	ink, x := color(0x22, 0x22, 0x22), int32(edge+8*cell+28)
	text(dc, words, rect{x, edge, width - 10, edge + 36}, title, ink, 0x800)
	text(dc, words, rect{x, edge + 40, width - 10, edge + 110}, status(), ink, 0x10|0x800) // wraps
	text(dc, small, rect{x, edge + 170, width - 16, height - edge}, moveList(), ink, 0x10|0x800)
}

func click(hwnd uintptr, x, y int) {
	if x < edge || y < edge || x >= edge+8*cell || y >= edge+8*cell {
		return
	}
	s := (7-(y-edge)/cell)*8 + (x-edge)/cell
	if result, _ := game.Result(); result != "" {
		return
	}
	if piece := game.Board[s]; piece != 0 && chess.SideOf(piece) == game.Turn {
		picked = s
	} else if picked >= 0 {
		legal := game.Legal()
		i := slices.IndexFunc(legal, func(m chess.Move) bool {
			return int(m.From) == picked && int(m.To) == s && (m.Promote == 0 || m.Promote == 'q')
		})
		if i >= 0 {
			if san, err := game.Play(legal[i]); err == nil {
				moves, last = append(moves, san), [2]int{picked, s}
			}
		}
		picked = -1
	}
	call(user32, "InvalidateRect", hwnd, 0, 0)
}

func handle(hwnd uintptr, msg uint32, w, l uintptr) uintptr {
	switch msg {
	case 0x0002: // WM_DESTROY
		call(user32, "PostQuitMessage", 0)
		return 0
	case 0x0014: // WM_ERASEBKGND
		return 1
	case 0x000F: // WM_PAINT
		var p paint
		dc := call(user32, "BeginPaint", hwnd, uintptr(unsafe.Pointer(&p)))
		memory := call(gdi32, "CreateCompatibleDC", dc)
		bitmap := call(gdi32, "CreateCompatibleBitmap", dc, width, height)
		old := call(gdi32, "SelectObject", memory, bitmap)
		draw(memory)
		call(gdi32, "BitBlt", dc, 0, 0, width, height, memory, 0, 0, 0x00CC0020)
		call(gdi32, "SelectObject", memory, old)
		call(gdi32, "DeleteObject", bitmap)
		call(gdi32, "DeleteDC", memory)
		call(user32, "EndPaint", hwnd, uintptr(unsafe.Pointer(&p)))
		return 0
	case 0x0201: // WM_LBUTTONDOWN
		click(hwnd, int(int16(l)), int(int16(l>>16)))
		return 0
	case 0x0111: // WM_COMMAND
		if w&0xFFFF == newGameButton {
			start()
			call(user32, "InvalidateRect", hwnd, 0, 0)
		}
		return 0
	case 0x02E0: // WM_DPICHANGED: keep the size in pixels on every display
		return 0
	}
	return call(user32, "DefWindowProcW", hwnd, uintptr(msg), w, l)
}

func main() {
	runtime.LockOSThread()
	call(user32, "SetProcessDpiAwarenessContext", ^uintptr(3)) // per monitor, V2
	start()
	glyphs, words, small = font(66, false, "Segoe UI Symbol"), font(24, true, "Segoe UI"), font(18, false, "Segoe UI")
	instance := call(kernel, "GetModuleHandleW", 0)
	class := windowClass{WndProc: syscall.NewCallback(handle), Instance: instance, Cursor: call(user32, "LoadCursorW", 0, 32512), ClassName: utf16("DotwayQAChessBoard")}
	class.Size = uint32(unsafe.Sizeof(class))
	if call(user32, "RegisterClassExW", uintptr(unsafe.Pointer(&class))) == 0 {
		os.Exit(1)
	}
	const style = 0x00CF0000&^0x00050000 | 0x02000000 // overlapped, neither sizable nor maximizable; clip children
	outer := rect{0, 0, width, height}
	call(user32, "AdjustWindowRectEx", uintptr(unsafe.Pointer(&outer)), style, 0, 0)
	hwnd := call(user32, "CreateWindowExW", 0, uintptr(unsafe.Pointer(class.ClassName)), uintptr(unsafe.Pointer(utf16(title))), style,
		60, 60, uintptr(outer.Right-outer.Left), uintptr(outer.Bottom-outer.Top), 0, 0, instance, 0)
	if hwnd == 0 {
		os.Exit(1)
	}
	button := call(user32, "CreateWindowExW", 0, uintptr(unsafe.Pointer(utf16("BUTTON"))), uintptr(unsafe.Pointer(utf16("Ván mới"))), 0x50010000,
		edge+8*cell+28, edge+116, 110, 36, hwnd, newGameButton, instance, 0)
	call(user32, "SendMessageW", button, 0x0030, small, 1)
	call(user32, "ShowWindow", hwnd, 4) // SW_SHOWNOACTIVATE: the person keeps the front
	var m message
	for int32(call(user32, "GetMessageW", uintptr(unsafe.Pointer(&m)), 0, 0, 0)) > 0 {
		call(user32, "TranslateMessage", uintptr(unsafe.Pointer(&m)))
		call(user32, "DispatchMessageW", uintptr(unsafe.Pointer(&m)))
	}
}
