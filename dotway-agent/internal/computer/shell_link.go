package computer

import (
	"bytes"
	"encoding/binary"
	"errors"
	"unicode/utf16"
)

// shellLinkTarget is what a Windows .lnk file says it starts (MS-SHLLINK).
// Path is the local target from LinkInfo; EnvPath is the unexpanded
// EnvironmentVariableDataBlock target used when LinkInfo is absent.
type shellLinkTarget struct {
	Path      string
	EnvPath   string
	Arguments string
}

const (
	maxShellLinkBytes = 1 << 20

	linkHasTargetIDList = 1 << 0
	linkHasLinkInfo     = 1 << 1
	linkHasName         = 1 << 2
	linkHasRelativePath = 1 << 3
	linkHasWorkingDir   = 1 << 4
	linkHasArguments    = 1 << 5
	linkHasIconLocation = 1 << 6
	linkIsUnicode       = 1 << 7
	linkForceNoLinkInfo = 1 << 8

	linkInfoVolumeIDAndLocalBasePath = 1 << 0
	envVariableBlockSignature        = 0xA0000001
)

var errShellLink = errors.New("not a readable shell link")

// parseShellLink reads the target of a shell link without COM, so the result
// can be resolved and identity-checked before anything is launched.
func parseShellLink(data []byte) (shellLinkTarget, error) {
	var out shellLinkTarget
	if len(data) < 0x4C || len(data) > maxShellLinkBytes || binary.LittleEndian.Uint32(data) != 0x4C {
		return out, errShellLink
	}
	flags := binary.LittleEndian.Uint32(data[0x14:])
	pos := 0x4C
	if flags&linkHasTargetIDList != 0 {
		if pos+2 > len(data) {
			return out, errShellLink
		}
		pos += 2 + int(binary.LittleEndian.Uint16(data[pos:]))
	}
	if flags&linkHasLinkInfo != 0 && flags&linkForceNoLinkInfo == 0 {
		if pos+0x1C > len(data) {
			return out, errShellLink
		}
		size := int(binary.LittleEndian.Uint32(data[pos:]))
		if size < 0x1C || pos+size > len(data) {
			return out, errShellLink
		}
		info := data[pos : pos+size]
		header := int(binary.LittleEndian.Uint32(info[4:]))
		// Offsets are relative to LinkInfo and must point past its header.
		field := func(at int) int {
			off := int(binary.LittleEndian.Uint32(info[at:]))
			if off < header {
				return -1
			}
			return off
		}
		if binary.LittleEndian.Uint32(info[8:])&linkInfoVolumeIDAndLocalBasePath != 0 {
			base := ansiZ(info, field(16))
			suffix := ansiZ(info, field(24))
			if header >= 0x24 && len(info) >= 0x24 {
				if u := utf16Z(info, field(28)); u != "" {
					base = u
				}
				if u := utf16Z(info, field(32)); u != "" {
					suffix = u
				}
			}
			out.Path = base + suffix
		}
		pos += size
	}
	unicode := flags&linkIsUnicode != 0
	for _, bit := range []uint32{linkHasName, linkHasRelativePath, linkHasWorkingDir, linkHasArguments, linkHasIconLocation} {
		if flags&bit == 0 {
			continue
		}
		if pos+2 > len(data) {
			return out, errShellLink
		}
		count := int(binary.LittleEndian.Uint16(data[pos:]))
		pos += 2
		width := 1
		if unicode {
			width = 2
		}
		if pos+count*width > len(data) {
			return out, errShellLink
		}
		raw := data[pos : pos+count*width]
		pos += count * width
		if bit == linkHasArguments {
			out.Arguments = decodeLinkString(raw, unicode)
		}
	}
	// ExtraData: a sequence of size-prefixed blocks ending with a size < 4.
	for pos+8 <= len(data) {
		size := int(binary.LittleEndian.Uint32(data[pos:]))
		if size < 4 || pos+size > len(data) {
			break
		}
		if size >= 8+260+520 && binary.LittleEndian.Uint32(data[pos+4:]) == envVariableBlockSignature {
			block := data[pos+8 : pos+size]
			if u := utf16Z(block[260:260+520], 0); u != "" {
				out.EnvPath = u
			} else {
				out.EnvPath = ansiZ(block[:260], 0)
			}
		}
		pos += size
	}
	if out.Path == "" && out.EnvPath == "" {
		return out, errShellLink
	}
	return out, nil
}

func ansiZ(b []byte, off int) string {
	if off < 0 || off >= len(b) {
		return ""
	}
	end := bytes.IndexByte(b[off:], 0)
	if end < 0 {
		return ""
	}
	return string(b[off : off+end])
}

func utf16Z(b []byte, off int) string {
	if off < 0 || off >= len(b) {
		return ""
	}
	var units []uint16
	for i := off; i+1 < len(b); i += 2 {
		u := binary.LittleEndian.Uint16(b[i:])
		if u == 0 {
			return string(utf16.Decode(units))
		}
		units = append(units, u)
	}
	return ""
}

func decodeLinkString(raw []byte, unicode bool) string {
	if !unicode {
		return string(raw)
	}
	units := make([]uint16, len(raw)/2)
	for i := range units {
		units[i] = binary.LittleEndian.Uint16(raw[2*i:])
	}
	return string(utf16.Decode(units))
}
