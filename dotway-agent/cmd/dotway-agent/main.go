package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"syscall"
	"time"

	"dotway.dev/agent/internal/buildinfo"
	"dotway.dev/agent/internal/cliruntime"
	"dotway.dev/agent/internal/computer"
	"dotway.dev/agent/internal/contracts"
	"dotway.dev/agent/internal/control"
	"dotway.dev/agent/internal/engine"
	"dotway.dev/agent/internal/onlineupdate"
	"dotway.dev/agent/internal/policy"
	"dotway.dev/agent/internal/remote"
	platformservice "dotway.dev/agent/internal/service"
	"dotway.dev/agent/internal/tools"
	"dotway.dev/agent/internal/updateflow"
)

// Read-only service queries are replaceable in tests so they never touch the
// host service manager.
var (
	currentServiceStatus      = platformservice.CurrentStatus
	currentSystemRegistration = platformservice.CurrentSystemRegistration
)

type commonOptions struct {
	stateDir          string
	server            string
	noLegacyMigration bool
}

func main() {
	if len(os.Args) == 3 && os.Args[1] == updateflow.WorkerArg {
		if err := updateflow.RunWorker(os.Args[2]); err != nil {
			os.Exit(1)
		}
		return
	}
	if len(os.Args) == 1 && computer.SystemPermissionsManaged() {
		reopenAgent()
		return
	}
	if name, args := os.Args[0], os.Args[1:]; useCLI(name, args) {
		os.Exit(runCLI(args))
	}
	command, args := splitCommand(os.Args[1:])
	var err error
	switch command {
	case "serve":
		err = serve(args)
	case "enroll":
		err = enroll(args)
	case "connect", "remote":
		err = connect(args)
	case "disconnect":
		err = serviceCommand(append([]string{"stop"}, args...))
	case "service-run":
		err = serviceRun(args)
	case "service-guard":
		err = platformservice.RunGuard(args)
	case "status":
		err = status(args)
	case "logout":
		err = logout(args)
	case "unenroll":
		err = unenroll(args)
	case "migrate":
		err = migrate(args)
	case "service":
		err = serviceCommand(args)
	case "manifest":
		err = printManifest()
	case "diagnostics":
		err = diagnostics(args)
	case "activity":
		err = activity(args)
	case "config":
		err = configCommand(args)
	case "computer-use":
		err = computerUseCommand(args)
	case "permissions":
		err = permissionsCommand(args)
	case "__capture-worker":
		err = captureWorkerCommand(args)
	case "version":
		writeVersion(os.Stdout)
	case "help":
		usage(os.Stdout, interactiveOutput(os.Stdout))
	default:
		err = fmt.Errorf("unknown Dotway command %q", command)
	}
	if err != nil && !errors.Is(err, context.Canceled) {
		log.Print(err)
		os.Exit(commandExitCode(command, err))
	}
}

// Linux reports a durable user-action failure distinctly; the generated unit
// prevents restarting it. launchd uses successful exit in serviceRun instead.
func commandExitCode(command string, err error) int {
	if command == "service-run" && runtime.GOOS == "linux" && remote.AuthenticationFailure(err) {
		return 78
	}
	return 1
}

func splitCommand(args []string) (string, []string) {
	if len(args) == 1 && (args[0] == "--help" || args[0] == "-help" || args[0] == "-h") {
		return "help", nil
	}
	if len(args) == 0 || strings.HasPrefix(args[0], "-") {
		return "serve", args
	}
	return args[0], args[1:]
}

func writeVersion(w io.Writer) {
	fmt.Fprintln(w, buildinfo.Agent())
}

