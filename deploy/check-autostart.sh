#!/usr/bin/env bash
# 开机自启自检 —— 断电/重启后跑一次，确认聊天软件是自己起来的。
#
#   bash ~/dangerous/current/deploy/check-autostart.sh
#
# 不需要 root。任何一项 ✗ 都会让退出码非 0。
set -uo pipefail

USER_NAME="${SUDO_USER:-$USER}"
SELF_PATH="${BASH_SOURCE[0]}"
fail=0
ok()  { printf '  \033[32m✓\033[0m %s\n' "$1"; }
bad() { printf '  \033[31m✗\033[0m %s\n' "$1"; fail=$((fail + 1)); }
inf() { printf '    %s\n' "$1"; }
sec() { printf '\n\033[1m%s\033[0m\n' "$1"; }

# 非终端（比如写进文件）时去掉颜色
if [ ! -t 1 ]; then
  ok()  { printf '  [OK]   %s\n' "$1"; }
  bad() { printf '  [FAIL] %s\n' "$1"; fail=$((fail + 1)); }
  sec() { printf '\n== %s ==\n' "$1"; }
fi

boot_epoch=$(awk '/^btime /{print $2}' /proc/stat)
now_epoch=$(date +%s)
up=$((now_epoch - boot_epoch))

sec "本次开机"
inf "启动于 $(date -d "@$boot_epoch" '+%Y-%m-%d %H:%M:%S')，已运行 $((up / 60)) 分钟"
if [ "$up" -gt 7200 ]; then
  inf "⚠ 已开机超过 2 小时 —— 若你刚拔电重启，说明机器并没有真的重启过。"
fi

# ── 1. 用户常驻：user 单元能在「无人登录」时启动的前提 ──────────────
sec "1. 用户常驻（linger）"
linger=$(loginctl show-user "$USER_NAME" -p Linger --value 2>/dev/null)
if [ "$linger" = "yes" ]; then
  ok "Linger=yes"
else
  bad "Linger=${linger:-未知} —— 无人登录时用户级 systemd 不会启动，服务必挂"
  inf "修复：loginctl enable-linger $USER_NAME"
fi
if [ -e "/var/lib/systemd/linger/$USER_NAME" ]; then
  ok "持久化标记 /var/lib/systemd/linger/$USER_NAME 存在"
else
  bad "持久化标记不存在，重启后 linger 会失效"
fi

# ── 2. 依赖组件 ────────────────────────────────────────────────
sec "2. 依赖组件（系统单元）"
for u in postgresql nginx cpolar; do
  en=$(systemctl is-enabled "$u" 2>/dev/null)
  ac=$(systemctl is-active "$u" 2>/dev/null)
  if [ "$en" = "enabled" ] && [ "$ac" = "active" ]; then
    ok "$u：enabled / active"
  elif [ "$ac" = "active" ]; then
    ok "$u：active（开机开关：${en}，非 enabled）"
  else
    bad "$u：状态 ${ac:-unknown}（开机开关：${en:-unknown}）"
  fi
done

# ── 2b. 隧道自愈定时器（2026-11-10 502 事故后加）─────────────────
# cpolar 的故障形态是「进程活着、隧道断了」，systemd 的 Restart 管不到，
# 只能靠这个 timer 每 60s 从公网视角探一次。它没起来 = 下次隧道断掉没人救。
sec "2b. 隧道自愈定时器（watch-tunnel）"
if ! systemctl list-unit-files watch-tunnel.timer >/dev/null 2>&1; then
  bad "watch-tunnel.timer 未安装（隧道断了不会自愈，见 deploy/tunnel-watch.md）"
else
  en=$(systemctl is-enabled watch-tunnel.timer 2>/dev/null)
  ac=$(systemctl is-active watch-tunnel.timer 2>/dev/null)
  [ "$en" = "enabled" ] && ok "开机开关：enabled" || bad "开机开关：${en:-unknown}"
  [ "$ac" = "active" ] && ok "运行状态：active" || bad "运行状态：${ac:-unknown}"
  next=$(systemctl list-timers watch-tunnel.timer --no-pager 2>/dev/null | sed -n '2p')
  [ -n "$next" ] && inf "$(echo "$next" | tr -s ' ')"
fi
if [ -f /var/log/cpolar/watch.log ]; then
  ok "/var/log/cpolar/watch.log 存在（末尾：$(tail -1 /var/log/cpolar/watch.log | cut -c1-60)）"
else
  inf "（watch.log 还没有内容 —— 正常：只在异常时写）"
fi

# ── 3. 后端（用户单元）─────────────────────────────────────────
sec "3. 聊天软件后端（dangerous，用户单元）"
en=$(systemctl --user is-enabled dangerous 2>/dev/null)
ac=$(systemctl --user is-active dangerous 2>/dev/null)
[ "$en" = "enabled" ] && ok "开机开关：enabled" || bad "开机开关：${en:-unknown}"
[ "$ac" = "active" ] && ok "运行状态：active" || bad "运行状态：${ac:-unknown}"

started=$(systemctl --user show dangerous -p ExecMainStartTimestamp --value 2>/dev/null)
pid=$(systemctl --user show dangerous -p MainPID --value 2>/dev/null)
restarts=$(systemctl --user show dangerous -p NRestarts --value 2>/dev/null)
[ -n "$started" ] && inf "启动时刻：$started（PID $pid，累计重启 $restarts 次）"

