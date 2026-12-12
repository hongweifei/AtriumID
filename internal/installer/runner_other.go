//go:build !windows

package installer

import (
	"errors"
	"runtime"
)

func newPlatformRunner(options Options) (Runner, string, error) {
	target := options.Target
	if target == "" {
		target = TargetSystemd
	}
	switch target {
	case TargetDocker:
		manager, err := NewManager(options.DeployDir, options.Log)
		return manager, TargetDocker, err
	case TargetSystemd:
		manager, err := NewSystemdManager(options.BundleDir, options.Log)
		return manager, TargetSystemd, err
	default:
		return nil, target, errors.New("Linux 仅支持 systemd 原生部署或 docker 容器部署")
	}
}

func platformName() string { return runtime.GOOS }
