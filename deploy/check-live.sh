#!/usr/bin/env bash
# 部署后自检（服务器上跑）。六个断言，前五个任一红就说明这次上线不完整。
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

# 6. 公网隧道（2026-11-10 15:15 事故后加）。
#
# 🔴 这一条**只警告、不计失败**，理由要说清：
# 隧道是独立于本次部署的外部依赖，它可能在部署前就已经断了
# （cpolar 的故障形态是「进程活着、隧道断了」，systemd 的 Restart 管不到）。
# 把它算进失败会让「部署是否完整」这个判据被一个不相干的故障污染，
# 久而久之大家就学会"红了也照发"。
#
# 但它必须出现在这里：让部署的人当场知道「本机全绿、对外仍不通」这件事存在。
#
# 🔴 探测要连打 3 次，并且把 502/503/504 与 000 分开说 —— 因为在服务器上
# 访问自己的公网域名走的是 hairpin NAT，实测单次失败率 33%（全部是 000、
# 耗时 0.07s，与隧道死活无关）。若把 000 当成"隧道断了"，这条检查会随机
# 报红，把「部署是否完整」的判据变成掷骰子。
TUNNEL="${TUNNEL_DOMAIN:-https://<N0_PUBLIC_HOST>}"
TCODE=000
for _i in 1 2 3; do
  _c="$(curl -s -o /dev/null -w '%{http_code}' -m 12 "$TUNNEL/healthz" 2>/dev/null || echo 000)"
  [ -z "$_c" ] && _c=000
  case "$_c" in
    200) TCODE=200; break ;;
    502|503|504) TCODE=$_c ;;
    *) [ "$TCODE" = "000" ] && TCODE=$_c ;;
  esac
  [ "$_i" -lt 3 ] && sleep 2
done
if [ "$TCODE" = "200" ]; then
  ok "公网 ${TUNNEL} 200"
elif [ "$TCODE" = "502" ] || [ "$TCODE" = "503" ] || [ "$TCODE" = "504" ]; then
  printf '  ⚠️  公网 %s → %s（边缘活着、隧道没连上：本机全绿但对外不通）\n' "$TUNNEL" "$TCODE"
  printf '      ⇒ 这是用户看到的那种 502。自愈巡检每 60s 一轮，连续 2 轮 502 会重启 cpolar\n'
  printf '      ⇒ 手动恢复：sudo systemctl restart cpolar（约 6–30 秒隧道重建）\n'
  printf '      ⇒ 现场：tail -20 /var/log/cpolar/watch.log\n'
else
  printf '  ⚠️  公网 %s → %s（连 cpolar 边缘都没连上）\n' "$TUNNEL" "$TCODE"
  printf '      ⇒ 这台机器访问自己的公网域名走 hairpin NAT，单次失败率约 33%，多半是假警报\n'
  printf '      ⇒ 请从另一台机器复核一次；若那边也连不上，再查本机出网与 cpolar 服务状态\n'
fi

echo
if [ "$FAIL" -ne 0 ]; then
  echo "自检未通过：这次上线不完整，别对外宣布完成。"
  exit 1
fi
echo "自检通过。"
