//go:build windows

package main

import "os/exec"

// configureCommand leaves the default CommandContext cancellation in place:
// Windows can only terminate the direct child process.
func configureCommand(_ *exec.Cmd) {}
