// Package release understands Dotway release versions (SemVer 2.0) and the
// installed package manifest. Build number, revision and date are metadata
// kept beside the version, never inside it.
package release

import (
	"errors"
	"strconv"
	"strings"
)

// Release channels. A version without a prerelease is Stable; "-rc.N" is a
// release candidate; anything else (for example "-dev" or legacy "-qa.…")
// is a development or legacy QA build.
const (
	ChannelStable      = "stable"
	ChannelRC          = "rc"
	ChannelDevelopment = "development"
)

// Version is a parsed SemVer 2.0 version. Build metadata ("+…") is not
// accepted: Dotway keeps build data out of the version string.
type Version struct {
	Major, Minor, Patch uint64
	Pre                 []string
	raw                 string
}

var errVersion = errors.New("not a Dotway release version")

// Parse accepts MAJOR.MINOR.PATCH[-PRERELEASE] of at most 54 characters.
func Parse(value string) (Version, error) {
	if len(value) == 0 || len(value) > 54 || strings.ContainsAny(value, "+ \t\r\n") {
		return Version{}, errVersion
	}
	core, pre, hasPre := strings.Cut(value, "-")
	parts := strings.Split(core, ".")
	if len(parts) != 3 {
		return Version{}, errVersion
	}
	var nums [3]uint64
	for i, part := range parts {
		n, ok := numericIdentifier(part)
		if !ok {
			return Version{}, errVersion
		}
		nums[i] = n
	}
	v := Version{Major: nums[0], Minor: nums[1], Patch: nums[2], raw: value}
	if hasPre {
		if pre == "" {
			return Version{}, errVersion
		}
		for _, id := range strings.Split(pre, ".") {
			if id == "" || strings.Trim(id, "0123456789ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz-") != "" {
				return Version{}, errVersion
			}
			if _, numeric := allDigits(id); numeric && len(id) > 1 && id[0] == '0' {
				return Version{}, errVersion
			}
			v.Pre = append(v.Pre, id)
		}
	}
	return v, nil
}

func allDigits(s string) (string, bool) {
	return s, s != "" && strings.Trim(s, "0123456789") == ""
}

func numericIdentifier(s string) (uint64, bool) {
	if _, ok := allDigits(s); !ok || (len(s) > 1 && s[0] == '0') {
		return 0, false
	}
	n, err := strconv.ParseUint(s, 10, 64)
	return n, err == nil
}

func (v Version) String() string { return v.raw }

// Channel classifies the version for release display and upgrade rules.
func (v Version) Channel() string {
	switch {
	case len(v.Pre) == 0:
		return ChannelStable
	case len(v.Pre) == 2 && v.Pre[0] == "rc":
		if _, ok := numericIdentifier(v.Pre[1]); ok {
			return ChannelRC
		}
	}
	return ChannelDevelopment
}

// Line is the Stable release the version belongs to, e.g. "2.0.0" for
// "2.0.0-rc.1".
func (v Version) Line() string {
	return strconv.FormatUint(v.Major, 10) + "." + strconv.FormatUint(v.Minor, 10) + "." + strconv.FormatUint(v.Patch, 10)
}

// Compare orders versions by SemVer 2.0 precedence: -1, 0 or +1.
func Compare(a, b Version) int {
	for _, pair := range [][2]uint64{{a.Major, b.Major}, {a.Minor, b.Minor}, {a.Patch, b.Patch}} {
		if pair[0] != pair[1] {
			if pair[0] < pair[1] {
				return -1
			}
			return 1
		}
	}
	switch {
	case len(a.Pre) == 0 && len(b.Pre) == 0:
		return 0
	case len(a.Pre) == 0:
		return 1
	case len(b.Pre) == 0:
		return -1
	}
	for i := 0; i < len(a.Pre) && i < len(b.Pre); i++ {
		x, y := a.Pre[i], b.Pre[i]
		xn, xNum := numericIdentifier(x)
		yn, yNum := numericIdentifier(y)
		switch {
		case xNum && yNum:
			if xn != yn {
				if xn < yn {
					return -1
				}
				return 1
			}
		case xNum:
			return -1
		case yNum:
			return 1
		case x != y:
			if x < y {
				return -1
			}
			return 1
		}
	}
	switch {
	case len(a.Pre) < len(b.Pre):
		return -1
	case len(a.Pre) > len(b.Pre):
		return 1
	}
	return 0
}

// Replaces reports whether an installation of incoming may replace current
// without an explicit downgrade request: only a strictly newer version, or
// the same version with a higher build number. A release candidate therefore
// never replaces its own Stable release, and old QA builds upgrade to RC and
// Stable.
func Replaces(current Version, currentBuild uint64, incoming Version, incomingBuild uint64) bool {
	switch Compare(incoming, current) {
	case 1:
		return true
	case 0:
		return incomingBuild > currentBuild
	default:
		return false
	}
}
