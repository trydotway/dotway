//go:build linux && !android

package computer

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"syscall"
	"time"

	"github.com/godbus/dbus/v5"
)

// A consent that was taken back, and that GNOME could not be told to forget. The
// portal deletes one only inside of a session, and while the screen is locked or blank
// Mutter lets nobody open a remote desktop session ("Session creation inhibited").
// Dotway cannot use such a consent any more: its own record is gone. Only the name
// stays here, until GNOME has deleted it too.
const (
	shareLeftoverFile  = "share-leftovers.json"
	shareLeftoverLimit = 32
)

type shareLeftover struct {
	Input bool   `json:"input"` // from the Remote Desktop dialog
	Token string `json:"token"`
}

func readLeftovers(dir string) []shareLeftover {
	file, err := os.OpenFile(filepath.Join(dir, shareLeftoverFile), os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_CLOEXEC, 0)
	if err != nil {
		return nil
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return nil
	}
	owner, ok := info.Sys().(*syscall.Stat_t)
	if !ok || !info.Mode().IsRegular() || info.Mode().Perm() != 0o600 || int(owner.Uid) != os.Getuid() {
		return nil
	}
	var left []shareLeftover
	if json.NewDecoder(io.LimitReader(file, 16<<10)).Decode(&left) != nil {
		return nil
	}
	return slices.DeleteFunc(left, func(l shareLeftover) bool { return !portalToken.MatchString(l.Token) })
}

// writeLeftovers needs waylandShareExchange.
func writeLeftovers(dir string, left []shareLeftover) error {
	if len(left) == 0 {
		err := os.Remove(filepath.Join(dir, shareLeftoverFile))
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return err
	}
	return writePrivateJSON(filepath.Join(dir, shareLeftoverFile), left[max(0, len(left)-shareLeftoverLimit):])
}

// dropShareToken lets GNOME forget a consent, where it was given: now, or as soon
// as that is possible. It needs waylandShareExchange.
func dropShareToken(ctx context.Context, conn *dbus.Conn, dir string, record screenShareRecord) {
	l := shareLeftover{Input: record.Scope == controlShareScope || record.Scope == inputShareScope, Token: record.Token}
	if l.drop(ctx, conn) == nil {
		return
	}
	if left := readLeftovers(dir); !slices.Contains(left, l) {
		_ = writeLeftovers(dir, append(left, l))
	}
}

func (l shareLeftover) drop(ctx context.Context, conn *dbus.Conn) error {
	if conn == nil {
		return ErrUnavailable
	}
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	if l.Input {
		return dropInputToken(ctx, conn, l.Token)
	}
	return newWaylandScreenCastClient(conn).dropToken(ctx, l.Token)
}

// ForgetLeftovers tries again, while the desktop is unlocked, and returns how many
// stay.
func (x11) ForgetLeftovers(ctx context.Context, dir string) int {
	left := ShareLeftovers(dir)
	if left == 0 || !waylandSession() || waylandUnlocked(ctx) != nil {
		return left
	}
	conn, err := dbus.SessionBus()
	if err != nil {
		return left
	}
	return forgetLeftovers(ctx, conn, dir)
}

func forgetLeftovers(ctx context.Context, conn *dbus.Conn, dir string) int {
	waylandShareExchange.Lock()
	defer waylandShareExchange.Unlock()
	var stay []shareLeftover
	before := readLeftovers(dir)
	for i, l := range before {
		if l.drop(ctx, conn) != nil {
			stay = append(stay, before[i:]...) // the same reason holds for the others
			break
		}
	}
	if len(stay) != len(before) {
		_ = writeLeftovers(dir, stay)
	}
	return len(stay)
}

// ShareLeftovers is the number of consents that were taken back and that GNOME has
// still to delete.
func ShareLeftovers(dir string) int { return len(readLeftovers(dir)) }