// usage writes help text. The DOTWAY banner is added only for interactive
// terminals; the plain body is identical in both modes.
func usage(w io.Writer, interactive bool) {
	if interactive {
		writeBanner(w)
	}
	lines := []string{
		"Dotway Agent " + buildinfo.Version,
		"",
		"Usage:",
		"  dotway-agent enroll [--server URL] [--state-dir PATH]",
		"  dotway-agent connect [--background] [--scope user|system] [--server URL] [--state-dir PATH]",
		"  dotway-agent disconnect [--scope user|system] [--state-dir PATH]",
		"  dotway-agent status [--state-dir PATH]",
		"  dotway-agent logout [--state-dir PATH]",
		"  dotway-agent unenroll [--server URL] [--state-dir PATH]",
		"  dotway-agent migrate [--state-dir PATH] [--legacy-state-dir PATH]",
		"  dotway-agent service install|start|stop|restart|status|config|uninstall [--scope user|system]",
		"    Linux system install additionally requires --run-as-user USER and an explicit --state-dir.",
		"  dotway-agent serve [--listen 127.0.0.1:9188]",
		"  dotway-agent manifest",
		"  dotway-agent diagnostics [--json] [--state-dir PATH]",
		"  dotway-agent activity [--limit N] [--since DURATION] [--json|--export]",
		"  dotway-agent config get [--json] [KEY]",
		"  dotway-agent config set [--expected-revision REV] [--json] KEY VALUE",
		"  dotway-agent config check|recover [--apply --plan ID] [--json]",
		"  dotway-agent computer-use enable|disable|status",
		"  dotway-agent permissions status|open|forget PERMISSION [--state-dir PATH]",
		"  dotway-agent version",
		"",
		"Set --no-legacy-migration with an explicit --state-dir for an independent enrollment.",
		"status, service status, manifest, migrate, diagnostics --json and activity --json print JSON only;",
		"activity --export prints share-safe JSONL (pseudonymized identifiers, redacted paths).",
		"config recover only plans; --apply --plan ID restores exactly that reviewed plan and never resets policy to defaults.",
		"Set DOTWAY_NO_BANNER=1 to hide the terminal banner.",
	}
	_, _ = io.WriteString(w, strings.Join(lines, "\n")+"\n")
}

func addCommonFlags(set *flag.FlagSet, options *commonOptions) {
	set.StringVar(&options.stateDir, "state-dir", "", "Dotway state directory")
	set.StringVar(&options.server, "server", remote.DefaultGateway, "Dotway Gateway origin")
}

func addConnectionFlags(set *flag.FlagSet, options *commonOptions) {
	addCommonFlags(set, options)
	set.BoolVar(&options.noLegacyMigration, "no-legacy-migration", false, "keep an explicit state directory independent of the legacy Agent")
}

func parseServiceScope(raw string) (bool, error) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "", "user":
		return false, nil
	case "system":
		return true, nil
	default:
		return false, fmt.Errorf("unsupported Dotway service scope %q (use user or system)", raw)
	}
}

func registry(stateDir string) (*engine.Registry, error) {
	return registryForSession(nil, stateDir)
}

func registryForSession(ctx context.Context, stateDir string) (*engine.Registry, error) {
	return registryForSessionWithTaskContext(ctx, stateDir, nil)
}

func registryForSessionWithTaskContext(ctx context.Context, stateDir string, taskContexts *tools.TaskContextRegistry) (*engine.Registry, error) {
	stateDir, err := remote.ResolveStateDir(stateDir)
	if err != nil {
		return nil, err
	}
	result, err := engine.NewRegistry()
	if err != nil {
		return nil, err
	}
	if err = tools.RegisterCoreForSessionWithTaskContext(ctx, result, stateDir, taskContexts); err != nil {
		return nil, err
	}
	return result, nil
}

func prepareRemoteDisconnect(stateDir string) error {
	if err := remote.WriteConnectionIntent(stateDir, "stopped"); err != nil {
		return err
	}
	// The connection intent is authoritative. Lifecycle telemetry is best-effort
	// here; Runner writes the terminal state only after the receipt is sent and
	// the transport has closed.
	_ = remote.WriteLifecycle(stateDir, "stopping", map[string]any{
		"reason":                    "remote_agent_disconnect",
		"operating_system_shutdown": false,
		"enrollment_preserved":      true,
	})
	return nil
}

func remoteRegistryForSession(ctx context.Context, stateDir string) (*engine.Registry, error) {
	return remoteRegistryForSessionWithTaskContext(ctx, stateDir, nil)
}

func remoteRegistryForSessionWithTaskContext(ctx context.Context, stateDir string, taskContexts *tools.TaskContextRegistry) (*engine.Registry, error) {
	result, err := registryForSessionWithTaskContext(ctx, stateDir, taskContexts)
	if err != nil {
		return nil, err
	}
	if err = tools.RegisterAgentLifecycle(result, func(context.Context) error {
		return prepareRemoteDisconnect(stateDir)
	}); err != nil {
		return nil, err
	}
	return result, nil
}

