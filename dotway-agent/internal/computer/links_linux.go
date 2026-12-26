//go:build linux && !android

package computer

import (
	"context"
	"strings"
)

// OpenLink starts the default browser itself. xdg-open is a shell script and is
// not used.
func (x11) OpenLink(ctx context.Context, link string, allow func(string) bool) (string, error) {
	link, err := NormalizeLink(link)
	if err != nil {
		return "", err
	}
	scheme, _, _ := strings.Cut(link, ":")
	browser, err := resolveLinuxLinkHandler(ctx, scheme, defaultLinuxDesktopConfig(), defaultLinuxMimeLists())
	if err != nil {
		return "", err
	}
	browser.Args = append(browser.Args, link)
	return launchApprovedApp(ctx, browser, allow, startResolvedExecutable)
}
