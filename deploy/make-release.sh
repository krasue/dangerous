#!/usr/bin/env bash
# 生成一次「可独立部署」的版本快照，并打 annotated Git tag。
# 用法: ./deploy/make-release.sh v0.2.0
#
# 前置：VERSION 与 CHANGELOG.md 已更新并提交、工作区干净。
# 产物：releases/<tag>_<时间戳>/，并维护 CURRENT / PREVIOUS 指针。
set -euo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
cd "$ROOT"

VERSION="${1:-}"
if [[ -z "$VERSION" ]]; then
  echo "用法: make-release.sh <vX.Y.Z>" >&2
  exit 1
fi
if [[ ! "$VERSION" =~ ^v[0-9]+\.[0-9]+\.[0-9]+$ ]]; then
  echo "版本号格式须为 vX.Y.Z" >&2
  exit 1
fi

FILE_VERSION="$(tr -d '[:space:]' < VERSION)"
if [[ "$FILE_VERSION" != "$VERSION" ]]; then
  echo "VERSION 文件($FILE_VERSION) 与参数 $VERSION 不一致；请先更新 VERSION 与 CHANGELOG.md 并提交" >&2
  exit 1
fi
if ! grep -q "## $VERSION" CHANGELOG.md; then
  echo "CHANGELOG.md 缺少 '## $VERSION' 一节" >&2
  exit 1
fi
if [[ -n "$(git status --porcelain)" ]]; then
  echo "工作区有未提交改动，请先提交：" >&2
  git status --short >&2
  exit 1
fi
if git rev-parse -q --verify "refs/tags/$VERSION" >/dev/null; then
  echo "tag $VERSION 已存在，请勿重复发布" >&2
  exit 1
fi

git tag -a "$VERSION" -m "release $VERSION"
COMMIT="$(git rev-parse --short HEAD)"
STAMP="$(date +%Y%m%d_%H%M%S)"
SNAP="releases/${VERSION}_${STAMP}"
SNAP_NAME="$(basename "$SNAP")"
mkdir -p "$SNAP"

# 从 tag 导出纯净源码：不含 .git、node_modules、本地配置、releases/
git archive --format=tar "$VERSION" | tar -x -f - -C "$SNAP"

CREATED="$(date -u +%Y-%m-%dT%H:%M:%SZ)"
# 最新迁移文件名写入 MANIFEST，供目标机核对数据库版本。
LATEST_MIGRATION="$(find server/internal/store/migrations -maxdepth 1 -type f -name '*.sql' -print 2>/dev/null | sed 's|.*/||' | LC_ALL=C sort | tail -1)"
if [[ -z "${LATEST_MIGRATION}" ]]; then
  LATEST_MIGRATION="none"
fi
# 🔴 macOS bash 3.2 坑：heredoc 里变量紧跟中文标点（如 $VERSION。）时，
#    多字节字符会被吞进变量名导致 unbound variable。所有变量一律用 ${} 包裹。
cat > "$SNAP/MANIFEST.json" <<EOF
{
  "project": "dangerous",
  "version": "${VERSION}",
  "tag": "${VERSION}",
  "commit": "${COMMIT}",
  "created_at": "${CREATED}",
  "source": "git archive ${VERSION}",
  "latest_migration": "${LATEST_MIGRATION}",
  "dependency_locks": ["server/go.sum", "server/vendor/modules.txt", "web/package-lock.json"],
  "contents": "source + vendored Go deps + dependency locks + migrations + config templates + deploy scripts",
  "credentials": "none; inject via environment variables on the target host"
}
EOF

cat > "$SNAP/DEPLOY.md" <<EOF
# ${VERSION} 部署说明

快照目录：${SNAP_NAME}
生成时间：${CREATED}
来源：git tag ${VERSION} @ ${COMMIT}

## 步骤
1. 校验：./deploy/verify-release.sh <本快照目录>
2. 同步：./deploy/sync-to-server.sh user@host /opt/dangerous/releases/${SNAP_NAME} <本快照目录>
3. 配置：按 deploy/config/*.example 在目标机生成真实配置（/etc/dangerous/server.env，权限 600）；
   凭据由环境变量注入，不随快照分发。
4. 构建（vendor 已随快照，无需外网）：后端 mkdir -p bin && (cd server && go build -mod=vendor -o ../bin/dangerous-server ./cmd/dangerous-server)；
   前端 (cd web && npm ci && npm run build)。服务启动时自动执行数据库迁移。
5. 切换：ln -sfn /opt/dangerous/releases/${SNAP_NAME} /opt/dangerous/current && sudo systemctl restart dangerous
6. 验收：curl -fsS http://127.0.0.1:8081/healthz 返回的 version 应为 ${VERSION}。

## 回滚
见仓库 ROLLBACK.md 路径 B；上一版快照由 releases/PREVIOUS 指向。
切换软链 + 重启即可回退，不删除旧快照。
EOF

# 全量 SHA256 清单（兼容 macOS shasum 与 Linux sha256sum）
(
  cd "$SNAP"
  find . -type f ! -name SHA256SUMS | sed 's|^\./||' | LC_ALL=C sort | while IFS= read -r f; do
    if command -v sha256sum >/dev/null 2>&1; then
      sha256sum "$f"
    else
      shasum -a 256 "$f"
    fi
  done
) > "$SNAP/SHA256SUMS"

# 指针：旧 CURRENT 降级为 PREVIOUS，新快照成为 CURRENT
if [[ -f releases/CURRENT ]]; then
  cp releases/CURRENT releases/PREVIOUS
fi
printf '%s\n' "$SNAP" > releases/CURRENT

echo "✓ tag    $VERSION @ $COMMIT"
echo "✓ 快照   $SNAP （$(find "$SNAP" -type f | wc -l | tr -d ' ') 个文件）"
echo "  CURRENT  = $(cat releases/CURRENT)"
echo "  PREVIOUS = $(cat releases/PREVIOUS 2>/dev/null || echo '(无，这是基线版本)')"
echo "下一步：./deploy/verify-release.sh \"$SNAP\""
