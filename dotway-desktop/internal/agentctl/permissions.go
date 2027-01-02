package agentctl

import (
	"context"
	"encoding/json"
	"errors"
	"time"
)

// Permissions is what the operating system told the running Agent. The App
// cannot ask by itself: it would get the answer for the App.
type Permissions struct {
	System    string           `json:"system"` // "gnome" where the Agent itself asks, else empty
	Current   bool             `json:"current"`
	Attention bool             `json:"attention"`
	Items     []PermissionItem `json:"items"`
}

type PermissionItem struct {
	ID              string `json:"id"`
	Granted         bool   `json:"granted"`
	RestartRequired bool   `json:"restart_required"`
	// Limited: only for the apps that the person chose, since macOS 27.3.
	Limited bool   `json:"limited"`
	Setting string `json:"setting"`

	// Only on GNOME.
	Pending string    `json:"pending"`
	Since   time.Time `json:"since"`
	Last    string    `json:"last"`
	Blocked string    `json:"blocked"`
	// Of remote_input: "mouse", "keyboard", and whether text may go through the
	// clipboard.
	Devices   []string `json:"devices"`
	Clipboard bool     `json:"clipboard"`
	Together  bool     `json:"together"` // taking it back takes the other one too
}

// PermissionRefused says why the Agent could not ask the person now.
type PermissionRefused struct{ Code string }

func (e *PermissionRefused) Error() string { return "Dotway Agent did not ask: " + e.Code }

// WatchPermissions returns the state and makes the Agent look more often while
// somebody looks at it.
func (c *Controller) WatchPermissions(ctx context.Context) (Permissions, error) {
	raw, err := c.command(ctx, append(c.permissionArgs("status"), "--watch")...)
	if err != nil {
		return Permissions{}, err
	}
	var result Permissions
	if err = json.Unmarshal(raw, &result); err != nil || len(result.Items) > 8 {
		return Permissions{}, errors.New("invalid Agent permission response")
	}
	return result, nil
}

// OpenPermission lets the running Agent put itself into the list of the system
// and open that list. The person gives the permission there.
func (c *Controller) OpenPermission(ctx context.Context, id string) error {
	raw, err := c.command(ctx, append(c.permissionArgs("open"), id)...)
	if err != nil {
		return err
	}
	var answer struct {
		Refused string `json:"refused"`
	}
	if json.Unmarshal(raw, &answer) == nil && answer.Refused != "" {
		return &PermissionRefused{answer.Refused}
	}
	return nil
}

// ForgetPermission takes a permission back that the Agent itself asked for. It
// works without a running Agent too.
func (c *Controller) ForgetPermission(ctx context.Context, id string) error {
	_, err := c.command(ctx, append(c.permissionArgs("forget"), id)...)
	return err
}

func (c *Controller) permissionArgs(action string) []string {
	args := []string{"permissions", action}
	if c.cfg.StateDir != "" {
		args = append(args, "--state-dir", c.cfg.StateDir)
	}
	return args
}

// RestartAgent starts the registered Agent again, with the same sign-in.
func (c *Controller) RestartAgent(ctx context.Context) error {
	_, err := c.command(ctx, "service", "restart")
	return err
}
