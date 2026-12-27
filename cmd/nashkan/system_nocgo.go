//go:build !cgo

package main

import (
	"context"
	"errors"
	"io"
)

func runSystem(context.Context, io.Writer, io.Writer, string, string, string, uint16) error {
	return errors.New("system requires a macOS build with CGO enabled")
}

func systemWorker([]string) error {
	return errors.New("system requires a macOS build with CGO enabled")
}

const hasHelper = false

func runHelper([]string) error {
	return errors.New("the helper requires a macOS build with CGO enabled")
}
