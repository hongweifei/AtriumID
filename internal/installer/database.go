package installer

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// TestDatabase verifies connectivity and reports the PostgreSQL version.
func TestDatabase(ctx context.Context, databaseURL string) (string, error) {
	if strings.TrimSpace(databaseURL) == "" {
		return "", fmt.Errorf("请填写 PostgreSQL 连接串")
	}
	connectCtx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	connection, err := pgx.Connect(connectCtx, databaseURL)
	if err != nil {
		return "", fmt.Errorf("%s", databaseErrorText(err))
	}
	defer connection.Close(context.Background())
	var version string
	if err := connection.QueryRow(connectCtx, "SHOW server_version").Scan(&version); err != nil {
		return "", fmt.Errorf("%s", databaseErrorText(err))
	}
	var number int
	if err := connection.QueryRow(connectCtx, "SHOW server_version_num").Scan(&number); err != nil {
		return version, nil
	}
	if number < 120000 {
		return version, fmt.Errorf("需要 PostgreSQL 12 及以上，当前为 %s", version)
	}
	return version, nil
}

// EnsureDatabase creates the target database when it does not exist. The
// connection must be allowed to connect to the maintenance database.
func EnsureDatabase(ctx context.Context, databaseURL string) error {
	if strings.TrimSpace(databaseURL) == "" {
		return fmt.Errorf("请填写 PostgreSQL 连接串")
	}
	config, err := pgx.ParseConfig(databaseURL)
	if err != nil {
		return fmt.Errorf("%s", databaseErrorText(err))
	}
	if config.Database == "" {
		return nil
	}
	ensureCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()

	connection, err := pgx.ConnectConfig(ensureCtx, config)
	if err == nil {
		return connection.Close(context.Background())
	}
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) || pgErr.Code != "3D000" {
		return fmt.Errorf("%s", databaseErrorText(err))
	}

	maintenance := config.Copy()
	maintenance.Database = "postgres"
	admin, err := pgx.ConnectConfig(ensureCtx, maintenance)
	if err != nil {
		return fmt.Errorf("%s", databaseErrorText(err))
	}
	defer admin.Close(context.Background())
	if _, err := admin.Exec(ensureCtx, "CREATE DATABASE "+pgx.Identifier{config.Database}.Sanitize()); err != nil {
		var createErr *pgconn.PgError
		if errors.As(err, &createErr) && createErr.Code == "42P04" {
			return nil
		}
		return fmt.Errorf("%s", databaseErrorText(err))
	}
	return nil
}

func databaseErrorText(err error) string {
	message := err.Error()
	if utf8.ValidString(message) {
		return message
	}
	return "PostgreSQL 返回了非 UTF-8 错误文本；请将 postgresql.conf 中的 lc_messages 设置为 'C' 并重启 PostgreSQL 服务"
}
