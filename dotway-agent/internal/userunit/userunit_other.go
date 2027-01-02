//go:build !linux || android

// Package userunit lets the systemd of the user run a program. There is none
// here.
package userunit

import (
	"context"
	"errors"
)

var (
	ErrNoManager = errors.New("this system has no systemd")
	ErrFailed    = errors.New("the program ended with an error")
)

type Program struct {
	Path        string
	Args        []string
	Env         []string
	Description string
}

func Inside() bool                                { return false }
func Start(context.Context, Program) error       { return ErrNoManager }
func Run(context.Context, Program, string) error { return ErrNoManager }
