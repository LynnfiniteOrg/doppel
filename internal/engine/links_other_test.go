//go:build !windows

package engine

import "errors"

func makeJunction(_, _ string) error { return errors.New("junctions exist on Windows only") }