func serve(args []string) error {
	set := flag.NewFlagSet("serve", flag.ContinueOnError)
	listen := set.String("listen", "127.0.0.1:9188", "listen address")
	verify := set.Bool("verify-golden", false, "verify embedded golden tool contract and exit")
	manifestOnly := set.Bool("manifest", false, "print implemented tool manifest and exit")
	versionOnly := set.Bool("version", false, "print version and exit")
	if err := set.Parse(args); err != nil {
		return err
	}
	if *versionOnly {
		writeVersion(os.Stdout)
		return nil
	}
	if *verify {
		if err := contracts.VerifyGolden(); err != nil {
			return err
		}
		fmt.Println("Dotway golden contract verified")
		return nil
	}
	reg, err := registry("")
	if err != nil {
		return err
	}
	if *manifestOnly {
		manifest, err := contracts.ComputeManifest(reg.Tools())
		if err != nil {
			return err
		}
		fmt.Printf("%s %s %d\n", manifest.Protocol, manifest.Digest, manifest.Count)
		return nil
	}
	logger := log.New(os.Stderr, "dotway-agent ", log.LstdFlags|log.Lmicroseconds)
	server := &http.Server{
		Addr: *listen, Handler: (&engine.Server{Registry: reg, Logger: logger}).Handler(),
		ReadHeaderTimeout: 5 * time.Second, IdleTimeout: 60 * time.Second,
	}
	logger.Printf("mode=local listen=%s tools=%d", *listen, len(reg.Tools()))
	err = server.ListenAndServe()
	if errors.Is(err, http.ErrServerClosed) {
		return nil
	}
	return err
}

func resolvedState(options commonOptions) (string, error) {
	if options.noLegacyMigration && strings.TrimSpace(options.stateDir) == "" {
		return "", errors.New("--no-legacy-migration requires an explicit --state-dir")
	}
	stateDir, err := remote.ResolveStateDir(options.stateDir)
	if err != nil || options.noLegacyMigration {
		return stateDir, err
	}
	// An explicit logout must not import the old product profile again.
	if lifecycle, lifecycleErr := remote.ReadLifecycle(stateDir); lifecycleErr == nil &&
		(lifecycle.State == "logged_out" || lifecycle.State == "not_enrolled") {
		return stateDir, nil
	}
	legacyDir, legacyErr := remote.LegacyStateDir()
	if legacyErr == nil {
		migration, migrationErr := remote.MigrateLegacyStateForServer(stateDir, legacyDir, options.server)
		if migrationErr != nil {
			return "", migrationErr
		}
		if migration.Migrated {
			log.Printf("Dotway migrated existing device identity from %s", migration.Source)
		}
	}
	return stateDir, nil
}

func remoteConfig(options commonOptions, stateDir string) remote.Config {
	return remoteConfigWithTaskContext(options, stateDir, nil)
}

func remoteConfigWithTaskContext(options commonOptions, stateDir string, taskContexts *tools.TaskContextRegistry) remote.Config {
	cfg := remote.Config{
		ServerURL: options.server, StateDir: stateDir,
		AgentVersion: buildinfo.Version, RuntimeVersion: "dotway-go-" + buildinfo.Version,
		ComputerUseState: func() (remote.ComputerUseState, bool, error) {
			state, ok, err := policy.ReadComputerUseState()
			return remote.ComputerUseState{
				Enabled: state.Enabled, Revision: state.Revision, Source: state.Source, UpdatedAt: state.UpdatedAt,
			}, ok, err
		},
		ApplyComputerUseState: func(in remote.ComputerUseState) error {
			_, _, err := policy.ApplyRemoteComputerUseState(policy.ComputerUseState{
				Schema: 1, Enabled: in.Enabled, Revision: in.Revision, Source: in.Source, UpdatedAt: in.UpdatedAt,
			})
			if err == nil && !in.Enabled && taskContexts != nil {
				taskContexts.RetireAll("computer_use_disabled")
			}
			return err
		},
	}
	if taskContexts != nil {
		cfg.ApplyTaskContext = func(ctx context.Context, in remote.TaskContextUpdate) (remote.TaskContextAck, error) {
			ack, err := taskContexts.Apply(ctx, tools.TaskContextUpdate{
				Actor: in.Actor, SessionID: in.SessionID, DeviceID: in.DeviceID,
				Operation: in.Operation, TaskID: in.TaskID, Revision: in.Revision, DisplayTitle: in.DisplayTitle,
			})
			return remote.TaskContextAck{
				TaskID: ack.TaskID, Revision: ack.Revision, Rendered: ack.Rendered,
				LeaseEpoch: ack.LeaseEpoch, Status: ack.Status,
			}, err
		}
		cfg.RetireTaskContext = taskContexts.RetireAll
		// Written in the background: a log write must never delay Local Stop.
		taskContexts.OnRetire = func(reason string, m tools.TaskContextMetrics) {
			go func() {
				if mgr, err := policy.Global(); err == nil {
					mgr.AuditTaskContextRetired(reason, m.Accepted, m.Rejected, m.Rendered, m.Retired, m.LastRevision, m.LastRenderTime)
				}
			}()
		}
	}
	return cfg
}

