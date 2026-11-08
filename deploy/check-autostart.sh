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

if curl -s --max-time 5 -o /dev/null http://127.0.0.1:8080/api/healthz 2>/dev/null; then
  ok "nginx 8080 反代可达"
else
  bad "nginx 8080 不可达"
fi

pub=$(curl -s --max-time 25 https://<N0_PUBLIC_HOST>/api/healthz 2>/dev/null)
if [ -z "$pub" ]; then
  # cpolar 隧道偶有抖动，单次超时不代表挂了，隔 5 秒再试一次
  sleep 5
  pub=$(curl -s --max-time 25 https://<N0_PUBLIC_HOST>/api/healthz 2>/dev/null)
fi
if [ -n "$pub" ]; then
  ok "公网：$pub"
else
  bad "公网 healthz 两次都无响应（先看 cpolar 是否 active；Wi-Fi 也可能还没连上）"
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
