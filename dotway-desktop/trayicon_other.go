//go:build !windows && !linux

package main

import _ "embed"

// trayIcon is one colour on purpose: macOS takes only the shape of an icon in
// its menu bar and draws it dark or light to suit the bar. It is square, because
// the bar would squeeze a wide picture into a square.
//
//go:embed build/darwin/trayicon.png
var trayIcon []byte
