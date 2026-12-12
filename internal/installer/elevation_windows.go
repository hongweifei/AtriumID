//go:build windows

package installer

import "golang.org/x/sys/windows"

func elevated() bool {
	return windows.GetCurrentProcessToken().IsElevated()
}
