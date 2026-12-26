package desktop

// ImageFormat identifies the bytes returned by Capture.
type ImageFormat string

const (
	FormatRGBA8 ImageFormat = "raw_rgba8"
	FormatPNG   ImageFormat = "png"
	FormatJPEG  ImageFormat = "jpeg"
)

// Output describes optional capture output processing. Zero values request
// native dimensions, raw RGBA8 pixels, and the runtime JPEG default quality
// when JPEG is explicitly selected.
type Output struct {
	Format    ImageFormat
	MaxWidth  int
	MaxHeight int
	Quality   int
}

// Image is one immutable capture payload owned by the caller.
type Image struct {
	Format ImageFormat
	Width  int
	Height int
	Stride int
	Bytes  []byte
}
