#!/bin/bash
# 隧道自愈巡检（2026-11-10 加，同日第二版）。
#
# 为什么需要它：cpolar 的故障形态是「进程活着、隧道断了」。
# 2026-11-10 15:15 那次，日志里 `tunnel server control recovering from failure EOF`
# 反复重试 43 次仍未恢复，而进程从 11-07 起就没退出过 ——
# systemd 的 `Restart=on-failure` 对此完全无效（它只看进程退出码）。
# 结果是对外 502，本机 8080/8081 全绿，没有任何一处会告警。
#
# 判据必须是**公网视角**：本机 curl 127.0.0.1:8080 永远 200，测不出隧道死活。
#
# ── 第二版为什么要改判据（2026-11-10 15:32 实测）────────────────────
# 第一版把所有非 200 都算失败、连续 2 轮就重启。上线几分钟后就在 15:25:09
# 重启了一次，而那次隧道其实没坏 —— 它重启后 6 秒就 Tunnel established，
# 日志里也没有对应的断线。根因是**探测点自己不可靠**：
#
#   在同一台 Pi 上连续打自己的公网域名 30 次，10 次拿不到响应（33%），
#   全部是 `000` 且耗时只有 0.07 秒 —— 这是 hairpin NAT（内网访问自己的
#   公网入口）在连接层直接失败，跟隧道死活无关。同一时刻从 Mac 打 12/12
#   全 200、根路径 6/6 全 200。
#
#   33% 的单次失败率下，「连续 2 轮失败」这几分钟内就会凑齐，等于装了个
#   定时炸弹：网络好的时候反复重启 cpolar，每次导致真实用户断 6–30 秒。
#
# 所以判据按**故障含义**拆开，而不是按"不是 200 就算坏"：
#
#   502/503/504 = cpolar 边缘活着、但它连不到本机隧道
#                → 这是用户看到的那一种，**重启本地客户端确实能修**
#   000/timeout = 连 cpolar 边缘都没连上（hairpin、本地网络、云端故障）
#                → 重启本地进程修不了它，**不该动手**
#
# 并且单轮内探 3 次（间隔 2s），任意一次 200 即判健康 —— 单次抖动不该计数。
#
# 节奏：每 60 秒一轮。502 连续 2 轮 → 重启；纯连接层失败要连续 15 轮
# （≈15 分钟，33% 抖动下几乎不可能凑齐）才兜底重启一次，防止"云端静默死掉
# 却一直返回 000"这种边角情况被永久忽略。重启后 5 分钟内不再重启。
#
# 日志：/var/log/cpolar/watch.log（系统 journal 里也有，因为 unit 是 oneshot）
set -u

DOMAIN="${TUNNEL_DOMAIN:-${DANGEROUS_ORIGIN:-}}"
if [ -z "$DOMAIN" ] && [ -f "$HOME/.config/dangerous/deploy-origin" ]; then
  DOMAIN="$(head -1 "$HOME/.config/dangerous/deploy-origin" | tr -d '\r\n')"
fi
if [ -z "$DOMAIN" ]; then
  echo "未配置部署域名（TUNNEL_DOMAIN / DANGEROUS_ORIGIN / deploy-origin.sh），退出巡检" >&2
  exit 2
fi
STATE=/run/watch-tunnel.state          # 内容 "<502连续轮数> <连接层连续轮数>"
LAST=/run/watch-tunnel.lastrestart
LOG=/var/log/cpolar/watch.log
COOLDOWN=300
F502_THRESHOLD=2
FNET_THRESHOLD=15
PROBE_ATTEMPTS=3

mkdir -p "$(dirname "$LOG")" 2>/dev/null
touch "$LOG" 2>/dev/null
log() { echo "$(date -Is) $*" >> "$LOG" 2>/dev/null; }

# 探一轮：最多 PROBE_ATTEMPTS 次，任意一次 200 立刻返回 0（并写回 K_CODE=200）。
# 全部失败时 K_CODE 取**最有信息量**的那个：出现 5xx 就报 5xx，
# 否则报最后一个（通常是 000）。这样"边缘活着但隧道断"不会被 000 掩盖。
probe() {
  local i code best=000
  for i in $(seq "$PROBE_ATTEMPTS"); do
    code=$(curl -s -o /dev/null -w '%{http_code}' -m 10 "$DOMAIN/healthz" 2>/dev/null)
    [ -z "$code" ] && code=000
    if [ "$code" = "200" ]; then K_CODE=200; return 0; fi
    case "$code" in
      502|503|504) best=$code ;;
      *) [ "$best" = "000" ] && best=$code ;;
    esac
    [ "$i" -lt "$PROBE_ATTEMPTS" ] && sleep 2
  done
  K_CODE=$best
  return 1
}

read_state() {
  f502=0; fnet=0
  if [ -f "$STATE" ]; then
    read -r f502 fnet < "$STATE" 2>/dev/null || { f502=0; fnet=0; }
  fi
  case "$f502" in ''|*[!0-9]*) f502=0 ;; esac
  case "$fnet" in ''|*[!0-9]*) fnet=0 ;; esac
}
write_state() { echo "$f502 $fnet" > "$STATE" 2>/dev/null; }

if probe; then
  [ -f "$STATE" ] && rm -f "$STATE"
  exit 0
fi

read_state
if [ "$K_CODE" = "502" ] || [ "$K_CODE" = "503" ] || [ "$K_CODE" = "504" ]; then
  f502=$((f502 + 1)); fnet=0
  log "公网 ${K_CODE}（边缘活着、隧道没连上，连续第 ${f502} 轮）$DOMAIN/healthz"
  need_restart=0
  [ "$f502" -ge "$F502_THRESHOLD" ] && need_restart=1
else
  fnet=$((fnet + 1)); f502=0
  log "连不上 cpolar 边缘 ${K_CODE}（连续第 ${fnet} 轮）—— 重启本地客户端修不了这类故障，先不动手"
  need_restart=0
  [ "$fnet" -ge "$FNET_THRESHOLD" ] && need_restart=1
fi
write_state

[ "$need_restart" -eq 1 ] || exit 0

# 冷却：上一个重启戳在 COOLDOWN 秒内就只记录不动手，
# 否则 cpolar 云端长时间故障时会变成"每两分钟重启一次"的自我骚扰。
now=$(date +%s)
last=0
[ -f "$LAST" ] && last=$(cat "$LAST" 2>/dev/null || echo 0)
case "$last" in ''|*[!0-9]*) last=0 ;; esac
if [ $((now - last)) -lt "$COOLDOWN" ]; then
  log "冷却中（还剩 $((COOLDOWN - now + last))s），跳过本次重启"
  exit 0
fi

log "连续失败达阈值（502 连续 ${f502} 轮 / 连接层连续 ${fnet} 轮）→ 重启 cpolar"
echo "$now" > "$LAST" 2>/dev/null
systemctl restart cpolar >/dev/null 2>&1

# 等隧道重建。实测 `Tunnel established` 大约 10–20 秒出现，给 30 秒再判。
sleep 30
if probe; then
  log "重启后已恢复"
  rm -f "$STATE"
else
  log "重启后仍未恢复（${K_CODE}）。若持续 502 请查 authtoken 与云端隧道状态；若持续 000 请查本机出网"
fi
