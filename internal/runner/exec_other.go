//go:build !unix

package runner

import "os/exec"

// ownGroup does nothing where process groups do not exist.
func ownGroup(cmd *exec.Cmd) {}
