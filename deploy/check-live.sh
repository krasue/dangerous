#!/usr/bin/env bash
# 部署后自检（服务器上跑）。六个断言，前五个任一红就说明这次上线不完整。
# 第 4 条内部含三小项版本互校（4 / 4b / 4c），因为「版本」在这里有三对不同的东西：
# VERSION↔env、env↔二进制、前端产物↔VERSION。
#
# 存在的理由（2026-11-10 真事故）：v0.27.0 是「服务端改动、前端零改动」的版本，
# 部署时只在快照里编译了二进制、忘了把 web/dist 一起带进 release 目录。
# 结果：healthz 一路绿灯（它只证明进程活着），而 nginx 的 root 指向
# current/web/dist —— 整个站点 404 了十几分钟，直到下一次验收才发现。
#
# 教训：**「进程活着」和「用户能用」是两件事**，而 healthz 只回答前者。
#
# 用法：./check-live.sh [部署根目录] [后端端口] [nginx 端口]
#   默认 $HOME/dangerous 8081 8080
#   nginx 端口只是**首选**：该端口不通会再试 80 / 443，并打印实际应答的端口。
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

# 4b. 二进制里编进去的版本 vs env 声称的版本（v0.44.0）
#
# 🔴 第 4 条**不够**：healthz 的 version 取自 DANGEROUS_VERSION 环境变量，它证明
#    的是「server.env 改了」，不能证明「二进制换了」。半新半旧的组合（新二进制 +
#    旧 env，或旧二进制 + 新 env）在第 4 条下照样全绿。
#
#    以前这只影响页脚与 healthz 的显示；v0.44.0 起后果升级：客户端拿服务端版本与
#    前端内联的 __APP_VERSION__ 比对，不一致就弹「有新版本，点此刷新」，
#    而用户点刷新拿到的还是同一份 JS —— **横幅永远消不掉**，用户会一直以为更新失败。
#
#    所以把这条判据挡在部署这一步。
#
#    ⚠️ 「build_version 为空」有两种来源，**必须分开处理**（v0.44.0 复查时补的）：
#      (a) 本地/开发形态：跑的是 go run 或手工 go build，没有部署快照 —— 跳过；
#      (b) **部署形态**：快照里就带着后端二进制，却没有 build_version
#          ⇒ 这份二进制是裸 go build 打出来的，env↔二进制这条判据**整段失效**。
#          这恰恰是「发布时忘了走 deploy/build-backend.sh」的形态：如果这里只是
#          安静跳过，自检看起来全绿，而下一次 env 与二进制错配将无人拦截
#          （前端一切正常，用户侧的假横幅只在那时才会出现）。
#          所以 (b) 必须报红 —— 部署环节的缺陷不该靠下一次事故来发现。
VER_BODY="$(curl -fsS -m 5 "http://127.0.0.1:${PORT}/api/v1/version" 2>/dev/null || true)"
ENV_V="$(printf '%s' "$VER_BODY" | sed -n 's/.*"version":"\([^"]*\)".*/\1/p')"
BIN_V="$(printf '%s' "$VER_BODY" | sed -n 's/.*"build_version":"\([^"]*\)".*/\1/p')"
# 快照里到底有没有后端二进制（有 = 这是一次真部署，不是本地 go run）。
# 两种命名都认：sync-to-server.sh 会把 bin/dangerous-server-<arch> 软链成 bin/dangerous-server。
SNAP_BIN=""
if [ -n "$TARGET" ]; then
  if [ -f "$TARGET/bin/dangerous-server" ]; then
    SNAP_BIN="$TARGET/bin/dangerous-server"
  else
    for _b in "$TARGET"/bin/dangerous-server-*; do
      if [ -f "$_b" ]; then SNAP_BIN="$_b"; break; fi
    done
  fi
fi
if [ -z "$VER_BODY" ]; then
  bad "取不到 /api/v1/version —— env 与二进制是否错配无从核对（这条接口应当匿名可访问）"
elif [ -z "$ENV_V" ]; then
  bad "/api/v1/version 的 version 为空 —— 响应体不像预期：${VER_BODY}"
elif [ -z "$BIN_V" ] && [ -n "$SNAP_BIN" ]; then
  bad "快照里的后端二进制没有 build_version（$(basename "$SNAP_BIN")）：它不是用 deploy/build-backend.sh 构建的"
  printf '    ⇒ env↔二进制版本一致性这条判据**整段失效**：现在无法证明 server.env 与二进制是同一次发布\n'
  printf '    ⇒ 这正是「发布时忘了走 build-backend.sh」的形态，别当无事发生\n'
  printf '    ⇒ 重做：./deploy/build-backend.sh <版本> → 重打快照 → 重新部署\n'
elif [ -z "$BIN_V" ]; then
  printf '  ○ 未注入 build_version，且快照里没有后端二进制（本地 go run / 手工 go build 形态），跳过\n'
  printf '    ⇒ 正式发布请用 ./deploy/build-backend.sh 构建，否则这一条永远查不出错配\n'
elif [ "$BIN_V" = "$ENV_V" ]; then
  ok "env 与二进制版本一致：${BIN_V}"
else
  bad "env 版本=${ENV_V} ≠ 二进制里编进去的 build_version=${BIN_V}"
  printf '    ⇒ 二进制与 server.env 不是同一次发布：改了 env 没换二进制，或换了二进制没改 env\n'
  printf '    ⇒ 后果：客户端会弹一条**点刷新也消不掉**的假更新横幅（版本比对永远不等）\n'
fi

# 4c. 前端产物里的版本哨兵 meta vs VERSION 文件（v0.44.0）
#
# 🔴 第 4 条与 4b 条**都只看后端**，而「有新版本，点此刷新」这条横幅的判据在前端：
#    dist/index.html 里有一条构建期注入的
#    `<meta name="dangerous-version" content="vX.Y.Z">`，页面内联哨兵拿它和
#    /api/v1/version 比。所以这里有两种第 4/4b 拦不住的静默故障：
#
#      (a) dist 是旧的：meta=v0.43.0 而 VERSION/env 已是 v0.44.0
#          ⇒ 每个用户都看到「有新版本」，点刷新拿到的还是同一份 JS —— 横幅永远消不掉。
#             （与 4b 注释里那个后果同形，只是触发点在前端产物。）
#      (b) dist 由**旧 vite.config** 构建（版本哨兵插件是 v0.44.0 才加的）：
#          meta 根本不存在 ⇒ 哨兵读不到本地版本、静默退出 ⇒ 功能整段失效，
#          而页面上没有任何信号。deploy/check-version.sh 也抓不到它 ——
#          那个脚本只 grep `dist/assets/*.js` 里的版本常量，不看 index.html。
#
#     dist 不进 Git、靠人拷或本机 npm run build（第 2 条的注释自己写着「最容易被忘」），
#     所以这两种形态的现实概率不低。
#
# 为什么只跟 $FILE_V 比、不跟接口的 version 比：
#   三条判据合起来就够，且单条都只比「最近的那一对」，不会各自漂：
#     第 4 条   VERSION == healthz(env)
#     第 4b 条  env == 二进制 build_version
#     第 4c 条  meta == VERSION        ⇒ 传递出 meta == 接口 version（用户实际看到的那一对）
#   好处：4c **不依赖网络**，离线、后端没起也能跑（比 4b 强）。
#
# 📌 只在「dist 存在」时才判：dist 缺失由第 2 条报红，这里不重复刷红。
DEPLOY_HTML="$ROOT/current/web/dist/index.html"
# 判据的唯一实现在 deploy/check-frontend-version.sh（make-release.sh 打 tag 之前也调它）。
# 🔴 脚本目录 ≠ 部署根目录：$ROOT 是「部署根」（含 current/），这里要的是「本脚本所在
#    目录」，所以用 BASH_SOURCE 定位 —— 无论从仓库里跑还是从快照里跑都指向正确那份。
DEPLOY_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" 2>/dev/null && pwd || echo "")"
FVER_TOOL="${DEPLOY_DIR}/check-frontend-version.sh"
if [ -z "$TARGET" ] || [ ! -f "$DEPLOY_HTML" ]; then
  printf '  ○ 没有 current/web/dist/index.html（第 2 条已报红），跳过前端产物版本比对\n'
elif [ -z "$FILE_V" ] || [ "$FILE_V" = "?" ]; then
  printf '  ○ VERSION 文件不可读，无从比对前端产物版本\n'
elif [ ! -f "$FVER_TOOL" ]; then
  bad "找不到 deploy/check-frontend-version.sh —— 部署脚本目录不完整，无法校验前端产物版本"
  printf '    ⇒ 快照应当包含完整 deploy/（git archive 会带上）；缺了说明这份快照被裁剪过\n'
elif META_V="$(bash "$FVER_TOOL" "$DEPLOY_HTML" "$FILE_V" 2>/dev/null)"; then
  ok "前端哨兵 meta 与 VERSION 一致：${META_V}"
else
  FVER_RC=$?
  case "$FVER_RC" in
    3)
      bad "web/dist/index.html 里没有 dangerous-version meta —— 前端版本哨兵会静默不工作"
      printf '    ⇒ dist 是用旧 vite.config 构建的（版本哨兵插件 v0.44.0 才加），或者 dist 根本没重建\n'
      printf '    ⇒ 后果：用户永远不会被提示「有新版本」，而且没有任何报错\n'
      printf '    ⇒ 重做：(cd web && npm ci && npm run build)，再把新的 dist 打进快照\n'
      ;;
    5)
      bad "前端产物版本=${META_V} ≠ VERSION=${FILE_V}（dist 没跟着重建）"
      printf '    ⇒ 用户会看到一条**点刷新也消不掉**的「有新版本」横幅：每次都判不等，刷新后还是同一份 JS\n'
      printf '    ⇒ 重做：(cd web && npm ci && npm run build) 后重打快照\n'
      ;;
    4)
      FVER_ERR="$(bash "$FVER_TOOL" "$DEPLOY_HTML" "$FILE_V" 2>&1 >/dev/null || true)"
      bad "web/dist/index.html 里有 dangerous-version 标签，但读不到 content=\"...\""
      printf '    ⇒ 判据报的是：%s\n' "$(printf '%s' "$FVER_ERR" | head -n 1)"
      printf '    ⇒ 可能是 meta 写坏了（缺 content），也可能只是注释里的字面标签 —— grep 分不出，两种都要人工看一眼\n'
      ;;
    *)
      FVER_ERR="$(bash "$FVER_TOOL" "$DEPLOY_HTML" "$FILE_V" 2>&1 >/dev/null || true)"
      bad "前端产物自检未通过（退出码 ${FVER_RC}）：${FVER_ERR}"
      ;;
  esac
