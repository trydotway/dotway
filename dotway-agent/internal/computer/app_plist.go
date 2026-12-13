package computer

import (
	"bytes"
	"encoding/binary"
	"encoding/xml"
	"errors"
	"io"
	"os"
	"strconv"
	"strings"
	"unicode/utf16"
)

// readInfoPlist reads the top-level dictionary of an application Info.plist.
// Only string, boolean and integer values are kept; nested containers are
// skipped. XML and binary (bplist00) property lists are bounded and parsed
// without executing or following anything they reference.
func readInfoPlist(path string) (map[string]any, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, errors.New("Info.plist is missing")
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, maxPlistBytes+1))
	if err != nil {
		return nil, errors.New("Info.plist cannot be read")
	}
	if len(data) > maxPlistBytes {
		return nil, errors.New("Info.plist exceeds the size limit")
	}
	if bytes.HasPrefix(data, []byte("bplist")) {
		return parseBinaryPlist(data)
	}
	return parseXMLPlist(data)
}

func parseXMLPlist(data []byte) (map[string]any, error) {
	dec := xml.NewDecoder(bytes.NewReader(data))
	dec.Strict = true
	dec.Entity = map[string]string{}
	var depth int
	for {
		tok, err := dec.Token()
		if err != nil {
			return nil, errors.New("Info.plist is not a valid property list")
		}
		switch t := tok.(type) {
		case xml.Directive:
			if bytes.Contains(t, []byte("ENTITY")) {
				return nil, errors.New("Info.plist declares entities")
			}
		case xml.StartElement:
			depth++
			if depth == 1 && t.Name.Local != "plist" {
				return nil, errors.New("Info.plist root is not plist")
			}
			if depth == 2 {
				if t.Name.Local != "dict" {
					return nil, errors.New("Info.plist top level is not a dictionary")
				}
				return parseXMLDict(dec)
			}
		case xml.EndElement:
			depth--
		}
	}
}

func parseXMLDict(dec *xml.Decoder) (map[string]any, error) {
	out := map[string]any{}
	key := ""
	for {
		tok, err := dec.Token()
		if err != nil {
			return nil, errors.New("Info.plist dictionary is truncated")
		}
		switch t := tok.(type) {
		case xml.EndElement:
			if t.Name.Local == "dict" {
				return out, nil
			}
		case xml.StartElement:
			if len(out) >= maxPlistKeys {
				return nil, errors.New("Info.plist has too many keys")
			}
			name := t.Name.Local
			if name == "key" {
				var s string
				if err := dec.DecodeElement(&s, &t); err != nil || len(s) > maxPlistString {
					return nil, errors.New("Info.plist key is invalid")
				}
				if key != "" {
					return nil, errors.New("Info.plist key has no value")
				}
				key = s
				continue
			}
			if key == "" {
				return nil, errors.New("Info.plist value has no key")
			}
			if _, dup := out[key]; dup {
				return nil, errors.New("Info.plist repeats a key")
			}
			switch name {
			case "string", "integer":
				var s string
				if err := dec.DecodeElement(&s, &t); err != nil || len(s) > maxPlistString {
					return nil, errors.New("Info.plist value is invalid")
				}
				if name == "integer" {
					n, err := strconv.ParseInt(strings.TrimSpace(s), 10, 64)
					if err != nil {
						return nil, errors.New("Info.plist integer is invalid")
					}
					out[key] = n
				} else {
					out[key] = s
				}
			case "true", "false":
				if err := dec.Skip(); err != nil {
					return nil, errors.New("Info.plist boolean is invalid")
				}
				out[key] = name == "true"
			default:
				if err := dec.Skip(); err != nil {
					return nil, errors.New("Info.plist value is invalid")
				}
				out[key] = nil
			}
			key = ""
		}
	}
}

