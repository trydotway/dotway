package remote

import (
	"os"

	"dotway.dev/agent/internal/buildinfo"
	"dotway.dev/agent/internal/release"
)

// ReleaseReport is the optional release metadata sent with heartbeats. An
// empty DesktopVersion means the Desktop version is not verified.
type ReleaseReport struct {
	DesktopVersion string
	BuildInfo      map[string]string
}

// DefaultReleaseReport reports this GoCore build and the Desktop installed
// next to it. The Desktop is reported only when its bytes match the
// installed package manifest.
func DefaultReleaseReport() func() ReleaseReport {
	var detector *release.Detector
	if executable, err := os.Executable(); err == nil {
		detector = release.NewDetector(executable)
	}
	return func() ReleaseReport {
		installed, err := detector.Current()
		if err != nil {
			installed = release.Installed{}
		}
		return BuildReleaseReport(buildinfo.BuildNumber, buildinfo.Revision, buildinfo.BuiltAt, installed)
	}
}

// BuildReleaseReport assembles the heartbeat report from build metadata and
// a verified installation.
func BuildReleaseReport(coreBuild, coreRevision, coreBuiltAt string, installed release.Installed) ReleaseReport {
	report := ReleaseReport{BuildInfo: map[string]string{}}
	put := func(key, value string) {
		if value != "" {
			report.BuildInfo[key] = value
		}
	}
	put("core_build", coreBuild)
	put("core_revision", coreRevision)
	put("core_built_at", coreBuiltAt)
	put("package_build", installed.Package.Number)
	put("package_revision", installed.Package.Revision)
	put("package_built_at", installed.Package.BuiltAt)
	if installed.Desktop != nil {
		report.DesktopVersion = installed.Desktop.Version
		put("desktop_build", installed.Desktop.Number)
		put("desktop_revision", installed.Desktop.Revision)
		put("desktop_built_at", installed.Desktop.BuiltAt)
	}
	if len(report.BuildInfo) == 0 {
		report.BuildInfo = nil
	}
	return report
}