fi

# 5. 前端首页真的能取到（走 nginx，不走后端）
#
# 🔴 端口**不写死**。原来这里是 `http://127.0.0.1:8080/` —— 那是树莓派的形态
#    （cpolar 隧道 `addr: 8080`），搬到阿里云就是错的：那边 nginx 监听 80/443，
#    8080 上什么都没有。2026-11-12 第一次往阿里云发 v0.40.0 时，这一条红着，
#    而站点在 80/443 上一切正常 —— **验收脚本自己错时，红的现象与真故障同形**，
#    比漏报更费时间（要先把「是脚本错还是站点错」验一遍）。
#
#    现在的做法：显式端口优先，不通再依次试 80 / 443；但**必须把实际应答的端口
#    打出来**。静默换端口会让「nginx 没监听预期端口」这件事变得看不见 ——
#    那也是一种沉默。
NGINX_PORT="${3:-8080}"
HOME_CODE=""
HOME_AT=""
for p in "$NGINX_PORT" 80 443; do
  # 443 要 -k：本机探测走的是发行版证书链，而对外由 nginx 自己终结 TLS
  extra=""
  [ "$p" = "443" ] && extra="-k"
  c="$(curl -s $extra -o /dev/null -w '%{http_code}' -m 5 "$( [ "$p" = "443" ] && echo https || echo http )://127.0.0.1:${p}/" 2>/dev/null || echo 000)"
  [ -z "$c" ] && c=000
  if [ "$c" = "200" ]; then HOME_CODE=200; HOME_AT="$p"; break; fi
  [ -z "$HOME_CODE" ] && HOME_CODE="$c"
