#!/usr/bin/env bash
# 部署域名唯一真源管理工具（部署机上跑，不把任何具体域名写进仓库）。
#
# 为什么需要它：API_BASE（写进联邦清单）、VAPID_SUBJECT（Web Push 联系地址）、
# 运维探活域名必须跟着同一个部署入口变；散落在多处手改必然出现「清单还指着旧域名」
# 这种半切换故障。本脚本把三处收敛成一条命令，并留备份。
#
# 用法：
#   bash deploy/deploy-origin.sh show                 # 显示主部署域名与相关 env 键
#   bash deploy/deploy-origin.sh set https://chat.example.com
#   DANGEROUS_ORIGIN=https://chat.example.com bash deploy/deploy-origin.sh set
#   bash deploy/deploy-origin.sh list                 # 列出主入口 + 全部备用入口
#   bash deploy/deploy-origin.sh add https://alt.example.com   # 增加一个备用访问入口
#   bash deploy/deploy-origin.sh rm  https://alt.example.com   # 移除一个备用访问入口
#   bash deploy/deploy-origin.sh check                # 逐个探测所有入口的 /healthz
#
# 主入口写入 DANGEROUS_API_BASE / DANGEROUS_VAPID_SUBJECT 与联邦清单；
# 备用入口只是指向同一后端的另一个公网域名，不改变服务端配置，也不写进源码。
#
# 可选环境变量：
#   DANGEROUS_ORIGIN     主入口 origin（优先于本机记录文件）
#   DANGEROUS_SERVER_ENV server.env 路径（默认 ~/.config/dangerous/server.env）
#   DANGEROUS_ORIGIN_FILE 主入口记录文件路径（默认 ~/.config/dangerous/deploy-origin）
#   DANGEROUS_ORIGIN_LIST_FILE 多入口清单路径（默认 ~/.config/dangerous/deploy-origins）
#
# 🔴 本脚本只改域名类键，绝不读取/打印/改写任何密钥；改完需重启服务才生效。
set -euo pipefail

ENV_FILE="${DANGEROUS_SERVER_ENV:-$HOME/.config/dangerous/server.env}"
ORIGIN_FILE="${DANGEROUS_ORIGIN_FILE:-$HOME/.config/dangerous/deploy-origin}"
ORIGIN_LIST_FILE="${DANGEROUS_ORIGIN_LIST_FILE:-$HOME/.config/dangerous/deploy-origins}"
ACTION="${1:-show}"

read_origin() {
  if [ -n "${DANGEROUS_ORIGIN:-}" ]; then
    printf '%s' "$DANGEROUS_ORIGIN" | sed 's#/*$##'
    return
  fi
  if [ -f "$ORIGIN_FILE" ]; then
    head -1 "$ORIGIN_FILE" | tr -d '\r\n' | sed 's#/*$##'
    return
  fi
  # 最后从 server.env 读，避免首次使用时没有记录文件。
  if [ -f "$ENV_FILE" ]; then
    grep -m1 '^DANGEROUS_API_BASE=' "$ENV_FILE" | cut -d= -f2- | tr -d '\r\n' | sed 's#/*$##' || true
  fi
}

validate_origin() {
  local o="$1"
  if ! printf '%s' "$o" | grep -qE '^https?://[^[:space:]/]+$'; then
    echo "错误：部署域名必须是裸 origin（http(s)://host[:port]，无路径）：$o" >&2
    exit 2
  fi
}

upset() {
  # upset KEY VALUE FILE —— 精确替换单行，不存在则追加；不动其它任何行。
  local key="$1" val="$2" file="$3"
  if grep -q "^${key}=" "$file"; then
    python3 - "$file" "$key" "$val" <<'PY'
import sys
p, key, val = sys.argv[1], sys.argv[2], sys.argv[3]
lines = open(p, 'r', encoding='utf-8').read().splitlines()
out = []
done = False
for line in lines:
    if line.startswith(key + '='):
        if not done:
            out.append(key + '=' + val)
            done = True
        continue
    out.append(line)
open(p, 'w', encoding='utf-8').write('\n'.join(out) + '\n')
PY
  else
    printf '%s=%s\n' "$key" "$val" >> "$file"
  fi
}

normalize_origin() {
  printf '%s' "$1" | tr -d '\r\n' | sed 's#/*$##'
}

sanitize_list_file() {
  # 保证清单首行是主入口，其余为去重后的备用入口。
  local primary="$1" tmp
  tmp="$(mktemp)"
  printf '%s\n' "$primary" > "$tmp"
  if [ -f "$ORIGIN_LIST_FILE" ]; then
    local line
    while IFS= read -r line; do
      line="$(normalize_origin "$line")"
      [ -z "$line" ] && continue
      [ "$line" = "$primary" ] && continue
      grep -qxF "$line" "$tmp" || printf '%s\n' "$line" >> "$tmp"
    done < "$ORIGIN_LIST_FILE"
  fi
  mkdir -p "$(dirname "$ORIGIN_LIST_FILE")"
  mv "$tmp" "$ORIGIN_LIST_FILE"
  chmod 600 "$ORIGIN_LIST_FILE"
}

print_list() {
  local primary="$1" line first=1
  while IFS= read -r line; do
    [ -z "$line" ] && continue
    if [ "$first" = 1 ]; then
      printf '  主入口  %s\n' "$line"
      first=0
    else
      printf '  备用    %s\n' "$line"
    fi
  done < "$ORIGIN_LIST_FILE"
}

