//go:build !linux || android

package main

import (
	"context"
	"errors"
	"io"
)

var errSystemKeepsPermission = errors.New("this system keeps the screen permission in its own settings")

func screenShareCommand([]string, io.Writer) error { return errSystemKeepsPermission }
func inputShareCommand([]string, io.Writer) error  { return errSystemKeepsPermission }

func forgetScreenPermission(context.Context, string) error { return errSystemKeepsPermission }
func forgetInputPermission(context.Context, string) error  { return errSystemKeepsPermission }