func enroll(args []string) error {
	set := flag.NewFlagSet("enroll", flag.ContinueOnError)
	var options commonOptions
	addConnectionFlags(set, &options)
	timeout := set.Duration("approval-timeout", 10*time.Minute, "maximum approval wait")
	if err := set.Parse(args); err != nil {
		return err
	}
	stateDir, err := resolvedState(options)
	if err != nil {
		return err
	}
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	waited := false
	deviceID, err := enrollDevice(ctx, options, stateDir, *timeout, func(pending *remote.Enrollment) {
		waited = true
		if pending.Code != "" {
			fmt.Printf("Dotway verification code: %s\nOpen: %s\n", strings.ToUpper(pending.Code), pending.VerificationURL)
		} else if pending.Status == "verified" {
			fmt.Println("Dotway verification is complete. Finish approval in the sign-in page already opened.")
		} else {
			fmt.Println("Dotway enrollment is awaiting approval.")
		}
	})
	if err != nil {
		return err
	}
	if waited {
		fmt.Printf("Dotway device %s approved.\n", deviceID)
	} else {
		fmt.Printf("Dotway device %s is approved.\n", deviceID)
	}
	return nil
}

// enrollDevice returns once the owner approved this device. pending is called
// only when the owner still has to act.
func enrollDevice(ctx context.Context, options commonOptions, stateDir string, timeout time.Duration, pending func(*remote.Enrollment)) (string, error) {
	identity, err := remote.LoadOrCreateIdentity(stateDir, true)
	if errors.Is(err, remote.ErrIdentityMismatch) {
		// Explicit interactive enrollment, never background repair.
		if err = remote.ClearAuthorization(stateDir, true); err != nil {
			return "", err
		}
		identity, err = remote.LoadOrCreateIdentity(stateDir, true)
	}
	if err != nil {
		return "", err
	}
	client, err := remote.NewClient(remoteConfig(options, stateDir), identity)
	if err != nil {
		return "", err
	}
	pairing, enrollment, err := client.EnsureApproved(ctx, true)
	if remote.AuthenticationFailure(err) {
		if err = remote.ClearAuthorization(stateDir, true); err != nil {
			return "", err
		}
		identity, err = remote.LoadOrCreateIdentity(stateDir, true)
		if err != nil {
			return "", err
		}
		client, err = remote.NewClient(remoteConfig(options, stateDir), identity)
		if err != nil {
			return "", err
		}
		pairing, enrollment, err = client.EnsureApproved(ctx, true)
	}
	if err != nil || enrollment == nil {
		return identity.DeviceID, err
	}
	pending(enrollment)
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	_, err = client.WaitApproved(ctx, pairing)
	return identity.DeviceID, err
}

func connect(args []string) error {
	set := flag.NewFlagSet("connect", flag.ContinueOnError)
	var options commonOptions
	addConnectionFlags(set, &options)
	background := set.Bool("background", false, "start the registered background Agent and return")
	scope := set.String("scope", "user", "background service scope: user or system")
	if err := set.Parse(args); err != nil {
		return err
	}
	systemScope, err := parseServiceScope(*scope)
	if err != nil {
		return err
	}
	if *background {
		if systemScope {
			if _, err = serviceStateDir(options.stateDir, true); err != nil {
				return err
			}
			err = platformservice.StartSystem()
		} else {
			var stateDir string
			stateDir, err = resolvedState(options)
			if err == nil {
				err = remote.WriteConnectionIntent(stateDir, "connected")
			}
			if err == nil {
				err = platformservice.Start()
			}
		}
		if err != nil {
			return err
		}
		fmt.Printf("Dotway %s background connection started. Enrollment was preserved.\n", strings.TrimSpace(*scope))
		return nil
	}
	if systemScope {
		return errors.New("--scope system is valid only with connect --background; foreground connect is already session-local")
	}
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	return runRemote(ctx, options)
}

