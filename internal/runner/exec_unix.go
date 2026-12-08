//go:build unix

package runner

import (
	"os/exec"
	"syscall"
)

// ownGroup starts the command in a process group of its own. Ctrl-C in a
// terminal signals the whole foreground group; without this an in-flight
// docker or kubectl would be interrupted together with the runner, and a
// command cut short may have taken effect all the same (a docker kill that
// stopped the node but returned an error). The runner alone decides when a
// command is stopped: through its context.
func ownGroup(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
}
