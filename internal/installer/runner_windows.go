//go:build windows

package installer

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
)

func newPlatformRunner(options Options) (Runner, string, error) {
	if options.Target != "" && options.Target != TargetWindows {
		return nil, TargetWindows, errors.New("Windows 只支持原生服务部署")
	}
	bundleDir := options.BundleDir
	if bundleDir == "" {
		executable, err := os.Executable()
		if err != nil {
			return nil, TargetWindows, err
		}
		bundleDir = filepath.Dir(executable)
	}
	manager, err := NewWindowsManager(bundleDir, options.Log)
	return manager, TargetWindows, err
}

func platformName() string { return runtime.GOOS }
