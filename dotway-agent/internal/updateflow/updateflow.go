// Package updateflow installs one exact, published Dotway version after its
// owner agreed: in the Portal, in the chat with an AI, or on the badge of this
// computer (Spec 023). It takes a version and two checksums, never a command, an
// address or a path. The Agent asks the two public places of Dotway itself, so
// a Gateway alone cannot make it install something that was never released.
package updateflow

import (
	"bufio"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"time"

	"dotway.dev/agent/internal/buildinfo"
	"dotway.dev/agent/internal/cliruntime"
	"dotway.dev/agent/internal/release"
	"dotway.dev/agent/internal/service"
)

// WorkerArg starts the program as the process that installs an update.
const WorkerArg = "__dotway-approved-update-worker"

// Fixed when the program is built. No setting, connector or Gateway can name
// another place.
var (
	registry = "https://registry.npmjs.org"
	releases = "https://github.com/trydotway/dotway/releases/download/"
)

// Where the consent came from.
const (
	SourcePortal = "portal"
	SourceChat   = "mcp"
	SourceBadge  = "badge"
)

// States of an update. The last three are final.
const (
	StateAccepted    = "accepted"
	StateChecking    = "checking"
	StateDownloading = "downloading"
	StateRestarting  = "restarting"
	StateSucceeded   = "succeeded"
	StateRolledBack  = "rolled_back" // the former version works again
	StateFailed      = "failed"
)

// Codes say why an update did not work.
const (
	CodeNotPublished = "not_published"
	CodeIntegrity    = "integrity_mismatch"
	CodeDownload     = "download_failed"
	CodeBusy         = "busy"
	CodeConnect      = "connect_failed"
	CodeStart        = "start_failed"
	CodeInterrupted  = "interrupted"
	CodeUnsupported  = "unsupported"
)

// Limit is how long an update may take before it counts as interrupted.
const Limit = 12 * time.Minute

var idPattern = regexp.MustCompile(`^[a-f0-9]{32}$`)

// Record is the journal of one update. It survives the restart of the Agent.
type Record struct {
	Schema            int       `json:"schema"`
	ID                string    `json:"id"`
	Device            string    `json:"device"`
	Gateway           string    `json:"gateway"`
	Source            string    `json:"source"`
	Previous          string    `json:"previous"`
	Target            string    `json:"target"`
	Integrity         string    `json:"integrity"`
	PlatformIntegrity string    `json:"platform_integrity"`
	State             string    `json:"state"`
	Code              string    `json:"code,omitempty"`
	Created           time.Time `json:"created_at"`
	Updated           time.Time `json:"updated_at"`
}

func Final(state string) bool {
	return state == StateSucceeded || state == StateRolledBack || state == StateFailed
}

func ValidID(id string) bool { return idPattern.MatchString(id) }

// Enabled is false where the person turned online updates off on this computer.
func Enabled() bool { return strings.TrimSpace(os.Getenv("DOTWAY_ONLINE_UPDATE")) != "0" }

// ValidTarget accepts only a newer release. A stable version never moves to a
// release candidate.
func ValidTarget(current, target, integrity string) bool {
	c, e := release.Parse(current)
	n, f := release.Parse(target)
	digest, g := base64.StdEncoding.Strict().DecodeString(strings.TrimPrefix(integrity, "sha512-"))
	return e == nil && f == nil && c.Channel() != release.ChannelDevelopment && n.Channel() != release.ChannelDevelopment &&
		(c.Channel() != release.ChannelStable || n.Channel() == release.ChannelStable) &&
		release.Compare(n, c) > 0 && strings.HasPrefix(integrity, "sha512-") && g == nil && len(digest) == 64
}

func folder(s cliruntime.Store) string { return filepath.Join(s.Home, "updates") }

func recordPath(s cliruntime.Store, id string) (string, error) {
	if !ValidID(id) {
		return "", errors.New("invalid update id")
	}
	return filepath.Join(folder(s), id+".json"), nil
}