done
if [ "$HOME_CODE" = "200" ]; then
  if [ "$HOME_AT" = "$NGINX_PORT" ]; then
    ok "首页 200（端口 ${HOME_AT}）"
  else
    ok "首页 200（端口 ${HOME_AT}；注意：预期端口 ${NGINX_PORT} 未应答）"
  fi
else
  bad "首页 HTTP ${HOME_CODE} —— 预期端口 ${NGINX_PORT}、80、443 都没给出 200，nginx 的 root 多半没有文件，用户看到的是 404"
fi

# 5b. /dl/ 的版本清单必须真的能被**对外的那个端口**吐出来（v0.46.1 新增）。
#
# 🔴 这一条存在的理由是一次「全套自检全绿、而功能对用户完全不可用」的事故
#    （2026-11-13 v0.46.0 上线，n0 树莓派）：
#    nginx 只把 /api/、/healthz、/readyz 代理给后端，其余落进
#    `location / { try_files $uri $uri/ /index.html; }`。缺 `location ^~ /dl/` 时，
#    /dl/latest.json 被 try_files 兜到 index.html —— **状态码 200**、
#    第 5 条「首页 200」照样绿，而后端日志里一条请求都没有（请求没到后端）。
#    客户端把那整页 HTML 当版本清单解析 → 失败 → 静默降级 →
#    用户看到「暂时取不到下载地址」。**症状与「这个功能没做」完全同形。**
#
# 所以判据不能是「文件在不在」（在不在都能 200），必须是
# **「对外端口返回的 Content-Type 是不是 application/json」**。
DL_AT=""
DL_CT=""
for p in "$NGINX_PORT" 80 443; do
  extra=""
  scheme=http
  [ "$p" = "443" ] && { extra="-k"; scheme=https; }
  ct="$(curl -s $extra -o /dev/null -w '%{content_type}' -m 5 "$scheme://127.0.0.1:${p}/dl/latest.json" 2>/dev/null || echo '')"
  case "$ct" in
    application/json*) DL_AT="$p"; DL_CT="$ct"; break ;;
  esac
  [ -z "$DL_CT" ] && DL_CT="$ct"
