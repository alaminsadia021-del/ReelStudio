//go:build !windows

package main

import (
	"fmt"
	"os/exec"
)

// Non-Windows fallback (used for testing): serve the wizard and keep
// running until /api/quit. No native window is available here.
func showWindow(url string) {
	fmt.Println("ReelStudio Setup UI:", url)
	select {}
}

func hideWindow(cmd *exec.Cmd) {}