func Read(s cliruntime.Store, id string) (Record, error) {
	path, err := recordPath(s, id)
	if err != nil {
		return Record{}, err
	}
	info, err := os.Lstat(path)
	if err != nil {
		return Record{}, err
	}
	if !info.Mode().IsRegular() || info.Size() > 8192 {
		return Record{}, errors.New("invalid update record")
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return Record{}, err
	}
	var out Record
	if json.Unmarshal(raw, &out) != nil || out.ID != id || out.Device == "" || out.State == "" {
		return Record{}, errors.New("invalid update record")
	}
	return out, nil
}

// Latest is the newest update of this device at this Gateway.
func Latest(s cliruntime.Store, device, gateway string) (Record, bool) {
	var best Record
	for _, id := range ids(s) {
		r, err := Read(s, id)
		if err == nil && r.Device == device && r.Gateway == gateway && r.Created.After(best.Created) {
			best = r
		}
	}
	return best, best.ID != ""
}

func ids(s cliruntime.Store) []string {
	entries, _ := os.ReadDir(folder(s))
	var out []string
	for _, entry := range entries {
		if id, ok := strings.CutSuffix(entry.Name(), ".json"); ok && ValidID(id) {
			out = append(out, id)
		}
	}
	return out
}

// Create stores a new update and forgets all but the newest ones before it.
func Create(s cliruntime.Store, r Record) (Record, error) {
	path, err := recordPath(s, r.ID)
	if err != nil {
		return r, err
	}
	if err = os.MkdirAll(folder(s), 0o700); err != nil {
		return r, err
	}
	if _, err = os.Lstat(path); err == nil {
		return r, os.ErrExist
	}
	r.Schema, r.Created = 1, time.Now().UTC()
	if r, err = Save(s, r); err == nil {
		prune(s, 20)
	}
	return r, err
}

func prune(s cliruntime.Store, keep int) {
	var all []Record
	for _, id := range ids(s) {
		if r, err := Read(s, id); err == nil {
			all = append(all, r)
		}
	}
	slices.SortFunc(all, func(a, b Record) int { return b.Created.Compare(a.Created) })
	for _, r := range all[min(keep, len(all)):] {
		if path, err := recordPath(s, r.ID); err == nil {
			_ = os.Remove(path)
		}
	}
}

func Save(s cliruntime.Store, r Record) (Record, error) {
	path, err := recordPath(s, r.ID)
	if err != nil {
		return r, err
	}
	r.Updated = time.Now().UTC()
	raw, err := json.Marshal(r)
	if err != nil {
		return r, err
	}
	f, err := os.CreateTemp(filepath.Dir(path), ".status-")
	if err != nil {
		return r, err
	}
	defer os.Remove(f.Name())
	_, err = f.Write(raw)
	if err == nil {
		err = f.Sync()
	}
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return r, err
	}
	return r, os.Rename(f.Name(), path)
}

// Settled ends an update whose process is gone: the computer was switched off,
// or somebody ended it. Whoever installs holds the lock.
func Settled(s cliruntime.Store, r Record) Record {
	if Final(r.State) || time.Since(r.Updated) < 20*time.Second {
		return r
	}
	release, err := s.LockUpdate()
	if err != nil {
		if errors.Is(err, cliruntime.ErrBusy) && time.Since(r.Created) < Limit {
			return r
		}
		if !errors.Is(err, cliruntime.ErrBusy) {
			return r
		}
	} else {
		defer release()
	}
	if now, err := Read(s, r.ID); err == nil && Final(now.State) {
		return now
	}
	r.State, r.Code = StateFailed, CodeInterrupted
	if r.Target == buildinfo.Version {
		r.State, r.Code = StateSucceeded, ""
	}
	if saved, err := Save(s, r); err == nil {
		return saved
	}
	return r
}

// Managed answers only for the Agent that the background service runs from
// Dotway's own folder. That is the copy of the command line and of the App on
// Windows and Linux. An Agent inside a macOS App or a Store package, or one in
// a terminal, belongs to somebody else.
func Managed(ctx context.Context, s cliruntime.Store) (service.Registration, error) {
	var none service.Registration
	self, err := os.Executable()
	if err != nil {
		return none, err
	}
	if self, err = filepath.EvalSymlinks(self); err != nil {
		return none, err
	}
	if home, err := filepath.EvalSymlinks(s.Home); err != nil || !s.Owns(self) && !(cliruntime.Store{Home: home}).Owns(self) {
		return none, errors.New("this Agent is not installed by Dotway itself")
	}
	registration, err := service.CurrentRegistration(ctx)
	if err != nil || !registration.Installed {
		return none, errors.New("no background Agent is registered")
	}
	registered, err := filepath.EvalSymlinks(registration.BinaryPath)
	if err != nil || registered != self && !(runtime.GOOS == "windows" && strings.EqualFold(registered, self)) {
		return none, errors.New("another Agent is registered")
	}
	return registration, nil
}

