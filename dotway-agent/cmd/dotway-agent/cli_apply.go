package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"time"

	"dotway.dev/agent/internal/cliui"
	"dotway.dev/agent/internal/control"
	"dotway.dev/agent/internal/updateflow"
)

// How long the running Agent has to take a request.
const applyWait = 10 * time.Second

type applyAnswer struct {
	ID    string `json:"update_id"`
	State string `json:"state"`
	Code  string `json:"code,omitempty"`
	From  string `json:"from"`
	To    string `json:"to"`
	Next  string `json:"next,omitempty"`
}

// applyUpdate is the official command for an update that the person agreed to
// in a chat with an AI. The AI runs it as a command of the Agent, so it only
// hands the wish over: the Agent starts the same installing process as for the
// Portal and the badge, and this command answers before the Agent restarts.
func (c *cli) applyUpdate(o cliOptions) error {
	if !updateflow.Enabled() {
		return errors.New(tr("Online updates are off on this computer"))
	}
	profile, err := c.controller(nil).Profile(c.ctx, o.state, o.server)
	if err != nil {
		return err
	}
	current := runtimeVersion(profile)
	if profile.Owner != control.OwnerCLI || current == "" {
		return errors.New(tr("Dotway does not install the Agent of this computer itself. Update it where it came from."))
	}
	if !newerThan(o.apply, current) {
		if o.asJSON {
			return json.NewEncoder(c.out).Encode(applyAnswer{State: "up_to_date", From: current, To: current})
		}
		c.term.Println(trf("Dotway %s is the newest version", current))
		return nil
	}
	ctx, cancel := context.WithTimeout(c.ctx, 20*time.Second)
	defer cancel()
	integrity, platform, err := updateflow.Published(ctx, o.apply)
	if err != nil {
		return err
	}
	raw := make([]byte, 16)
	if _, err = rand.Read(raw); err != nil {
		return err
	}
	request := updateflow.Request{ID: hex.EncodeToString(raw), Version: o.apply, Integrity: integrity, PlatformIntegrity: platform}
	if err = updateflow.WriteRequest(c.store, request); err != nil {
		return err
	}
	for deadline := time.Now().Add(applyWait); time.Now().Before(deadline); {
		if r, err := updateflow.Read(c.store, request.ID); err == nil {
			return c.tellUpdate(o, r)
		}
		select {
		case <-c.ctx.Done():
			updateflow.Withdraw(c.store)
			return c.ctx.Err()
		case <-time.After(100 * time.Millisecond):
		}
	}
	updateflow.Withdraw(c.store)
	return errors.New(tr("The background Agent did not take the update: another one may be running, or it is not connected. See dotway status."))
}

func (c *cli) updateState(o cliOptions) error {
	r, err := updateflow.Read(c.store, o.of)
	if err != nil {
		return errors.New(tr("There is no update with this id"))
	}
	return c.tellUpdate(o, updateflow.Settled(c.store, r))
}

func (c *cli) tellUpdate(o cliOptions, r updateflow.Record) error {
	next := ""
	if !updateflow.Final(r.State) {
		next = trf("The Agent restarts within about a minute and connects again by itself. Do not run this command again. To see how it went: %s", "dotway update --status "+r.ID)
	}
	if o.asJSON {
		return json.NewEncoder(c.out).Encode(applyAnswer{ID: r.ID, State: r.State, Code: r.Code, From: r.Previous, To: r.Target, Next: next})
	}
	switch r.State {
	case updateflow.StateSucceeded:
		c.term.Println(c.term.Paint(cliui.Good, c.term.Symbol("✓", "+")) + " " + trf("Updated from %s to %s", r.Previous, r.Target))
	case updateflow.StateRolledBack:
		c.term.Println(trf("The update to %s did not connect. Dotway %s works again.", r.Target, r.Previous))
	case updateflow.StateFailed:
		c.term.Println(trf("The update to %s did not work (%s). Dotway %s is unchanged.", r.Target, r.Code, r.Previous))
	default:
		c.term.Println(trf("The update from %s to %s is on its way.", r.Previous, r.Target))
		c.term.Println(next)
	}
	return nil
}
