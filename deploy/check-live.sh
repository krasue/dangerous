#!/usr/bin/env bash
# 部署后自检（服务器上跑）。五个断言，任一红就说明这次上线不完整。
#
# 存在的理由（2026-11-10 真事故）：v0.27.0 是「服务端改动、前端零改动」的版本，
# 部署时只在快照里编译了二进制、忘了把 web/dist 一起带进 release 目录。
# 结果：healthz 一路绿灯（它只证明进程活着），而 nginx 的 root 指向
# current/web/dist —— 整个站点 404 了十几分钟，直到下一次验收才发现。
#
# 教训：**「进程活着」和「用户能用」是两件事**，而 healthz 只回答前者。
#
# 用法：./check-live.sh [部署根目录] [后端端口]
#   默认 $HOME/dangerous 8081
set -uo pipefail

ROOT="${1:-$HOME/dangerous}"
PORT="${2:-8081}"
FAIL=0

ok()   { printf '  ✓ %s\n' "$1"; }
bad()  { printf '  🔴 %s\n' "$1"; FAIL=1; }

echo "=== 部署自检：${ROOT} ==="

# 1. current 软链必须存在且指向一个真实目录
if [ -L "$ROOT/current" ] && [ -d "$ROOT/current" ]; then
  TARGET="$(readlink "$ROOT/current")"
  ok "current → $(basename "$TARGET")"
else
  bad "current 不是软链或指向不存在的目录（回滚就是改这条链接，它坏了就没退路）"
  TARGET=""
fi

# 2. 前端产物必须在。dist 不进 Git、不由 make-release.sh 生成，
#    它只能来自「上一版拷过来」或「本机 npm run build」——最容易被忘。
if [ -n "$TARGET" ] && [ -f "$ROOT/current/web/dist/index.html" ]; then
  N=$(find "$ROOT/current/web/dist" -type f | wc -l | tr -d ' ')
  ok "web/dist 存在（${N} 个文件）"
else
  bad "current/web/dist/index.html 不存在 —— nginx 的 root 正指着这个目录"
fi

# 3. 后端健康检查
BODY="$(curl -fsS -m 5 "http://127.0.0.1:${PORT}/healthz" 2>/dev/null || true)"
if [ -n "$BODY" ]; then
  ok "healthz：${BODY}"
else
  bad "healthz 不通（http://127.0.0.1:${PORT}/healthz）"
fi

# 4. 版本号三处一致：VERSION 文件、健康检查、env。
#    🔴 healthz 的 version 取自 DANGEROUS_VERSION 环境变量，**不是二进制自带**，
#    所以它能证明「配置改了」，不能证明「二进制换了」。半新半旧时它照样绿灯。
FILE_V="$(tr -d '[:space:]' < "$ROOT/current/VERSION" 2>/dev/null || echo '?')"
HEALTH_V="$(printf '%s' "$BODY" | sed -n 's/.*"version":"\([^"]*\)".*/\1/p')"
if [ "$FILE_V" = "$HEALTH_V" ]; then
  ok "版本一致：${FILE_V}"
else
  bad "版本不一致：VERSION=${FILE_V} / healthz=${HEALTH_V}（多半是 env 里的 DANGEROUS_VERSION 没跟着改）"
fi

# 5. 前端首页真的能取到（走 nginx，不走后端）
CODE="$(curl -s -o /dev/null -w '%{http_code}' -m 5 http://127.0.0.1:8080/ 2>/dev/null || echo 000)"
if [ "$CODE" = "200" ]; then
  ok "首页 200"
else
  bad "首页 HTTP ${CODE} —— nginx 的 root 没有文件，用户看到的是 404"
fi

echo
if [ "$FAIL" -ne 0 ]; then
  echo "自检未通过：这次上线不完整，别对外宣布完成。"
  exit 1
fi
echo "自检通过。"