// Refusals of Begin.
var (
	ErrNotNewer = errors.New("this is not a newer release for this computer")
	ErrRunning  = errors.New("another update runs on this computer")
	ErrInvalid  = errors.New("the update request is invalid")
)

// Begin is the one way into an update, whoever asked for it. launch starts the
// installing process; the same id twice is one update.
func Begin(s cliruntime.Store, r Record, launch func(Record) error) (Record, error) {
	if !ValidID(r.ID) || r.Device == "" || !slices.Contains([]string{SourcePortal, SourceChat, SourceBadge}, r.Source) {
		return Record{}, ErrInvalid
	}
	if known, err := Read(s, r.ID); err == nil {
		if known.Device != r.Device || known.Target != r.Target {
			return Record{}, ErrInvalid
		}
		return known, nil
	}
	if !ValidTarget(r.Previous, r.Target, r.Integrity) || !ValidTarget(r.Previous, r.Target, r.PlatformIntegrity) {
		return Record{}, ErrNotNewer
	}
	if last, ok := Latest(s, r.Device, r.Gateway); ok {
		if last = Settled(s, last); !Final(last.State) {
			return last, ErrRunning
		}
	}
	r.State, r.Code = StateAccepted, ""
	r, err := Create(s, r)
	if err != nil {
		return Record{}, err
	}
	if err = launch(r); err != nil {
		r.State, r.Code = StateFailed, CodeStart
		return Save(s, r)
	}
	return r, nil
}

// Start hands the accepted update to a process that outlives this Agent.
func Start(r Record) error {
	self, err := os.Executable()
	if err != nil {
		return err
	}
	return service.Detach("Dotway online update", self, WorkerArg, r.ID)
}

// worker has what tests replace.
type worker struct {
	store              cliruntime.Store
	registry, releases string
	managed            func(context.Context) (service.Registration, error)
	finish             func(ctx context.Context, program string, registration service.Registration) (restored bool, err error)
}

// RunWorker installs the update with this id. The record has to be new, for the
// version that runs now.
func RunWorker(id string) error {
	if !Enabled() {
		return errors.New("online updates are off on this computer")
	}
	store, err := cliruntime.Open()
	if err != nil {
		return err
	}
	w := worker{store: store, registry: registry, releases: releases, finish: finish,
		managed: func(ctx context.Context) (service.Registration, error) { return Managed(ctx, store) }}
	return w.run(id)
}

