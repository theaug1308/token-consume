//go:build cli && !windows

package main

import (
	"os/signal"
	"syscall"
)

func configureCLISignals() {
	// Go normally exits on SIGPIPE when fd 1/2 is closed. Let Write return
	// EPIPE instead, so cliWorkload can stop dispatch and save in-flight usage.
	signal.Ignore(syscall.SIGPIPE)
}
