// Seal a macOS App bundle with an ad-hoc signature, like "codesign --sign -".
//
// An ad-hoc signature names nobody. It is no Developer ID signature, it is not
// notarized and it does not pass Gatekeeper. It only binds the program, the
// Info.plist and the resources of a bundle together. macOS needs that to see
// "Dotway Agent" with its icon instead of a nameless program, which is what the
// signature of the Go linker gives. Release signing replaces it.
package main

import (
	"bytes"
	"crypto/sha1"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"flag"
	"fmt"
	"html"
	"io/fs"
	"log"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
)

func main() {
	app := flag.String("app", "", "App bundle to seal, helpers first")
	flag.Parse()
	hash, err := sealBundle(*app)
	if err != nil {
		log.Fatal(err)
	}
	fmt.Printf("sealed %s ad-hoc cdhash=%s\n", filepath.Base(*app), hex.EncodeToString(hash))
}

// sealBundle returns the cdhash, the identity of ad-hoc signed code.
func sealBundle(bundle string) ([]byte, error) {
	contents := filepath.Join(bundle, "Contents")
	info, err := os.ReadFile(filepath.Join(contents, "Info.plist"))
	if err != nil {
		return nil, err
	}
	identifier, err := plistString(info, "CFBundleIdentifier")
	if err != nil {
		return nil, err
	}
	program, err := plistString(info, "CFBundleExecutable")
	if err != nil {
		return nil, err
	}
	resources, err := sealResources(contents, program)
	if err != nil {
		return nil, err
	}
	seal := filepath.Join(contents, "_CodeSignature")
	if err = os.MkdirAll(seal, 0o755); err != nil {
		return nil, err
	}
	if err = os.WriteFile(filepath.Join(seal, "CodeResources"), resources, 0o644); err != nil {
		return nil, err
	}
	return signProgram(filepath.Join(contents, "MacOS", program), identifier, info, resources)
}

func plistString(plist []byte, key string) (string, error) {
	match := regexp.MustCompile(`<key>` + key + `</key>\s*<string>([^<]+)</string>`).FindSubmatch(plist)
	if match == nil {
		return "", fmt.Errorf("Info.plist has no %s", key)
	}
	return html.UnescapeString(string(match[1])), nil
}

// These are the resource rules that codesign writes for an App.
const resourceRules = `	<key>rules</key>
	<dict>
		<key>^Resources/</key>
		<true/>
		<key>^Resources/.*\.lproj/</key>
		<dict>
			<key>optional</key>
			<true/>
			<key>weight</key>
			<real>1000</real>
		</dict>
		<key>^Resources/.*\.lproj/locversion.plist$</key>
		<dict>
			<key>omit</key>
			<true/>
			<key>weight</key>
			<real>1100</real>
		</dict>
		<key>^Resources/Base\.lproj/</key>
		<dict>
			<key>weight</key>
			<real>1010</real>
		</dict>
		<key>^version.plist$</key>
		<true/>
	</dict>
	<key>rules2</key>
	<dict>
		<key>.*\.dSYM($|/)</key>
		<dict>
			<key>weight</key>
			<real>11</real>
		</dict>
		<key>^(.*/)?\.DS_Store$</key>
		<dict>
			<key>omit</key>
			<true/>
			<key>weight</key>
			<real>2000</real>
		</dict>
		<key>^(Frameworks|SharedFrameworks|PlugIns|Plug-ins|XPCServices|Helpers|MacOS|Library/(Automator|Spotlight|LoginItems))/</key>
		<dict>
			<key>nested</key>
			<true/>
			<key>weight</key>
			<real>10</real>
		</dict>
		<key>^.*</key>
		<true/>
		<key>^Info\.plist$</key>
		<dict>
			<key>omit</key>
			<true/>
			<key>weight</key>
			<real>20</real>
		</dict>
		<key>^PkgInfo$</key>
		<dict>
			<key>omit</key>
			<true/>
			<key>weight</key>
			<real>20</real>
		</dict>
		<key>^Resources/</key>
		<dict>
			<key>weight</key>
			<real>20</real>
		</dict>
		<key>^Resources/.*\.lproj/</key>
		<dict>
			<key>optional</key>
			<true/>
			<key>weight</key>
			<real>1000</real>
		</dict>
		<key>^Resources/.*\.lproj/locversion.plist$</key>
		<dict>
			<key>omit</key>
			<true/>
			<key>weight</key>
			<real>1100</real>
		</dict>
		<key>^Resources/Base\.lproj/</key>
		<dict>
			<key>weight</key>
			<real>1010</real>
		</dict>
		<key>^[^/]+$</key>
		<dict>
			<key>nested</key>
			<true/>
			<key>weight</key>
			<real>10</real>
		</dict>
		<key>^embedded\.provisionprofile$</key>
		<dict>
			<key>weight</key>
			<real>20</real>
		</dict>
		<key>^version\.plist$</key>
		<dict>
			<key>weight</key>
			<real>20</real>
		</dict>
	</dict>
`

