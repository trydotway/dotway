package main

import _ "embed"

// trayIcon holds a picture for each size, so Windows scales none.
//
//go:embed build/windows/icon.ico
var trayIcon []byte
