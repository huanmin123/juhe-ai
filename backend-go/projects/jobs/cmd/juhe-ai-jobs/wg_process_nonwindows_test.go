//go:build !windows

package main

import (
	"os"
	"os/exec"
)

func configureWGChildProcess(_ *exec.Cmd) {}

func interruptWGChildProcess(cmd *exec.Cmd) error {
	return cmd.Process.Signal(os.Interrupt)
}
