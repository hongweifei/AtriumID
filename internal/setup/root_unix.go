//go:build !windows

package setup

import "os"

func isRoot() bool { return os.Geteuid() == 0 }
