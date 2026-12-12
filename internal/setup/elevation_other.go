//go:build !windows

package setup

func elevated() bool { return false }