func serviceStateDir(explicit string, systemScope bool) (string, error) {
	if !systemScope {
		return remote.ResolveStateDir(explicit)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	registration, err := currentSystemRegistration(ctx)
	if err != nil {
		return "", err
	}
	if !registration.Installed || registration.StateDir == "" {
		return "", errors.New("Dotway system service is not installed; provide --state-dir during install")
	}
	registered, err := remote.ResolveStateDir(registration.StateDir)
	if err != nil {
		return "", err
	}
	if strings.TrimSpace(explicit) == "" {
		return registered, nil
	}
	requested, err := remote.ResolveStateDir(explicit)
	if err != nil {
		return "", err
	}
	if filepath.Clean(requested) != filepath.Clean(registered) {
		return "", errors.New("requested state directory differs from the registered Dotway system service")
	}
	return registered, nil
}

// runRemote is the Agent in a terminal. The background one runs through
// platformservice.RunManaged, which holds the profile for it.
func runRemote(ctx context.Context, options commonOptions) error {
	stateDir, err := resolvedState(options)
	if err != nil {
		return err
	}
	release, other := platformservice.HoldAgent(ctx, stateDir)
	defer release()
	if other != nil {
		return anotherAgent(*other)
	}
	return runRemoteNotifying(ctx, options, nil)
}

func anotherAgent(other platformservice.AgentProcess) error {
	where := "in another terminal"
	if other.Background {
		where = "in the background"
	}
	return fmt.Errorf("Dotway already runs %s for this profile (process %d). Only one can be connected; run dotway down first", where, other.PID)
}

func runRemoteNotifying(ctx context.Context, options commonOptions, onReady func(*atomic.Bool)) (runErr error) {
	stateDir, err := resolvedState(options)
	if err != nil {
		return err
	}
	defer func() {
		if errors.Is(runErr, context.Canceled) {
			_ = remote.WriteLifecycle(stateDir, "stopped", map[string]any{"reason": "agent_stopped"})
		} else if runErr != nil {
			state, reason := remote.FailureLifecycle(runErr)
			_ = remote.WriteLifecycle(stateDir, state, map[string]any{"reason": reason})
		}
	}()
	_ = remote.WriteLifecycle(stateDir, "connecting", map[string]any{"reason": "agent_starting"})
	identity, err := remote.LoadOrCreateIdentity(stateDir, false)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return remote.ErrApprovalRequired
		}
		return fmt.Errorf("%w: %v", remote.ErrIdentityMismatch, err)
	}
	taskContexts := tools.NewTaskContextRegistry()
	cfg := remoteConfigWithTaskContext(options, stateDir, taskContexts)
	desk := &tools.ScreenPermissionDesk{StateDir: stateDir, Version: buildinfo.Version, Device: identity.DeviceID}
	updates := onlineupdate.New(ctx, identity.DeviceID, cfg.ServerURL, log.Printf)
	if updates != nil {
		cfg.Updates = updates
		go updates.Run(ctx)
	}
	cfg.OnReady = func(vietnamese *atomic.Bool) {
		desk.Connected(vietnamese)
		if updates != nil {
			updates.Connected(vietnamese)
		}
		if onReady != nil {
			onReady(vietnamese)
		}
	}
	client, err := remote.NewClient(cfg, identity)
	if err != nil {
		return err
	}
	if err = client.WaitUntilApproved(ctx); err != nil {
		return err
	}
	if pairing, pairingErr := remote.LoadPairing(stateDir); pairingErr == nil {
		desk.Owner, desk.Enrollment = pairing.OwnerBinding, pairing.EnrollmentBinding
	}
	reg, err := remoteRegistryForSessionWithTaskContext(tools.WithScreenPermissionDesk(ctx, desk), stateDir, taskContexts)
	if err != nil {
		return err
	}
	runner, err := remote.NewRunner(cfg, identity, reg)
	if err != nil {
		return err
	}
	return runner.Run(ctx)
}