// parseBinaryPlist reads a bplist00 top-level dictionary.
func parseBinaryPlist(data []byte) (map[string]any, error) {
	bad := errors.New("binary Info.plist is malformed")
	if len(data) < 8+32 || string(data[:8]) != "bplist00" {
		return nil, errors.New("binary Info.plist version is not supported")
	}
	trailer := data[len(data)-32:]
	offsetSize, refSize := int(trailer[6]), int(trailer[7])
	numObjects := binary.BigEndian.Uint64(trailer[8:16])
	top := binary.BigEndian.Uint64(trailer[16:24])
	tableOffset := binary.BigEndian.Uint64(trailer[24:32])
	body := uint64(len(data) - 32)
	if offsetSize < 1 || offsetSize > 8 || refSize < 1 || refSize > 8 || numObjects == 0 ||
		numObjects > maxPlistObjects || top >= numObjects || tableOffset >= body ||
		tableOffset+numObjects*uint64(offsetSize) > body {
		return nil, bad
	}
	readUint := func(b []byte) uint64 {
		var v uint64
		for _, c := range b {
			v = v<<8 | uint64(c)
		}
		return v
	}
	offset := func(ref uint64) (uint64, bool) {
		if ref >= numObjects {
			return 0, false
		}
		start := tableOffset + ref*uint64(offsetSize)
		off := readUint(data[start : start+uint64(offsetSize)])
		return off, off >= 8 && off < tableOffset
	}
	// length reads the length that follows a marker whose info nibble is 0xF.
	length := func(pos uint64, info byte) (uint64, uint64, bool) {
		if info != 0xF {
			return uint64(info), pos + 1, true
		}
		if pos+2 > tableOffset || data[pos+1]>>4 != 0x1 {
			return 0, 0, false
		}
		n := uint64(1) << (data[pos+1] & 0xF)
		if n > 8 || pos+2+n > tableOffset {
			return 0, 0, false
		}
		return readUint(data[pos+2 : pos+2+n]), pos + 2 + n, true
	}
	value := func(ref uint64) (any, bool) {
		pos, ok := offset(ref)
		if !ok {
			return nil, false
		}
		marker := data[pos]
		kind, info := marker>>4, marker&0xF
		switch kind {
		case 0x0:
			switch marker {
			case 0x08:
				return false, true
			case 0x09:
				return true, true
			}
			return nil, true
		case 0x1:
			n := uint64(1) << info
			if n > 8 || pos+1+n > tableOffset {
				return nil, false
			}
			return int64(readUint(data[pos+1 : pos+1+n])), true
		case 0x5:
			n, start, ok := length(pos, info)
			if !ok || n > maxPlistString || start+n > tableOffset {
				return nil, false
			}
			return string(data[start : start+n]), true
		case 0x6:
			n, start, ok := length(pos, info)
			if !ok || n > maxPlistString || start+2*n > tableOffset {
				return nil, false
			}
			units := make([]uint16, n)
			for i := range units {
				units[i] = binary.BigEndian.Uint16(data[start+2*uint64(i):])
			}
			return string(utf16.Decode(units)), true
		}
		return nil, true // other object types are not needed for identity
	}
	pos, ok := offset(top)
	if !ok || data[pos]>>4 != 0xD {
		return nil, errors.New("binary Info.plist top level is not a dictionary")
	}
	count, refs, ok := length(pos, data[pos]&0xF)
	if !ok || count > maxPlistKeys || refs+2*count*uint64(refSize) > tableOffset {
		return nil, bad
	}
	out := make(map[string]any, count)
	for i := uint64(0); i < count; i++ {
		kref := readUint(data[refs+i*uint64(refSize) : refs+(i+1)*uint64(refSize)])
		vref := readUint(data[refs+(count+i)*uint64(refSize) : refs+(count+i+1)*uint64(refSize)])
		k, ok := value(kref)
		key, isString := k.(string)
		if !ok || !isString {
			return nil, bad
		}
		v, ok := value(vref)
		if !ok {
			return nil, bad
		}
		if _, dup := out[key]; dup {
			return nil, bad
		}
		out[key] = v
	}
	return out, nil
}
