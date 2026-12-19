//go:build windows

package webserve

import "os/exec"

func ownProcessGroup(*exec.Cmd) {}
