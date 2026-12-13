package document

import (
	"bytes"
	"errors"
	"fmt"
	"math"

	pdflib "github.com/ledongthuc/pdf"
)

// plainEncoder passes raw bytes through, like the library's unexported
// default used when a font has no known encoding.
type plainEncoder struct{}

func (plainEncoder) Decode(raw string) string { return raw }

// baselineTolerance is how far (in user-space units) two baselines may differ
// and still count as the same line.
const baselineTolerance = 1.0

// pageText extracts a page's text in content-stream order. It decodes and
// joins text exactly like pdflib.Page.GetPlainText, and additionally starts a
// new line when the next shown text sits on a different baseline: GetPlainText
// only breaks lines on T*, so text placed with Td/TD/Tm (what most generators
// emit) ran together, e.g. a heading and its body. The ' and " operators also
// move to the next line; GetPlainText rejected " as a malformed operator.
func pageText(p pdflib.Page, fonts map[string]*pdflib.Font) (result string, err error) {
	defer func() {
		if r := recover(); r != nil {
			result = ""
			err = errors.New(fmt.Sprint(r))
		}
	}()
	var enc pdflib.TextEncoding = plainEncoder{}
	var out bytes.Buffer
	lineY, scaleY := 0.0, 1.0 // current text line origin (user space) and Tm vertical scale
	lastY, shown := 0.0, false
	write := func(s string) {
		for _, ch := range s {
			out.WriteRune(ch)
		}
	}
	newLine := func() {
		if out.Len() > 0 && !bytes.HasSuffix(out.Bytes(), []byte("\n")) {
			out.WriteByte('\n')
		}
	}
	show := func(raw string) {
		if shown && math.Abs(lineY-lastY) > baselineTolerance {
			newLine()
		}
		lastY, shown = lineY, true
		write(enc.Decode(raw))
	}
	pdflib.Interpret(p.V.Key("Contents"), func(stk *pdflib.Stack, op string) {
		n := stk.Len()
		args := make([]pdflib.Value, n)
		for i := n - 1; i >= 0; i-- {
			args[i] = stk.Pop()
		}
		switch op {
		case "BT": // the text matrix restarts at the identity
			lineY, scaleY = 0, 1
		case "Tm":
			if len(args) == 6 {
				scaleY = args[3].Float64()
				if scaleY == 0 {
					scaleY = 1
				}
				lineY = args[5].Float64()
			}
		case "Td", "TD":
			if len(args) == 2 {
				lineY += args[1].Float64() * scaleY
			}
		case "T*": // move to start of next line (same output as GetPlainText)
			write("\n")
			lastY = lineY
		case "Tf":
			if len(args) != 2 {
				panic("bad TL")
			}
			if font, ok := fonts[args[0].Name()]; ok {
				enc = font.Encoder()
			} else {
				enc = plainEncoder{}
			}
		case "'": // move to next line and show text
			if len(args) != 1 {
				panic("bad ' operator")
			}
			newLine()
			lastY, shown = lineY, true
			write(enc.Decode(args[0].RawString()))
		case "\"": // set spacing, move to next line and show text
			if len(args) != 3 {
				panic("bad \" operator")
			}
			newLine()
			lastY, shown = lineY, true
			write(enc.Decode(args[2].RawString()))
		case "Tj":
			if len(args) != 1 {
				panic("bad Tj operator")
			}
			show(args[0].RawString())
		case "TJ":
			if len(args) != 1 {
				panic("bad TJ operator")
			}
			v := args[0]
			for i := 0; i < v.Len(); i++ {
				if x := v.Index(i); x.Kind() == pdflib.String {
					show(x.RawString())
				}
			}
		}
	})
	return out.String(), nil
}