// sealResources lists every file of the bundle except its own program and
// Info.plist, which the signature of the program covers. Helpers are sealed
// first and listed by their identity. Anything unexpected is an error: a file
// outside the seal would make the whole bundle invalid.
func sealResources(contents, program string) ([]byte, error) {
	var old, current strings.Builder
	err := filepath.WalkDir(contents, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		relative, err := filepath.Rel(contents, path)
		if err != nil {
			return err
		}
		name := filepath.ToSlash(relative)
		switch {
		case name == "_CodeSignature":
			return fs.SkipDir
		case entry.IsDir() && filepath.Dir(relative) == "Helpers" && filepath.Ext(name) == ".app":
			hash, err := sealBundle(path)
			if err != nil {
				return fmt.Errorf("%s: %w", name, err)
			}
			fmt.Fprintf(&current, "\t\t<key>%s</key>\n\t\t<dict>\n\t\t\t<key>cdhash</key>\n\t\t\t<data>%s</data>\n\t\t\t<key>requirement</key>\n\t\t\t<string>cdhash H\"%s\"</string>\n\t\t</dict>\n",
				html.EscapeString(name), base64.StdEncoding.EncodeToString(hash), hex.EncodeToString(hash))
			return fs.SkipDir
		case name == "." || entry.IsDir() && slices.Contains([]string{"MacOS", "Resources", "Helpers"}, name):
			return nil
		case name == "Info.plist" || name == "MacOS/"+program:
			return nil
		case !entry.Type().IsRegular() || filepath.Dir(relative) != "Resources":
			return fmt.Errorf("unexpected bundle entry %q", name)
		}
		raw, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		first, second := sha1.Sum(raw), sha256.Sum256(raw)
		fmt.Fprintf(&old, "\t\t<key>%s</key>\n\t\t<data>%s</data>\n", html.EscapeString(name), base64.StdEncoding.EncodeToString(first[:]))
		fmt.Fprintf(&current, "\t\t<key>%s</key>\n\t\t<dict>\n\t\t\t<key>hash2</key>\n\t\t\t<data>%s</data>\n\t\t</dict>\n", html.EscapeString(name), base64.StdEncoding.EncodeToString(second[:]))
		return nil
	})
	if err != nil {
		return nil, err
	}
	return []byte(`<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
	<key>files</key>
	<dict>
` + old.String() + `	</dict>
	<key>files2</key>
	<dict>
` + current.String() + `	</dict>
` + resourceRules + `</dict>
</plist>
`), nil
}

const (
	machMagic64   = 0xfeedfacf
	segment64     = 0x19
	codeSignature = 0x1d
	machHeader    = 32

	superBlobMagic     = 0xfade0cc0
	codeDirectoryMagic = 0xfade0c02
	requirementsMagic  = 0xfade0c01
	cmsMagic           = 0xfade0b01

	codeDirectorySize = 88 // version 0x20400
	hashSize          = sha256.Size
	pageBits          = 12
	specialSlots      = 3 // resources, requirements, Info.plist
)

type machProgram struct {
	raw                   []byte
	signature             int // offset of the load command
	linkEdit              int // offset of the segment command
	textOffset, textSize  uint64
	dataOffset            int // where the signature begins
	commands, commandSize int
}

var le, be = binary.LittleEndian, binary.BigEndian

