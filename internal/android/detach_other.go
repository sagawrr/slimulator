//go:build !unix

package android

import "os/exec"

func detachProcess(cmd *exec.Cmd) {}