func serviceRun(args []string) error {
	set := flag.NewFlagSet("service-run", flag.ContinueOnError)
	var options commonOptions
	addCommonFlags(set, &options)
	if err := set.Parse(args); err != nil {
		return err
	}
	stateDir, resolveErr := remote.ResolveStateDir(options.stateDir)
	return platformservice.RunManaged(stateDir, func(ctx context.Context) error {
		if resolveErr != nil {
			return resolveErr
		}
		wanted, intentErr := remote.ConnectionWanted(stateDir)
		if intentErr != nil {
			return intentErr
		}
		if !wanted {
			return remote.WriteLifecycle(stateDir, "stopped", map[string]any{"reason": "connection_intent_stopped"})
		}
		onReady, leave := followSystemPermissions(ctx, stateDir)
		err := runRemoteNotifying(ctx, options, onReady)
		leave()
		if !remote.AuthenticationFailure(err) {
			return err
		}
		state, reason := remote.FailureLifecycle(err)
		_ = remote.WriteLifecycle(stateDir, state, map[string]any{"reason": reason})
		// Linux carries the failure as exit 78, excluded from service restart.
		// launchd restarts unsuccessful exits, so keep its successful-exit gate.
		if runtime.GOOS == "linux" {
			return err
		}
		return nil
	})
}

func status(args []string) error {
	set := flag.NewFlagSet("status", flag.ContinueOnError)
	var options commonOptions
	addCommonFlags(set, &options)
	if err := set.Parse(args); err != nil {
		return err
	}
	stateDir, err := remote.ResolveStateDir(options.stateDir)
	if err != nil {
		return err
	}
	raw, _ := json.MarshalIndent(statusDocument(stateDir), "", "  ")
	fmt.Println(string(raw))
	return nil
}

// statusDocument is the machine-readable status the App parses.
func statusDocument(stateDir string) map[string]any {
	output := map[string]any{"product": "Dotway", "state_dir": stateDir, "version": buildinfo.Version}
	if store, err := cliruntime.Open(); err == nil {
		output["managed_by"] = control.OwnerNone
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		if registration, err := platformservice.CurrentRegistration(ctx); err == nil && registration.Installed {
			output["managed_by"] = control.OwnerOther
			output["registered_agent"] = registration.BinaryPath
			if store.Owns(registration.BinaryPath) {
				output["managed_by"] = control.OwnerCLI
			}
		}
		cancel()
	}
	if wanted, intentErr := remote.ConnectionWanted(stateDir); intentErr == nil {
		output["connection_wanted"] = wanted
	}
	if lifecycle, lifecycleErr := remote.ReadLifecycle(stateDir); lifecycleErr == nil {
		output["lifecycle"] = lifecycle
	}
	if pairing, pairingErr := remote.LoadPairing(stateDir); pairingErr == nil {
		output["device_id"] = pairing.DeviceID
		output["gateway"] = pairing.Server
		// Legacy pairings predate approval_status; known pending approvals
		// must reopen enrollment even after Disconnect replaced lifecycle.
		output["enrolled"] = pairing.ApprovalStatus == "" || pairing.ApprovalStatus == "approved"
		if pairing.ApprovalStatus != "" {
			output["approval_status"] = pairing.ApprovalStatus
		}
	} else {
		output["enrolled"] = false
	}
	serviceStatus, serviceErr := currentServiceStatus()
	if serviceErr == nil {
		output["service"] = serviceStatus
	} else {
		serviceStatus.Running = false
	}
	if process, ok := platformservice.WorkingAgent(stateDir); ok {
		output["agent"] = process
	}
	if permissions, ok := permissionDocument(stateDir, serviceStatus); ok {
		output["permissions"] = permissions
	}
	return output
}

func logout(args []string) error {
	set := flag.NewFlagSet("logout", flag.ContinueOnError)
	var options commonOptions
	addCommonFlags(set, &options)
	if err := set.Parse(args); err != nil {
		return err
	}
	stateDir, err := remote.ResolveStateDir(options.stateDir)
	if err != nil {
		return err
	}
	revoked, err := logoutProfile(stateDir, options)
	if err != nil {
		return err
	}
	if revoked {
		fmt.Println("Dotway profile logged out and Gateway enrollment revoked. Connect again to enroll this device.")
	} else {
		fmt.Println("Dotway profile logged out locally. Connect again to enroll this device.")
	}
	return nil
}