done
if [ -n "$DL_AT" ]; then
  ok "/dl/latest.json 对外可用（端口 ${DL_AT}，application/json）"
else
  # 分清「nginx 没代理」与「后端没实现」——两者的修法完全不同。
  BCT="$(curl -s -o /dev/null -w '%{content_type}' -m 5 "http://127.0.0.1:${PORT}/dl/latest.json" 2>/dev/null || echo '')"
  case "$BCT" in
    application/json*)
      bad "/dl/latest.json 只有后端端口 ${PORT} 能吐 JSON；对外端口（${NGINX_PORT}/80/443）给的是「${DL_CT:-空}」"
      printf '      ⇒ 缺的就是一段 nginx 代理：location ^~ /dl/ → 127.0.0.1:%s\n' "$PORT"
      printf '      ⇒ 模板见 deploy/config/nginx.pi-dev.conf；改完必须 nginx -t && reload\n'
      printf '      ⇒ 不加的症状：客户端把 index.html 当清单解析 → 「暂时取不到下载地址」，状态码却是 200\n'
      ;;
    *)
      bad "/dl/latest.json 完全取不到（后端「${BCT:-空}」/ 对外「${DL_CT:-空}」）"
      printf '      ⇒ 查两件事：DANGEROUS_APK_DIR 是否配置、该目录里是否真的有 latest.json 与 apk\n'
      ;;
  esac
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
# 部署域名不硬编码：优先 TUNNEL_DOMAIN / DANGEROUS_ORIGIN，其次 deploy-origin.sh 写的记录文件。
TUNNEL="${TUNNEL_DOMAIN:-${DANGEROUS_ORIGIN:-}}"
if [ -z "$TUNNEL" ] && [ -f "$HOME/.config/dangerous/deploy-origin" ]; then
  TUNNEL="$(head -1 "$HOME/.config/dangerous/deploy-origin" | tr -d '\r\n')"
fi
if [ -z "$TUNNEL" ]; then
  printf '  ⚠️  未配置部署域名（TUNNEL_DOMAIN / DANGEROUS_ORIGIN / deploy-origin.sh），跳过公网探活\n'
else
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
  printf '      ⇒ 手动恢复入口见部署文档；不要只看 healthz 就宣布上线完成\n'
else
  printf '  ⚠️  公网 %s → %s（连不上入口）\n' "$TUNNEL" "$TCODE"
  printf '      ⇒ 这台机器访问自己的公网域名可能走 hairpin NAT，请从另一台机器复核\n'
  printf '      ⇒ 若那边也连不上，查公网入口（nginx / 反向隧道 / 边缘节点）状态\n'
fi
fi

echo
if [ "$FAIL" -ne 0 ]; then
  echo "自检未通过：这次上线不完整，别对外宣布完成。"
  exit 1
fi
echo "自检通过。"
