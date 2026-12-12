//go:build !windows

package installer

func elevated() bool { return false }
