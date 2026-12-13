//go:build linux

package tools

import (
	"context"
	"fmt"
	"os"
	"regexp"
	"strconv"
	"testing"
	"time"
)

func TestProcessTreeCleanupJobGroups(t *testing.T) {
	for _, command := range []string{
		"sleep 60 & echo CHILD:$!; wait",
		"setsid sleep 60 & echo CHILD:$!; wait",
	} {
		result, err := startProcess(context.Background(), map[string]any{"command": command, "timeout_ms": 1000})
		if err != nil {
			t.Fatal(err)
		}
		pid := resultPID(t, result)
		match := regexp.MustCompile(`CHILD:(\d+)`).FindStringSubmatch(extractText(result))
		if len(match) != 2 {
			closeSession(t, pid)
			t.Fatal(result)
		}
		child, _ := strconv.Atoi(match[1])
		closeSession(t, pid)
		deadline := time.Now().Add(time.Second)
		for {
			_, err = os.Stat(fmt.Sprintf("/proc/%d", child))
			if os.IsNotExist(err) {
				break
			}
			if time.Now().After(deadline) {
				t.Fatalf("child %d remains after parent termination", child)
			}
			time.Sleep(5 * time.Millisecond)
		}
	}
}
func TestCrossRootRename(t *testing.T) {
	from := t.TempDir()
	to := t.TempDir()
	if err := os.WriteFile(from+"/file", []byte("preserve"), 0o640); err != nil {
		t.Fatal(err)
	}
	a, err := os.OpenRoot(from)
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()
	b, err := os.OpenRoot(to)
	if err != nil {
		t.Fatal(err)
	}
	defer b.Close()
	if err = renameScoped(a, "file", b, "moved"); err != nil {
		t.Fatal(err)
	}
	if _, err = os.Stat(from + "/file"); !os.IsNotExist(err) {
		t.Fatal("source remains")
	}
	data, err := os.ReadFile(to + "/moved")
	if err != nil || string(data) != "preserve" {
		t.Fatal(err, string(data))
	}
}