// logoutProfile stops the Agent and removes the local profile. revoked is
// false when the Gateway could not confirm the revocation.
func logoutProfile(stateDir string, options commonOptions) (revoked bool, err error) {
	if err = remote.WriteConnectionIntent(stateDir, "stopped"); err != nil {
		return false, err
	}
	if err = platformservice.Stop(); err != nil {
		return false, err
	}
	if err = platformservice.EndAgent(context.Background(), stateDir); err != nil {
		return false, err
	}

	pairing, pairingErr := remote.LoadPairing(stateDir)
	identity, identityErr := remote.LoadOrCreateIdentity(stateDir, false)
	if identityErr != nil && !errors.Is(identityErr, os.ErrNotExist) {
		log.Printf("Dotway local identity is unavailable; removing the local profile after stopping the Agent")
	}
	if pairingErr == nil && identityErr == nil {
		options.server = pairing.Server
		client, clientErr := remote.NewClient(remoteConfig(options, stateDir), identity)
		if clientErr == nil {
			ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
			revokeErr := client.Unenroll(ctx)
			cancel()
			if revokeErr == nil {
				revoked = true
			} else {
				log.Printf("Dotway Gateway revocation could not be confirmed; the local profile will still be removed")
			}
		}
	}
	return revoked, remote.ClearProfile(stateDir)
}

func unenroll(args []string) error {
	set := flag.NewFlagSet("unenroll", flag.ContinueOnError)
	var options commonOptions
	addCommonFlags(set, &options)
	if err := set.Parse(args); err != nil {
		return err
	}
	stateDir, err := remote.ResolveStateDir(options.stateDir)
	if err != nil {
		return err
	}
	if err = remote.WriteConnectionIntent(stateDir, "stopped"); err != nil {
		return err
	}
	if err = platformservice.Stop(); err != nil {
		return err
	}
	if err = platformservice.EndAgent(context.Background(), stateDir); err != nil {
		return err
	}
	identity, err := remote.LoadOrCreateIdentity(stateDir, false)
	if err != nil {
		return err
	}
	client, err := remote.NewClient(remoteConfig(options, stateDir), identity)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	if err = client.Unenroll(ctx); err != nil {
		return err
	}
	fmt.Println("Dotway device revoked and local identity removed.")
	return nil
}

func migrate(args []string) error {
	set := flag.NewFlagSet("migrate", flag.ContinueOnError)
	stateDirFlag := set.String("state-dir", "", "Dotway state directory")
	legacyFlag := set.String("legacy-state-dir", "", "legacy Agent state directory")
	if err := set.Parse(args); err != nil {
		return err
	}
	stateDir, err := remote.ResolveStateDir(*stateDirFlag)
	if err != nil {
		return err
	}
	legacyDir := *legacyFlag
	if legacyDir == "" {
		legacyDir, err = remote.LegacyStateDir()
		if err != nil {
			return err
		}
	}
	if !filepath.IsAbs(legacyDir) {
		return errors.New("legacy state directory must be absolute")
	}
	result, err := remote.MigrateLegacyState(stateDir, legacyDir)
	if err != nil {
		return err
	}
	raw, _ := json.MarshalIndent(result, "", "  ")
	fmt.Println(string(raw))
	return nil
}

