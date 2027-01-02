# Dotway logo

`dotway-logo.png`, the full-colour mark, is the one source for the Portal and for every icon of the App: program, installer, window and tray on Windows, launcher and tray on Linux, App on macOS.

`go run scripts/brand/desktop-icons/main.go` centres it in a square, without stretching it, and writes `dotway-desktop/build/appicon.png`, `windows/icon.ico`, `darwin/icons.icns` and `linux/trayicon.png`. Run it after a change of the logo.

## One colour

Wherever the logo has to be one colour, black or white, the W is a thin outline of one even width all the way round, and only the dot is solid. Use `dotway-logo-outline.svg`, or `dotway-logo-outline.png` where a picture is needed, and colour it to suit. Never fill the W. This is the owner's rule of 2 January 2027.

The macOS menu bar is such a place: macOS uses just the shape of the icon there. The same command draws `dotway-logo-outline.png` and the square `dotway-desktop/build/darwin/trayicon.png` from the SVG. The menu bar picture is 88 pixels, so it halves exactly to the 44 and 22 pixels of a menu bar. Its line is 1.2 points wide there, and a test measures that it is even.

`dotway-logo-white.png`, with the W filled, is the old one-colour artwork. Do not use it for anything new. This replaces what [deploy/spec002](../../deploy/spec002/README.md) says about it.