case "$ACTION" in
  show)
    ORIGIN="$(read_origin)"
    echo "部署域名：${ORIGIN:-<未设置>}"
    echo "env 文件：$ENV_FILE"
    if [ -f "$ENV_FILE" ]; then
      grep -E '^(DANGEROUS_API_BASE|DANGEROUS_VAPID_SUBJECT)=' "$ENV_FILE" || true
    fi
    if [ -n "$ORIGIN" ] && [ -f "$ORIGIN_LIST_FILE" ]; then
      echo "访问入口清单："
      print_list "$ORIGIN"
    fi
    ;;
  set)
    # 旧主入口不看 DANGEROUS_ORIGIN 覆盖，否则换域名时会把旧主入口误留为备用。
    OLD="$(normalize_origin "$(head -1 "$ORIGIN_FILE" 2>/dev/null || true)")"
    if [ -z "$OLD" ] && [ -f "$ENV_FILE" ]; then
      OLD="$(normalize_origin "$(grep -m1 '^DANGEROUS_API_BASE=' "$ENV_FILE" | cut -d= -f2- || true)")"
    fi
    ORIGIN="$(read_origin)"
    validate_origin "$ORIGIN"
    [ -f "$ENV_FILE" ] || { echo "错误：找不到 $ENV_FILE" >&2; exit 1; }
    cp -p "$ENV_FILE" "${ENV_FILE}.bak.$(date +%Y%m%d_%H%M%S)"
    chmod 600 "$ENV_FILE"
    upset DANGEROUS_API_BASE "$ORIGIN" "$ENV_FILE"
    upset DANGEROUS_VAPID_SUBJECT "$ORIGIN" "$ENV_FILE"
    mkdir -p "$(dirname "$ORIGIN_FILE")"
    printf '%s\n' "$ORIGIN" > "$ORIGIN_FILE"
    chmod 600 "$ORIGIN_FILE"
    # 换主入口时，旧主入口不再作为备用留存（换域名通常意味着弃用旧入口）。
    if [ -n "$OLD" ] && [ "$OLD" != "$ORIGIN" ] && [ -f "$ORIGIN_LIST_FILE" ]; then
      grep -vxF "$OLD" "$ORIGIN_LIST_FILE" > "${ORIGIN_LIST_FILE}.tmp" || true
      mv "${ORIGIN_LIST_FILE}.tmp" "$ORIGIN_LIST_FILE"
    fi
    sanitize_list_file "$ORIGIN"
    echo "已把部署域名设为：$ORIGIN"
    echo "已同步 DANGEROUS_API_BASE / DANGEROUS_VAPID_SUBJECT 到 $ENV_FILE"
    echo "下一步：重启 dangerous 服务并跑 deploy/check-live.sh"
    ;;
  list)
    ORIGIN="$(read_origin)"
    [ -n "$ORIGIN" ] || { echo "错误：尚未设置主入口，先跑 set" >&2; exit 1; }
    sanitize_list_file "$ORIGIN"
    echo "访问入口清单（$ORIGIN_LIST_FILE）："
    print_list "$ORIGIN"
    ;;
  add)
    TARGET="$(normalize_origin "${2:-${DANGEROUS_ORIGIN:-}}")"
    validate_origin "$TARGET"
    ORIGIN="$(read_origin)"
    [ -n "$ORIGIN" ] || { echo "错误：尚未设置主入口，先跑 set" >&2; exit 1; }
    sanitize_list_file "$ORIGIN"
    if grep -qxF "$TARGET" "$ORIGIN_LIST_FILE"; then
      echo "入口已在清单中：$TARGET"
      exit 0
    fi
    printf '%s\n' "$TARGET" >> "$ORIGIN_LIST_FILE"
    echo "已加入备用访问入口：$TARGET"
    print_list "$ORIGIN"
    ;;
  rm)
    TARGET="$(normalize_origin "${2:-${DANGEROUS_ORIGIN:-}}")"
    validate_origin "$TARGET"
    ORIGIN="$(read_origin)"
    [ -n "$ORIGIN" ] || { echo "错误：尚未设置主入口，先跑 set" >&2; exit 1; }
    [ "$TARGET" != "$ORIGIN" ] || { echo "错误：不能移除主入口" >&2; exit 2; }
    sanitize_list_file "$ORIGIN"
    grep -vxF "$TARGET" "$ORIGIN_LIST_FILE" > "${ORIGIN_LIST_FILE}.tmp" || true
    mv "${ORIGIN_LIST_FILE}.tmp" "$ORIGIN_LIST_FILE"
    chmod 600 "$ORIGIN_LIST_FILE"
    echo "已移除备用访问入口：$TARGET"
    print_list "$ORIGIN"
    ;;
  check)
    ORIGIN="$(read_origin)"
    [ -n "$ORIGIN" ] || { echo "错误：尚未设置主入口，先跑 set" >&2; exit 1; }
    sanitize_list_file "$ORIGIN"
    while IFS= read -r o; do
      [ -z "$o" ] && continue
      code=000
      for _i in 1 2 3; do
        c="$(curl -s -o /dev/null -w '%{http_code}' -m 10 "$o/healthz" 2>/dev/null || true)"
        [ -n "$c" ] || c=000
        case "$c" in
          200) code=200; break ;;
          *) code="$c" ;;
        esac
        [ "$_i" -lt 3 ] && sleep 1
      done
      printf '  %-6s %s/healthz\n' "$code" "$o"
    done < "$ORIGIN_LIST_FILE"
    ;;
  *)
    echo "用法：$0 show | set [origin] | list | add <origin> | rm <origin> | check" >&2
    exit 2
    ;;
esac
