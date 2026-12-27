//go:build !cgo

package netpath

import (
	"context"
	"errors"
	"net/netip"
)

var errNoCGO = errors.New("network discovery requires a macOS build with CGO enabled; set both -interface and -resolver")

func Watch(context.Context, string, bool, func(Path, error)) (<-chan struct{}, error) {
	return nil, errNoCGO
}

func (Path) Lookup(context.Context, string) ([]netip.Addr, error) {
	return nil, errNoCGO
}