func serviceCommand(args []string) error {
	if len(args) == 0 {
		return errors.New("service action is required")
	}
	action := args[0]
	set := flag.NewFlagSet("service "+action, flag.ContinueOnError)
	var options commonOptions
	addCommonFlags(set, &options)
	scope := set.String("scope", "user", "service scope: user or system")
	runAsUser := set.String("run-as-user", "", "existing non-root account for a Linux system service")
	if err := set.Parse(args[1:]); err != nil {
		return err
	}
	systemScope, err := parseServiceScope(*scope)
	if err != nil {
		return err
	}
	if !systemScope && strings.TrimSpace(*runAsUser) != "" {
		return errors.New("--run-as-user requires --scope system")
	}
	if action != "install" && strings.TrimSpace(*runAsUser) != "" {
		return errors.New("--run-as-user is valid only for service install")
	}

	switch action {
	case "adopt-msi":
		if len(args) != 1 || systemScope {
			return errors.New("adopt-msi does not take arguments or a system scope")
		}
		return platformservice.AdoptMachineInstallation()
	case "install":
		binaryPath, err := os.Executable()
		if err != nil {
			return err
		}
		binaryPath, err = filepath.Abs(binaryPath)
		if err != nil {
			return err
		}
		if systemScope {
			if strings.TrimSpace(options.stateDir) == "" {
				return errors.New("Linux system service install requires an explicit --state-dir")
			}
			if err = platformservice.PreflightSystemInstall(); err != nil {
				return err
			}
			stateDir, resolveErr := remote.ResolveStateDir(options.stateDir)
			if resolveErr != nil {
				return resolveErr
			}
			err = platformservice.InstallSystem(platformservice.SystemConfig{
				Config:    platformservice.Config{BinaryPath: binaryPath, StateDir: stateDir, ServerURL: options.server},
				RunAsUser: strings.TrimSpace(*runAsUser),
			})
			if err != nil {
				return err
			}
			fmt.Println("Dotway Linux system service installed but not started. Device identity was not changed.")
			return nil
		}
		if err = platformservice.PreflightInstall(); err != nil {
			return err
		}
		stateDir, err := resolvedState(options)
		if err != nil {
			return err
		}
		if err = platformservice.Install(platformservice.Config{
			BinaryPath: binaryPath, StateDir: stateDir, ServerURL: options.server,
		}); err != nil {
			return err
		}
		fmt.Println("Dotway Agent user service installed.")
		return nil
	case "start":
		if systemScope {
			if _, err = serviceStateDir(options.stateDir, true); err != nil {
				return err
			}
			return platformservice.StartSystem()
		}
		stateDir, err := remote.ResolveStateDir(options.stateDir)
		if err != nil {
			return err
		}
		if err = remote.WriteConnectionIntent(stateDir, "connected"); err != nil {
			return err
		}
		return platformservice.Start()
	case "stop":
		if systemScope {
			if err = platformservice.StopSystem(); err != nil {
				return err
			}
			fmt.Println("Dotway system service stopped and disabled. Enrollment and device identity were preserved.")
			return nil
		}
		stateDir, err := remote.ResolveStateDir(options.stateDir)
		if err != nil {
			return err
		}
		if err = remote.WriteConnectionIntent(stateDir, "stopped"); err != nil {
			return err
		}
		if err = platformservice.Stop(); err != nil {
			return err
		}
		if err = remote.WriteLifecycle(stateDir, "stopped", map[string]any{"reason": "explicit_stop"}); err != nil {
			return err
		}
		fmt.Println("Dotway Agent stopped. Enrollment was preserved.")
		return nil
	case "restart":
		if systemScope {
			return platformservice.RestartSystem()
		}
		return platformservice.Restart()
	case "config":
		probe, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		var value any
		if systemScope {
			value, err = platformservice.CurrentSystemRegistration(probe)
		} else {
			value, err = platformservice.CurrentRegistration(probe)
		}
		if err != nil {
			return err
		}
		raw, err := json.MarshalIndent(value, "", "  ")
		if err != nil {
			return err
		}
		fmt.Println(string(raw))
		return nil
	case "status":
		var value platformservice.Status
		if systemScope {
			value, err = platformservice.CurrentSystemStatus()
		} else {
			value, err = platformservice.CurrentStatus()
		}
		if err != nil {
			return err
		}
		raw, _ := json.MarshalIndent(value, "", "  ")
		fmt.Println(string(raw))
		return nil
	case "uninstall":
		if systemScope {
			err = platformservice.UninstallSystem()
		} else {
			err = platformservice.Uninstall()
		}
		if err != nil {
			return err
		}
		fmt.Printf("Dotway %s service removed. Enrollment and device identity were preserved.\n", strings.TrimSpace(*scope))
		return nil
	default:
		return fmt.Errorf("unknown service action %q", action)
	}
}

func printManifest() error {
	reg, err := remoteRegistryForSession(nil, "")
	if err != nil {
		return err
	}
	manifest, err := contracts.ComputeManifest(reg.Tools())
	if err != nil {
		return err
	}
	raw, _ := json.MarshalIndent(manifest, "", "  ")
	fmt.Println(string(raw))
	return nil
}
