#!/usr/bin/env bash
# 启动图形化部署界面：在浏览器中完成环境检查、选项填写与部署。
set -euo pipefail

DIR="$(cd "$(dirname "$0")" && pwd)"
ROOT="$(cd "$DIR/.." && pwd)"
BIN="$ROOT/bin/atrium-install"

if [ ! -x "$BIN" ]; then
  command -v go >/dev/null 2>&1 || { echo "缺少 bin/atrium-install 与 Go 工具链；请先执行 make build-installer" >&2; exit 1; }
  echo "构建安装界面…"
  (cd "$ROOT" && go build -o "$BIN" ./cmd/atrium-install)
fi

exec "$BIN" --deploy-dir "$DIR" --target docker "$@"