func parseProgram(raw []byte) (*machProgram, error) {
	if len(raw) < machHeader || le.Uint32(raw) != machMagic64 {
		return nil, errors.New("not a thin 64-bit Mach-O program")
	}
	p := &machProgram{raw: raw, commands: int(le.Uint32(raw[16:])), commandSize: int(le.Uint32(raw[20:]))}
	if machHeader+p.commandSize > len(raw) || p.commands > 1024 {
		return nil, errors.New("damaged Mach-O header")
	}
	firstSection := len(raw)
	at := machHeader
	for range p.commands {
		if at+8 > machHeader+p.commandSize {
			return nil, errors.New("damaged Mach-O load command")
		}
		kind, size := le.Uint32(raw[at:]), int(le.Uint32(raw[at+4:]))
		if size < 8 || at+size > machHeader+p.commandSize {
			return nil, errors.New("damaged Mach-O load command")
		}
		switch kind {
		case segment64:
			if size < 72 {
				return nil, errors.New("damaged Mach-O segment")
			}
			switch strings.TrimRight(string(raw[at+8:at+24]), "\x00") {
			case "__TEXT":
				p.textOffset, p.textSize = le.Uint64(raw[at+40:]), le.Uint64(raw[at+48:])
			case "__LINKEDIT":
				p.linkEdit = at
			}
			for i := range int(le.Uint32(raw[at+64:])) {
				section := at + 72 + 80*i
				if section+80 > at+size {
					return nil, errors.New("damaged Mach-O section")
				}
				if offset := int(le.Uint32(raw[section+48:])); offset > 0 {
					firstSection = min(firstSection, offset)
				}
			}
		case codeSignature:
			p.signature, p.dataOffset = at, int(le.Uint32(raw[at+8:]))
			if p.dataOffset+int(le.Uint32(raw[at+12:])) != len(raw) {
				return nil, errors.New("the present signature is not the end of the program")
			}
		}
		at += size
	}
	if p.linkEdit == 0 || p.textSize == 0 {
		return nil, errors.New("the program has no __TEXT or __LINKEDIT")
	}
	if p.signature == 0 {
		// The linkers sign only for Apple silicon.
		if at+16 > firstSection || !bytes.Equal(raw[at:at+16], make([]byte, 16)) {
			return nil, errors.New("no room for a signature load command")
		}
		p.signature, p.dataOffset = at, (len(raw)+15)&^15
		le.PutUint32(raw[at:], codeSignature)
		le.PutUint32(raw[at+4:], 16)
		le.PutUint32(raw[16:], uint32(p.commands+1))
		le.PutUint32(raw[20:], uint32(p.commandSize+16))
		p.raw = append(raw, make([]byte, p.dataOffset-len(raw))...)
	}
	return p, nil
}

func blob(magic uint32, body []byte) []byte {
	out := be.AppendUint32(be.AppendUint32(nil, magic), uint32(8+len(body)))
	return append(out, body...)
}

func signProgram(path, identifier string, info, resources []byte) ([]byte, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	p, err := parseProgram(raw)
	if err != nil {
		return nil, err
	}
	requirements := blob(requirementsMagic, []byte{0, 0, 0, 0})
	cms := blob(cmsMagic, nil)
	pages := (p.dataOffset + 1<<pageBits - 1) >> pageBits
	hashOffset := codeDirectorySize + len(identifier) + 1 + specialSlots*hashSize
	directorySize := hashOffset + pages*hashSize
	const index = 12 + 3*8
	total := index + directorySize + len(requirements) + len(cms)
	space := (total + 15) &^ 15

	// The load commands are in the first page, so they change before hashing.
	le.PutUint32(p.raw[p.signature+8:], uint32(p.dataOffset))
	le.PutUint32(p.raw[p.signature+12:], uint32(space))
	start := le.Uint64(p.raw[p.linkEdit+40:])
	size := uint64(p.dataOffset+space) - start
	le.PutUint64(p.raw[p.linkEdit+48:], size)
	le.PutUint64(p.raw[p.linkEdit+32:], (size+0x3fff)&^0x3fff)

	directory := make([]byte, codeDirectorySize, directorySize)
	for i, value := range []uint32{codeDirectoryMagic, uint32(directorySize), 0x20400, 0x2, // ad-hoc
		uint32(hashOffset), codeDirectorySize, specialSlots, uint32(pages), uint32(p.dataOffset)} {
		be.PutUint32(directory[4*i:], value)
	}
	directory[36], directory[37], directory[38], directory[39] = hashSize, 2, 0, pageBits // SHA-256
	be.PutUint64(directory[64:], p.textOffset)
	be.PutUint64(directory[72:], p.textSize)
	be.PutUint64(directory[80:], 1) // the main program of a process
	directory = append(append(directory, identifier...), 0)
	for _, part := range [][]byte{resources, requirements, info} {
		sum := sha256.Sum256(part)
		directory = append(directory, sum[:]...)
	}
	code := p.raw[:p.dataOffset]
	for at := 0; at < len(code); at += 1 << pageBits {
		sum := sha256.Sum256(code[at:min(at+1<<pageBits, len(code))])
		directory = append(directory, sum[:]...)
	}
	if len(directory) != directorySize {
		return nil, errors.New("internal: wrong code directory size")
	}

	signature := make([]byte, 0, space)
	for _, value := range []uint32{superBlobMagic, uint32(total), 3,
		0, index,
		2, uint32(index + directorySize),
		0x10000, uint32(index + directorySize + len(requirements))} {
		signature = be.AppendUint32(signature, value)
	}
	signature = append(append(append(signature, directory...), requirements...), cms...)
	signature = append(signature, make([]byte, space-total)...)

	mode := fs.FileMode(0o755)
	if err = os.Remove(path); err != nil {
		return nil, err
	}
	if err = os.WriteFile(path, append(code[:len(code):len(code)], signature...), mode); err != nil {
		return nil, err
	}
	sum := sha256.Sum256(directory)
	return sum[:20], nil
}
