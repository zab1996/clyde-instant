package stream

import (
	"os/exec"
	"syscall"
)

// dieWithParent has the kernel kill ffmpeg when Clyde Instant dies without
// stopping it (killed, crashed). Otherwise a paused ffmpeg (see pace.go)
// stays forever, holding its source and graphics card. In Docker the
// container ends anyway; this is for the plain binary.
func dieWithParent(cmd *exec.Cmd) {
	if cmd.SysProcAttr == nil {
		cmd.SysProcAttr = &syscall.SysProcAttr{}
	}
	cmd.SysProcAttr.Pdeathsig = syscall.SIGKILL
}