# 启动时刻应落在「本次开机之后不久」——否则说明是手动起的，不是自启
if [ -n "$started" ]; then
  start_epoch=$(date -d "$started" +%s 2>/dev/null || echo 0)
  gap=$((start_epoch - boot_epoch))
  if [ "$start_epoch" -le 0 ]; then
    inf "（无法解析启动时刻，跳过时序判断）"
  elif [ "$gap" -lt 0 ]; then
    bad "启动时刻早于本次开机，数据异常"
  elif [ "$gap" -le 300 ]; then
    ok "开机后 ${gap}s 启动 —— 确认为开机自动拉起"
  else
    bad "开机后 ${gap}s 才启动（超过 300s），可能是手动拉起或反复重试"
  fi
fi

# ── 4. 探针 ───────────────────────────────────────────────────
sec "4. 探针"
local_hz=$(curl -s --max-time 5 http://127.0.0.1:8081/api/healthz 2>/dev/null)
if [ -n "$local_hz" ]; then
  ok "本机 8081：$local_hz"
  case "$local_hz" in
    *'"database":"up"'*) ok "数据库连接正常" ;;
    *) bad "database 不是 up" ;;
  esac
else
  bad "本机 8081 无响应"
fi

# v0.38.5：加 -f 并断言状态码 200。
# 改动前只判「curl 退出码为 0」—— 而 curl 对 4xx/5xx 也返回 0，于是
# nginx 反代到 502（后端没起来）时这一项照样打勾，正是最该报警的那种情况。
nginx_code=$(curl -s -f -o /dev/null -w '%{http_code}' --max-time 5 \
               http://127.0.0.1:8080/api/healthz 2>/dev/null || true)
[ -z "$nginx_code" ] && nginx_code=000
if [ "$nginx_code" = "200" ]; then
  ok "nginx 8080 反代可达（HTTP 200）"
else
  bad "nginx 8080 反代异常（HTTP ${nginx_code}，期望 200）"
fi

# 公网探活：本机访问自己的公网域名走 hairpin NAT，实测单次失败率 33%
# （全是 000、耗时 0.07s，与隧道死活无关），所以打 3 次且区分 502 / 000。
PUB_ORIGIN="${DANGEROUS_ORIGIN:-${TUNNEL_DOMAIN:-}}"
if [ -z "$PUB_ORIGIN" ] && [ -f "$HOME/.config/dangerous/deploy-origin" ]; then
  PUB_ORIGIN="$(head -1 "$HOME/.config/dangerous/deploy-origin" | tr -d '\r\n')"
fi
if [ -z "$PUB_ORIGIN" ]; then
  inf "⚠ 未配置部署域名（deploy-origin.sh / DANGEROUS_ORIGIN），跳过公网探活"
else
pub=""
pub_code=000
TMPHZ=/tmp/_hz.$$
for i in 1 2 3; do
  pub_code=$(curl -s -o "$TMPHZ" -w '%{http_code}' --max-time 20 \
               "${PUB_ORIGIN}/api/healthz" 2>/dev/null || echo 000)
  [ -z "$pub_code" ] && pub_code=000
  case "$pub_code" in
    200) pub=$(cat "$TMPHZ" 2>/dev/null); break ;;
    502|503|504) ;;                       # 保留：这是"隧道断"的强信号
    *) pub_code=000 ;;
  esac
  [ "$i" -lt 3 ] && sleep 2
done
rm -f "$TMPHZ"
if [ -n "$pub" ]; then
  ok "公网：$pub"
elif [ "$pub_code" = "502" ] || [ "$pub_code" = "503" ] || [ "$pub_code" = "504" ]; then
  bad "公网 ${PUB_ORIGIN} → ${pub_code} —— 入口活着但后端没连上"
else
  inf "⚠ 公网探活 3 次都没连上 ${PUB_ORIGIN}（${pub_code}）—— 可能是 hairpin 抖动，请从另一台机器复核"
fi
fi

# ── 5. 启动日志 ───────────────────────────────────────────────
# 注意：服务的 StandardOutput=journal 在用户单元下仍然写进**系统** journal，
# `journalctl --user -u dangerous` 会报 "No journal files were found"，
# 要靠 unit 里设的 SyslogIdentifier=dangerous 用 `-t` 去找。
sec "5. 本次开机的后端日志（末尾 15 行）"
journalctl -t dangerous -b --no-pager 2>/dev/null | tail -15 | sed 's/^/    /' || inf "（无日志）"

retry=$(journalctl -t dangerous -b --no-pager 2>/dev/null | grep -c 'database setup failed')
if [ "$retry" -gt 0 ]; then
  inf ""
  inf "注意：本次开机出现过 $retry 次 database setup failed，说明数据库比服务起得慢，"
  inf "      靠 Restart=always 重试接住了。功能不受影响，只是启动晚几秒。"
fi

# ── 汇总 ──────────────────────────────────────────────────────
sec "结论"
if [ "$fail" -eq 0 ]; then
  printf '  \033[32m全部通过：断电重启后聊天软件已自动运行。\033[0m\n'
  exit 0
else
  printf '  \033[31m有 %d 项不通过，见上方 [FAIL]。\033[0m\n' "$fail"
  printf '  排查顺序：linger → systemctl --user status dangerous → journalctl --user -u dangerous -b\n'
  exit 1
fi
