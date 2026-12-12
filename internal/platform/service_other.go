//go:build !windows

package platform

import (
	"context"
	"os"
	"os/signal"
	"syscall"
)

// RunAsService runs the process in the foreground until interrupted.
func RunAsService(name string, run func(context.Context) error) error {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	return run(ctx)
}
