package setup

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/atrium-platform/atrium/internal/platform/database"
)

// TestDatabase verifies connectivity and reports the database engine version.
func TestDatabase(ctx context.Context, databaseURL string, authTokens ...string) (string, error) {
	authToken := databaseAuthToken(authTokens)
	if strings.TrimSpace(databaseURL) == "" {
		return "", fmt.Errorf("请填写数据库连接串")
	}
	cfg, err := database.ParseConfig(databaseURL, authToken)
	if err != nil {
		return "", fmt.Errorf("%s", databaseConfigError(err))
	}
	connectCtx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	db, err := database.Open(connectCtx, cfg)
	if err != nil {
		return "", fmt.Errorf("%s", databaseErrorText(err))
	}
	defer db.Close()
	version, err := db.ServerVersion(connectCtx)
	if err != nil {
		return "", fmt.Errorf("%s", databaseErrorText(err))
	}
	switch cfg.Dialect {
	case database.DialectPostgres:
		if version.Numeric > 0 && version.Numeric < 120000 {
			return version.String(), fmt.Errorf("需要 PostgreSQL 12 及以上，当前为：%s", version.Version)
		}
	case database.DialectLibSQL:
		if version.Numeric > 0 && version.Numeric < 33500 {
			return version.String(), fmt.Errorf("需要 libSQL / SQLite 3.35 及以上，当前为：%s", version.Version)
		}
	}
	return version.String(), nil
}

// EnsureDatabase creates the target database when the backend supports it. The
// PostgreSQL connection must be allowed to connect to the maintenance database;
// local libSQL creates its parent directory and file; remote libSQL only checks
// connectivity.
func EnsureDatabase(ctx context.Context, databaseURL string, authTokens ...string) error {
	authToken := databaseAuthToken(authTokens)
	if strings.TrimSpace(databaseURL) == "" {
		return fmt.Errorf("请填写数据库连接串")
	}
	cfg, err := database.ParseConfig(databaseURL, authToken)
	if err != nil {
		return fmt.Errorf("%s", databaseConfigError(err))
	}
	ensureCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	if err := database.EnsureDatabase(ensureCtx, cfg); err != nil {
		return fmt.Errorf("%s", databaseErrorText(err))
	}
	return nil
}

func databaseAuthToken(tokens []string) string {
	if len(tokens) > 0 {
		if token := strings.TrimSpace(tokens[0]); token != "" {
			return token
		}
	}
	return strings.TrimSpace(os.Getenv("ATRIUM_DATABASE_AUTH_TOKEN"))
}

func databaseConfigError(err error) string {
	switch {
	case errors.Is(err, database.ErrAuthTokenRequired):
		return "libsql:// 远程连接需要填写访问令牌"
	case errors.Is(err, database.ErrUnsupportedScheme):
		return "仅支持 postgres://、postgresql://、libsql:// 或本地 file: 路径"
	default:
		return "数据库连接串格式不正确：" + err.Error()
	}
}

func databaseErrorText(err error) string {
	message := err.Error()
	if utf8.ValidString(message) {
		return message
	}
	return "PostgreSQL 返回了非 UTF-8 错误文本；请将 postgresql.conf 中的 lc_messages 设置为 'C' 并重启 PostgreSQL 服务"
}
