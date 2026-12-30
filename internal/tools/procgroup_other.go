//go:build !unix

package tools

import "os/exec"

// ownProcessGroup is a no-op where a command has no process group to
// signal: the default kill of the shell is what the platform offers.
func ownProcessGroup(*exec.Cmd) {}
