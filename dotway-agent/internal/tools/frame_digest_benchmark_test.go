package tools

import (
	"crypto/hmac"
	"crypto/sha256"
	"hash/maphash"
	"image"
	"testing"
)

// T009-142: cost of the frame fingerprint against a fast non-cryptographic
// digest and an HMAC, at the sizes sent to the model and captured natively.
func BenchmarkSpec009FrameDigest(b *testing.B) {
	seed, key := maphash.MakeSeed(), make([]byte, 32)
	for _, size := range []struct {
		name string
		w, h int
	}{{"1280x720", 1280, 720}, {"2560x1440", 2560, 1440}} {
		im := image.NewRGBA(image.Rect(0, 0, size.w, size.h))
		for i := range im.Pix {
			im.Pix[i] = byte(i * 31 >> 3)
		}
		for _, alg := range []struct {
			name string
			run  func()
		}{
			{"fingerprint_sha256", func() { fingerprintDesktopImage(im) }},
			{"hmac_sha256", func() { h := hmac.New(sha256.New, key); h.Write(im.Pix); h.Sum(nil) }},
			{"maphash", func() { maphash.Bytes(seed, im.Pix) }},
		} {
			b.Run(size.name+"/"+alg.name, func(b *testing.B) {
				b.SetBytes(int64(len(im.Pix)))
				for b.Loop() {
					alg.run()
				}
			})
		}
	}
}
