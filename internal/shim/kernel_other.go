//go:build !linux

package shim

import (
	"fmt"
	"os/exec"
	"runtime"
)

func KernelAvailable() error {
	return fmt.Errorf("no kernel shim on %s", runtime.GOOS)
}

func (k Kernel) Start(cmd *exec.Cmd) (stop func(), err error) {
	return nil, KernelAvailable()
}
