#!/usr/bin/env bash
# 回滚到上一个已发布版本。
# 默认 dry-run：只展示状态与建议命令，不改 Git 工作区、不碰服务器。
# 加 --switch 才交换本机 CURRENT/PREVIOUS 指针。
# 加 --allow-legacy 放行 v0.38.5 之前不带 bin/ 与 web/dist/ 的旧快照（不推荐）。
set -euo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
cd "$ROOT"

SWITCH=0
ALLOW_LEGACY=0
for arg in "$@"; do
  case "$arg" in
    --switch) SWITCH=1 ;;
    --allow-legacy) ALLOW_LEGACY=1 ;;
    *)
      echo "未知参数：${arg}（可用：--switch / --allow-legacy）" >&2
      exit 2
      ;;
  esac
done

CUR="$(cat releases/CURRENT 2>/dev/null || true)"
PREV="$(cat releases/PREVIOUS 2>/dev/null || true)"

echo "当前版本  : ${CUR:-（未发布）}"
echo "上一版本  : ${PREV:-（无，基线）}"
echo

if [[ -z "$PREV" ]]; then
  echo "没有上一版可回滚。发布第二个版本后，PREVIOUS 才会指向本版快照。" >&2
  exit 1
fi

# 回滚前必须确认上一快照完好
if [[ "$ALLOW_LEGACY" == "1" ]]; then
  bash "$ROOT/deploy/verify-release.sh" "$PREV" --allow-legacy >/dev/null
else
  bash "$ROOT/deploy/verify-release.sh" "$PREV" >/dev/null
fi
echo "✓ 上一版快照完整性校验通过"

# ── 切软链之前必须确认「上一份快照真的跑得起来」────────────────────
#
# 回滚是**故障时刻**的动作：人在那时候最急、最容易盲切。而旧快照只要缺
# bin/dangerous-server-<arch> 或 web/dist/index.html，切过去的结果就是
# 「服务起不来 + 页面白屏」—— 故障从「新版本有问题」升级成「彻底不可用」。
# 所以这里先判文件，不满足就打印原因并退出，绝不盲切。
#
# 与 verify-release.sh 用的是同一组三项检查（那里还查 SHA256SUMS），
# 这里再查一遍是刻意的：本脚本可能被单独调用，也可能 PREV 指向的是
# 一份手工搬过来的目录。
#
# 🔴 二进制名要认**两种**：带架构后缀（v0.38.5 起新快照是
#    bin/dangerous-server-<arch>）与不带后缀（历史快照、以及 systemd 的
#    ExecStart 实际指向的 bin/dangerous-server）。只认带后缀的那种，会让
#    「v0.38.5 上线后第一次回滚」被脚本自己拦住 —— 而那时人正在故障现场。
ARCH="$(uname -m)"
case "$ARCH" in
  arm64 | aarch64) ARCH="arm64" ;;
  x86_64 | amd64) ARCH="amd64" ;;
esac
PREV_DIST="$PREV/web/dist/index.html"
PREV_BIN=""
PREV_BIN_NAME=""
if [[ -f "$PREV/bin/dangerous-server-${ARCH}" ]]; then
  PREV_BIN="$PREV/bin/dangerous-server-${ARCH}"
  PREV_BIN_NAME="bin/dangerous-server-${ARCH}"
elif [[ -f "$PREV/bin/dangerous-server" ]]; then
  PREV_BIN="$PREV/bin/dangerous-server"
  PREV_BIN_NAME="bin/dangerous-server（无架构后缀）"
fi
if [[ -n "$PREV_BIN" && -f "$PREV_DIST" ]]; then
  echo "✓ 上一版快照可运行产物齐全（${PREV_BIN_NAME} + web/dist/index.html）"
elif [[ "$ALLOW_LEGACY" == "1" ]]; then
  echo "⚠ 上一版快照缺少可运行产物（--allow-legacy 已放行）" >&2
  [[ -n "$PREV_BIN" ]] || echo "  缺：$PREV/bin/dangerous-server-${ARCH} 或 $PREV/bin/dangerous-server" >&2
  [[ -f "$PREV_DIST" ]] || echo "  缺：$PREV_DIST" >&2
  echo "  切过去之前必须在目标机自行构建（见 DEPLOY.md 第 4 步）" >&2
else
  echo "✗ 不能回滚到 $PREV —— 这份快照不自包含，切过去服务起不来 / 页面白屏：" >&2
  [[ -n "$PREV_BIN" ]] || echo "  缺：$PREV/bin/dangerous-server-${ARCH}（本机架构 ${ARCH}）或无后缀的 dangerous-server" >&2
  [[ -f "$PREV_DIST" ]] || echo "  缺：$PREV_DIST" >&2
  echo "  处理办法：先在上一份快照里构建出这两份产物（cd server && go build；cd web && npm run build），" >&2
  echo "  或换一个确实含产物的快照；确实要用旧快照可加 --allow-legacy（不推荐）。" >&2
  exit 1
fi
echo

PREV_TAG="$(basename "$PREV" | sed -E 's/_[0-9]{8}_[0-9]{6}$//')"

if [[ "$SWITCH" == "1" ]]; then
  printf '%s\n' "$PREV" > releases/CURRENT
  printf '%s\n' "$CUR" > releases/PREVIOUS
  echo "✓ 已交换 CURRENT/PREVIOUS（仅本机指针）"
  echo "  CURRENT  = $(cat releases/CURRENT)"
  echo "  PREVIOUS = $(cat releases/PREVIOUS)"
  echo "  代码工作区未改动；正式回退请另走 ROLLBACK.md 路径 A。"
  exit 0
fi

echo "── dry-run，以下命令可自行执行 ──────────────────────────"
echo "# 路径 A · 代码回到上一 tag（detached HEAD）"
echo "git checkout $PREV_TAG"
echo
echo "# 路径 B · 服务器切回上一份快照（最常用）"
echo "./deploy/sync-to-server.sh user@host /opt/dangerous/releases/$(basename "$PREV") \"$PREV\""
REMOTE="/opt/dangerous/releases/$(basename "$PREV")"
echo "ssh user@host '{ test -f ${REMOTE}/bin/dangerous-server-${ARCH} || test -f ${REMOTE}/bin/dangerous-server; } && test -f ${REMOTE}/web/dist/index.html && ln -sfn ${REMOTE} /opt/dangerous/current && sudo systemctl restart dangerous'"
echo "  ^ 软链前面那两个 test 不是装饰：服务器上没产物时它不会切，也就不会把「新版本有问题」变成「彻底起不来」。"
echo
echo "# 路径 C · 只切本机指针"
echo "./deploy/rollback.sh --switch"
echo
echo "⚠️ 数据层不可自动降级，见 ROLLBACK.md「数据层」一节。"
