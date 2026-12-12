//go:build windows

package installer

import (
	"context"

	"golang.org/x/sys/windows/svc/mgr"
)

func nativeServiceStatus(ctx context.Context, name string) (int, error) {
	manager, err := mgr.Connect()
	if err != nil {
		return 0, err
	}
	defer manager.Disconnect()
	service, err := manager.OpenService(name)
	if err != nil {
		return 0, err
	}
	defer service.Close()
	status, err := service.Query()
	if err != nil {
		return 0, err
	}
	return int(status.State), nil
}