func (w worker) run(id string) error {
	r, err := Read(w.store, id)
	if err != nil {
		return err
	}
	if age := time.Since(r.Updated); r.State != StateAccepted || age > time.Minute || age < -time.Second || r.Previous != buildinfo.Version ||
		!ValidTarget(r.Previous, r.Target, r.Integrity) || !ValidTarget(r.Previous, r.Target, r.PlatformIntegrity) {
		return errors.New("no update was accepted here just now")
	}
	step := func(state, code string) {
		r.State, r.Code = state, code
		if saved, err := Save(w.store, r); err == nil {
			r = saved
		}
	}
	fail := func(code string, err error) error { step(StateFailed, code); return err }

	release, err := w.store.LockUpdate()
	if err != nil {
		return fail(CodeBusy, err)
	}
	defer release()
	ctx, cancel := context.WithTimeout(context.Background(), Limit-time.Minute)
	defer cancel()

	step(StateChecking, "")
	registration, err := w.managed(ctx)
	if err != nil {
		return fail(CodeUnsupported, err)
	}
	if err = w.released(ctx, r.Target); err != nil {
		return fail(CodeNotPublished, err)
	}
	if err = w.announced(ctx, r.Target, r.Integrity); err != nil {
		return fail(CodeIntegrity, err)
	}

	step(StateDownloading, "")
	work, err := os.MkdirTemp(folder(w.store), ".stage-")
	if err != nil {
		return fail(CodeDownload, err)
	}
	defer os.RemoveAll(work)
	program, err := cliruntime.StagePackage(ctx, w.registry, r.Target, r.PlatformIntegrity, work)
	if errors.Is(err, cliruntime.ErrIntegrity) {
		return fail(CodeIntegrity, err)
	}
	if err != nil {
		return fail(CodeDownload, err)
	}

	// The person may be typing a dotway command right now.
	unlock, err := w.store.Lock(ctx, 30*time.Second)
	if err != nil {
		return fail(CodeBusy, err)
	}
	command, replaced, err := w.store.ReplaceCommand(program)
	unlock()
	if err != nil {
		return fail(CodeStart, err)
	}
	if replaced {
		program = command.Program
	}

	step(StateRestarting, "")
	restored, err := w.finish(ctx, program, registration)
	if err == nil {
		if replaced {
			command.Keep()
		}
		step(StateSucceeded, "")
		return nil
	}
	if replaced && command.Restore() != nil {
		restored = false
	}
	if restored {
		step(StateRolledBack, CodeConnect)
	} else {
		step(StateFailed, CodeStart)
	}
	return err
}

func official() *http.Client {
	return &http.Client{Timeout: 15 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
}

// released asks GitHub for the checksum list that every Dotway release has. A
// draft or a deleted release has no such address. This one is not counted
// against the limits of the GitHub API.
func (w worker) released(ctx context.Context, version string) error {
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, w.releases+"v"+version+"/SHA256SUMS", nil)
	if err != nil {
		return err
	}
	response, err := official().Do(request)
	if err != nil {
		return errors.New("GitHub could not be reached")
	}
	response.Body.Close()
	if response.StatusCode != http.StatusOK && response.StatusCode != http.StatusFound {
		return errors.New("this version is not released on GitHub")
	}
	return nil
}

func (w worker) announced(ctx context.Context, version, integrity string) error {
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, w.registry+"/dotway/"+version, nil)
	if err != nil {
		return err
	}
	response, err := official().Do(request)
	if err != nil {
		return errors.New("the npm registry could not be reached")
	}
	defer response.Body.Close()
	var about struct {
		Name, Version string
		Deprecated    any
		Dist          struct{ Integrity string }
	}
	if response.StatusCode != http.StatusOK || json.NewDecoder(io.LimitReader(response.Body, 1<<20)).Decode(&about) != nil ||
		about.Name != "dotway" || about.Version != version || about.Dist.Integrity != integrity {
		return cliruntime.ErrIntegrity
	}
	if about.Deprecated != nil && about.Deprecated != false && about.Deprecated != "" {
		return errors.New("this version was withdrawn")
	}
	return nil
}

// finish lets the new version register and start itself. It comes back only
// when that one is connected, and otherwise puts the former Agent back.
func finish(ctx context.Context, program string, registration service.Registration) (restored bool, err error) {
	command := exec.CommandContext(ctx, program, "__after-update", "--state-dir", registration.StateDir, "--server", registration.ServerURL, "--json")
	cliruntime.Hidden(command)
	command.Stderr = io.Discard
	out, err := command.StdoutPipe()
	if err != nil {
		return false, err
	}
	if err = command.Start(); err != nil {
		return true, err // nothing was touched yet
	}
	result := resultOf(out)
	err = command.Wait()
	switch {
	case result == nil:
		return false, errors.New("the new version did not say how it went")
	case err != nil || !result.OK:
		return result.Restored, errors.New("the new version did not connect: " + result.Code)
	}
	return false, nil
}

type outcome struct {
	Event    string `json:"event"`
	OK       bool   `json:"ok"`
	Code     string `json:"code"`
	Restored bool   `json:"restored"`
}

func resultOf(out io.Reader) *outcome {
	var result *outcome
	lines := bufio.NewScanner(out)
	for lines.Scan() {
		var event outcome
		if json.Unmarshal(lines.Bytes(), &event) == nil && event.Event == "result" {
			result = &event
		}
	}
	_, _ = io.Copy(io.Discard, out)
	return result
}
