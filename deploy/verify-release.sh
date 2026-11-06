#!/usr/bin/env bash
# 校验一份 release 快照：文件完整性 + 元信息 + 无凭据泄露。
# 用法: ./deploy/verify-release.sh [快照目录]   （缺省取 releases/CURRENT）
set -euo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
cd "$ROOT"

SNAP="${1:-}"
if [[ -z "$SNAP" && -f releases/CURRENT ]]; then
  SNAP="$(cat releases/CURRENT)"
fi
if [[ -z "$SNAP" || ! -d "$SNAP" ]]; then
  echo "用法: verify-release.sh <快照目录>（默认取 releases/CURRENT）" >&2
  exit 1
fi
if [[ ! -f "$SNAP/MANIFEST.json" || ! -f "$SNAP/SHA256SUMS" || ! -f "$SNAP/DEPLOY.md" ]]; then
  echo "快照缺少 MANIFEST.json / SHA256SUMS / DEPLOY.md" >&2
  exit 1
fi

# 自包含检查：只对声明了 dependency_locks 的快照启用，v0.1.x 旧快照仍可校验/回滚。
if grep -q '"dependency_locks"' "$SNAP/MANIFEST.json"; then
  for f in VERSION CHANGELOG.md server/go.mod server/go.sum server/vendor/modules.txt web/package-lock.json; do
    if [[ ! -f "$SNAP/$f" ]]; then
      echo "快照缺少自包含必需文件：$f" >&2
      exit 1
    fi
  done
  MIG_SQL="$(find "$SNAP/server/internal/store/migrations" -maxdepth 1 -type f -name '*.sql' -print -quit 2>/dev/null || true)"
  if [[ -z "$MIG_SQL" ]]; then
    echo "快照缺少数据库迁移 SQL" >&2
    exit 1
  fi
fi

(
  cd "$SNAP"
  if command -v sha256sum >/dev/null 2>&1; then
    sha256sum -c SHA256SUMS
  else
    shasum -a 256 -c SHA256SUMS
  fi
) >/dev/null

LEAK="$(find "$SNAP" -type f \( \
  -name '.env' -o -name '*.env' -o -name '*.key' -o -name '*.pem' -o -name '*.p12' \
  \) ! -name '*.example' -print)"
if [[ -n "$LEAK" ]]; then
  echo "⚠️ 快照含疑似凭据文件，禁止部署：" >&2
  echo "$LEAK" >&2
  exit 1
fi

echo "✓ 校验通过：$SNAP"
grep -E '"(version|tag|commit|created_at)"' "$SNAP/MANIFEST.json" || true
