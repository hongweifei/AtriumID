//go:build !windows

package installer

import (
	"context"
	"errors"
)

func nativeServiceStatus(ctx context.Context, name string) (int, error) {
	return 0, errors.New("Windows 服务状态仅在 Windows 上可用")
}
