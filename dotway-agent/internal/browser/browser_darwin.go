package browser

import "os/exec"

func windowsSubsystem() bool { return false }

func open(link, _ string) error {
	if start("open", link) == nil || start("open", "-a", "Safari", link) == nil {
		return nil
	}
	return ErrNoBrowser
}

func start(path string, args ...string) error { return exec.Command(path, args...).Run() }
