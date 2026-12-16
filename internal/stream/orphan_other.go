//go:build !linux

package stream

import "os/exec"

func dieWithParent(*exec.Cmd) {}
