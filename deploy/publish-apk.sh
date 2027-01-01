#!/usr/bin/env bash
# 发布安卓安装包：构建 → 验签 → 从产物读真实版本 → 生成 latest.json → 落 releases 快照。
#
# 用法: ./deploy/publish-apk.sh
#
# 前置：仓库根的 VERSION 已改成这次要发的版本（形如 v0.46.0）并已提交（或至少已写入）。
#
# 产物：releases/<VERSION>_<UTC时间戳>/dl/
#         dangerous-<版本号>.apk   安装包本体
#         latest.json              版本清单（客户端唯一读的那份）
#         SHA256SUMS               上面两个文件的校验和
#
# 🔴 本脚本是 latest.json 的**唯一**生成处。这条性质是刻意设计的：
#    手工维护清单必然会漏（改了版本忘了改 size、换了包忘了换 sha256），
#    而漏掉的后果是客户端**校验失败后拒绝安装** —— 用户看到的是「下载好了但装不上」，
#    没有任何报错可查。所以除了这里，别处不许出现 latest.json 的字段名。
#
# 🔴 同样的理由，脚本对三件事做强断言而不是「打印出来给人看」：
#    签名证书指纹（换了钥匙老用户覆盖安装必失败）、产物里的真实版本号
#    （build.gradle.kts 的推导可能被手改覆盖）、以及包内 sha256 与清单一致。
set -euo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
cd "$ROOT"

# ── 不可协商的常量 ────────────────────────────────────────────────
#
# EXPECTED_CERT_SHA256 是当前线上安装包的签名证书指纹。
# 🔴 它**不是**「顺手记下来的一份参考值」，而是发布闸门：
#    Android 只允许同证书签名的包覆盖安装，换钥匙 = 老用户必须卸载重装
#    （本地登录态、密钥、会话全丢），症状是 INSTALL_FAILED_UPDATE_INCOMPATIBLE。
#    历史上就有一次差点用另一把钥匙发出去，所以这里做等值断言。
EXPECTED_CERT_SHA256="13139c358304ccd79c8a2a6534da028e2b0a4e9b01e312ff8b3f0a925e062319"

# 清单里 url 的来源。
#
# 下载地址不写死域名：跟随当前部署入口（可由 DANGEROUS_APK_URL_BASE 指向独立 CDN）。
#  1) 老壳（v0.45.0 之前没有应用内更新能力）靠「跳到浏览器」装包，WebView 里对
#     .apk 的下载容易被吞；独立下载 origin 更稳。
#  2) 换域名时只改部署配置，不用重新发网页（网页只读清单里的 url）。
#
# 客户端会断言 url 必须以 https:// 开头（UpdateChecker.parseLatest），
# 这里提前挡一次，免得发出一个「明知道自己收不到的清单」。
# 下载地址随部署域名走：DANGEROUS_APK_URL_BASE > DANGEROUS_ORIGIN > 本机 deploy-origin 记录；
# 不预设任何具体域名，未配置时直接报错而不是发一份带错地址的清单。
if [ -n "${DANGEROUS_APK_URL_BASE:-}" ]; then
  URL_BASE="${DANGEROUS_APK_URL_BASE%/}"
else
  APK_ORIGIN="${DANGEROUS_ORIGIN:-}"
  if [ -z "$APK_ORIGIN" ] && [ -f "$HOME/.config/dangerous/deploy-origin" ]; then
    APK_ORIGIN="$(head -1 "$HOME/.config/dangerous/deploy-origin" | tr -d '\r\n')"
  fi
  if ! printf '%s' "$APK_ORIGIN" | grep -qE '^https?://[^[:space:]/]+$'; then
    echo "错误：请设置 DANGEROUS_ORIGIN（部署域名）或 DANGEROUS_APK_URL_BASE" >&2
    exit 2
  fi
  URL_BASE="${APK_ORIGIN%/}/dl"
fi
if ! printf '%s' "$URL_BASE" | grep -qE '^https?://'; then
  echo "错误：URL_BASE 必须是 http(s) 绝对地址：$URL_BASE" >&2
  exit 2
fi

# 目标机上的分发目录（只用于末尾打印上传命令，本脚本不上传）。
# 必须与目标机 server.env 里的 DANGEROUS_APK_DIR 一致；不配的话后端默认取
# 「对象目录的父目录/dl」，pi 上是 /home/lingofstyle/dangerous/dl。
REMOTE_DL_DIR="${DANGEROUS_REMOTE_DL_DIR:-/home/lingofstyle/dangerous/dl}"
# n1 是同一台机器上的联邦测试节点（只监听回环），目录独立。
REMOTE_N1_DL_DIR="${DANGEROUS_REMOTE_N1_DL_DIR:-/home/lingofstyle/fed-test/n1/dl}"

# 清单里的可选字段。
NOTES="${DANGEROUS_APK_NOTES:-修复与稳定性改进}"
MANDATORY="${DANGEROUS_APK_MANDATORY:-false}"
# 最低可升级版本号：6 是 v0.20.4 及以前硬编码发出的号。比它更老的包没有
# 应用内更新能力，只能走浏览器下载 —— 这个值只用于界面提示，不做门禁。
MIN_SUPPORTED="${DANGEROUS_APK_MIN_SUPPORTED_VERSION_CODE:-6}"

# ── 输出小工具 ────────────────────────────────────────────────────
red() { printf '\033[31m🔴 %s\033[0m\n' "$*" >&2; }
info() { printf '\033[36m▶ %s\033[0m\n' "$*"; }
ok() { printf '\033[32m✓ %s\033[0m\n' "$*"; }
die() {
  red "$*"
  exit 1
}

# sha256_of <file>：macOS 只有 shasum，Linux 只有 sha256sum，两条都试。
sha256_of() {
  local f="$1"
  if command -v sha256sum >/dev/null 2>&1; then
    sha256sum "$f" | awk '{print $1}'
  elif command -v shasum >/dev/null 2>&1; then
    shasum -a 256 "$f" | awk '{print $1}'
  else
    die "本机既没有 sha256sum 也没有 shasum，无法计算校验和（macOS 自带 shasum，Linux 装 coreutils）"
  fi
}

# 从一份 latest.json 里读 version_code / sha256。
# 用 python3 而不是 grep：清单是我们自己写的单行 JSON，但一旦有人手改过
# 加了个换行或空格，grep 的正则会静默匹配不到 —— 而「读不到」在这里必须
# 是硬失败，不能变成「看起来没问题」。
json_field() {
  local file="$1" field="$2"
  python3 - "$file" "$field" <<'PY'
import json, sys
path, field = sys.argv[1], sys.argv[2]
try:
    with open(path, "r", encoding="utf-8") as fh:
        data = json.load(fh)
except Exception as exc:  # 坏 JSON / 文件不存在
    print("__ERROR__:%s" % exc)
    sys.exit(0)
value = data.get(field)
if value is None:
    print("__MISSING__")
else:
    print(value)
PY
}

# ── 0. 环境自检 ──────────────────────────────────────────────────
command -v python3 >/dev/null 2>&1 || die "本机缺少 python3：latest.json 用它生成（保证 JSON 合法），装一下 Python 3 再跑"

# ── 1. VERSION 断言 ──────────────────────────────────────────────
[[ -f VERSION ]] || die "仓库根没有 VERSION 文件：版本号只从这一个文件推导，别在脚本里写死"
VERSION_RAW="$(tr -d '\r\n' <VERSION)"
# grep -E 退出 1 表示不匹配 —— 用 if 接住，避免 set -e 直接退出而不打印原因。
if ! printf '%s' "$VERSION_RAW" | grep -Eq '^v[0-9]+\.[0-9]+\.[0-9]+$'; then
  die "VERSION 内容不合法：「${VERSION_RAW}」，期望形如 v0.46.0（带 v、三段数字）"
fi
VERSION="$VERSION_RAW"
VERSION_NAME="${VERSION#v}"
info "发布版本：${VERSION}（versionName 预期为 ${VERSION_NAME}）"

if ! printf '%s' "$URL_BASE" | grep -Fq 'https://'; then
  die "DANGEROUS_APK_URL_BASE 必须以 https:// 开头（当前「${URL_BASE}」）：客户端会拒绝 http 下载地址 —— 明文链路可以替换安装包"
fi
URL_BASE="${URL_BASE%/}"

# ── 2. 找 Android 构建工具 ───────────────────────────────────────
# 不假设版本号：build-tools 目录按版本升序排，从**最新**往回找一个同时有
# apksigner 和 aapt2 的。找不到就说清装什么，而不是留下一句「command not found」。
ANDROID_SDK="${ANDROID_HOME:-${ANDROID_SDK_ROOT:-$HOME/Library/Android/sdk}}"
BT_ROOT="${ANDROID_SDK}/build-tools"
if [[ ! -d "$BT_ROOT" ]]; then
  die "找不到 Android build-tools 目录：${BT_ROOT}
  需要装 Android SDK Build-Tools（含 apksigner 与 aapt2）：
    macOS:  Android Studio → SDK Manager → SDK Tools → 勾选 Android SDK Build-Tools
    或：    sdkmanager \"build-tools;35.0.0\"
  已装在其他位置时导出 ANDROID_HOME=<sdk 路径> 再跑。"
fi

APKSIGNER=""
AAPT2=""
while IFS= read -r dir; do
  if [[ -x "${dir}/apksigner" && -x "${dir}/aapt2" ]]; then
    APKSIGNER="${dir}/apksigner"
    AAPT2="${dir}/aapt2"
    break
  fi
done < <(ls -d "${BT_ROOT}"/*/ 2>/dev/null | sort -V -r)
if [[ -z "$APKSIGNER" ]]; then
  die "${BT_ROOT} 下没有任何一个版本同时带 apksigner 与 aapt2。
  现有版本：$(ls "${BT_ROOT}" 2>/dev/null | tr '\n' ' ')
  需要：Android SDK Build-Tools 34.0.0 或更新（sdkmanager \"build-tools;35.0.0\"）。"
fi
info "apksigner：${APKSIGNER}"
info "aapt2：${AAPT2}"

# ── 3. 构建 release 包 ───────────────────────────────────────────
# 🔴 不要加 -q：这一条可能跑几分钟，输出被吞掉时人只会以为「卡住了」，
# 而真正的错误（依赖下载失败、keystore 路径解析错）全在 stdout 里。
[[ -x android/gradlew ]] || die "android/gradlew 不存在或不可执行，无法构建"
info "开始构建 :app:assembleRelease（不要中断）"
(
  cd android
  ./gradlew :app:assembleRelease
) || die "Gradle 构建失败（上方有真实错误）。常见原因：keystore.properties 缺失或 storeFile 路径写错 —— 缺了它只会产出 unsigned 包，这里直接失败更好。"

APK_OUT="android/app/build/outputs/apk/release/app-release.apk"
[[ -f "$APK_OUT" ]] || die "构建结束但没找到产物：${APK_OUT}
  若 AGP 改了输出路径，先 ls android/app/build/outputs/apk/release/ 确认实际文件名，再改本脚本的 APK_OUT。"
ok "构建成功：${APK_OUT}"

# ── 4. 验签：证书指纹必须等于线上那把钥匙 ────────────────────────
info "校验签名证书"
CERT_DUMP="$("$APKSIGNER" verify --print-certs "$APK_OUT" 2>&1)" || die "apksigner verify 失败（包未签名或签名损坏）：
${CERT_DUMP}"

# 取 "Signer #1 certificate SHA-256 digest: <hex>" 里的 hex，并统一小写。
# 不用 grep -o 抓整行：不同 build-tools 的措辞略有差别，按固定前缀取更稳。
CERT_SHA="$(printf '%s\n' "$CERT_DUMP" | awk -F': ' '/Signer #1 certificate SHA-256 digest/ {print tolower($2); exit}')"
if [[ -z "$CERT_SHA" ]]; then
  die "没能从 apksigner 输出里读出证书 SHA-256 指纹。原始输出：
${CERT_DUMP}"
fi
if [[ "$CERT_SHA" != "$EXPECTED_CERT_SHA256" ]]; then
  die "签名证书指纹不匹配 —— 这个包发出去，老用户**无法覆盖安装**（只能卸载重装，登录态全丢）。
  期望：${EXPECTED_CERT_SHA256}
  实际：${CERT_SHA}
  检查 android/keystore.properties 的 storeFile / keyAlias 是否指向 dangerous-release.jks 里那把钥匙。"
fi
ok "证书 SHA-256：${CERT_SHA}"

# ── 5. 从产物读真实版本号（不信任 build.gradle.kts）────────────────
# 为什么不信构建脚本：build.gradle.kts 里的 versionCode 是推导出来的，
# 而「推导逻辑被改坏」「Gradle 缓存了上一次的 manifest」都会让构建脚本
# 认为的值与实际打进包里的值不同。清单里写错版本号 = 客户端永远不更新
# （或者永远显示有更新）。唯一可信的来源是包本身。
BADGING="$("$AAPT2" dump badging "$APK_OUT" 2>&1)" || die "aapt2 dump badging 失败：
${BADGING}"
PKG_LINE="$(printf '%s\n' "$BADGING" | grep -E '^package:' | head -1)"
[[ -n "$PKG_LINE" ]] || die "aapt2 输出里没有 package: 行：
$(printf '%s\n' "$BADGING" | head -20)"

APK_VERSION_CODE="$(printf '%s\n' "$PKG_LINE" | sed -n "s/.*versionCode='\([0-9]*\)'.*/\1/p")"
APK_VERSION_NAME="$(printf '%s\n' "$PKG_LINE" | sed -n "s/.*versionName='\([^']*\)'.*/\1/p")"
[[ -n "$APK_VERSION_CODE" ]] || die "读不出 versionCode：${PKG_LINE}"
[[ -n "$APK_VERSION_NAME" ]] || die "读不出 versionName：${PKG_LINE}"

if [[ "$APK_VERSION_NAME" != "$VERSION_NAME" ]]; then
  die "产物里的 versionName 与 VERSION 不一致：包内为「${APK_VERSION_NAME}」，VERSION 为「${VERSION_NAME}」。
  说明 Gradle 用了别的版本来源（或没重新配置）。先 ./gradlew --stop 清守护进程再跑一次。"
fi
if [[ "$APK_VERSION_CODE" -le 6 ]]; then
  die "产物 versionCode=${APK_VERSION_CODE} ≤ 6（v0.20.4 及以前发出的号）：系统会拒绝覆盖安装（版本降级）。"
fi
ok "包内版本：versionCode=${APK_VERSION_CODE} versionName=${APK_VERSION_NAME}"

# ── 6. 包装备：sha256 / 字节数 ───────────────────────────────────
APK_SHA256="$(sha256_of "$APK_OUT")"
APK_SIZE="$(wc -c <"$APK_OUT" | tr -d ' ')"
[[ "$APK_SIZE" -gt 0 ]] || die "产物大小为 0 字节：${APK_OUT}"
ok "APK sha256=${APK_SHA256} size=${APK_SIZE}"

# ── 7. 防倒发：新 versionCode 必须比已发出的都大 ─────────────────
# 两种情况都查，任一处有更大的号就停：
#   - 本地 releases/*/dl/latest.json（本机发过的历史）
#   - 线上 /dl/latest.json（别的机器或别人发过的）
# 只查本地不够：换一台机器发布时本地没有历史，倒发照样会发生。
NEWER_FOUND=0
LOCAL_MAX=0
while IFS= read -r f; do
  [[ -n "$f" ]] || continue
  local_code="$(json_field "$f" version_code)"
  if printf '%s' "$local_code" | grep -Eq '^[0-9]+$'; then
    if [[ "$local_code" -gt "$LOCAL_MAX" ]]; then
      LOCAL_MAX="$local_code"
    fi
  fi
done < <(ls -1d releases/*/dl/latest.json 2>/dev/null || true)
if [[ "$LOCAL_MAX" -ge "$APK_VERSION_CODE" ]]; then
  NEWER_FOUND=1
  red "本地历史里已有 version_code=${LOCAL_MAX}（≥ 本次 ${APK_VERSION_CODE}）：releases/*/dl/latest.json"
fi

# 线上检查是**尽力而为**：断网 / 站点还没上线时不该拦住本机构建发布。
# 但一旦读到了值，就必须严格比较 —— 读不到和读到小值不是一回事。
LIVE_CODE=""
LIVE_JSON="$(curl -fsS -m 8 -H 'Accept: application/json' "${URL_BASE}/latest.json" 2>/dev/null || true)"
if printf '%s' "$LIVE_JSON" | grep -Fq '"version_code"'; then
  LIVE_CODE="$(printf '%s' "$LIVE_JSON" | sed -n 's/.*"version_code"[[:space:]]*:[[:space:]]*\([0-9][0-9]*\).*/\1/p' | head -1)"
  if [[ -n "$LIVE_CODE" ]]; then
    if [[ "$LIVE_CODE" -ge "$APK_VERSION_CODE" ]]; then
      NEWER_FOUND=1
      red "线上清单已是 version_code=${LIVE_CODE}（≥ 本次 ${APK_VERSION_CODE}）：${URL_BASE}/latest.json"
    else
      info "线上清单 version_code=${LIVE_CODE}（本次 ${APK_VERSION_CODE}，正常递增）"
    fi
  fi
else
  info "线上清单读不到（未上线 / 断网 / 路径未生效），跳过线上倒发检查"
fi

if [[ "$NEWER_FOUND" -ne 0 ]]; then
  die "拒绝发布：本次 versionCode=${APK_VERSION_CODE} 不比已发出的版本大（见上方两行）。
  要么 VERSION 忘了升，要么在往回退。真需要回退发版，先在真机上确认覆盖安装可行，再手工处理历史。"
fi

# ── 8. 落盘：releases/<VERSION>_<UTC时间戳>/dl/ ──────────────────
TS="$(date -u +%Y%m%d_%H%M%S)"
PUBLISHED_AT="$(date -u +%Y-%m-%dT%H:%M:%SZ)"
OUT_DIR="releases/${VERSION}_${TS}/dl"
mkdir -p "$OUT_DIR"
APK_NAME="dangerous-${VERSION_NAME}.apk"
cp "$APK_OUT" "${OUT_DIR}/${APK_NAME}"
APK_URL="${URL_BASE}/${APK_NAME}"

# 清单字段：schema 必须与客户端认的一致（UpdateChecker.SUPPORTED_SCHEMA=1）。
# version_code 用它比较新旧、sha256 是唯一的安全判据、url 必须 https。
# 键顺序固定，方便人眼 diff 两版清单。
OUT_DIR="$OUT_DIR" OUT_JSON="${OUT_DIR}/latest.json" \
  python3 - "$APK_VERSION_CODE" "$APK_VERSION_NAME" "$APK_SIZE" "$APK_SHA256" \
  "$APK_URL" "$NOTES" "$MANDATORY" "$MIN_SUPPORTED" "$PUBLISHED_AT" <<'PY'
import json, os, sys

(code, name, size, sha, url, notes, mandatory, min_supported, published_at) = sys.argv[1:10]
payload = {
    "schema": 1,
    "version_code": int(code),
    "version_name": name,
    "min_supported_version_code": int(min_supported),
    "size": int(size),
    "sha256": sha,
    "url": url,
    "notes": notes,
    "mandatory": mandatory.strip().lower() == "true",
    "published_at": published_at,
}
out = os.environ["OUT_JSON"]
with open(out, "w", encoding="utf-8") as fh:
    json.dump(payload, fh, ensure_ascii=False, indent=2)
    fh.write("\n")
print(out)
PY

# 本地快照里同时留一份 SHA256SUMS（相对路径，方便 sha256sum -c 在 dl/ 里直接跑）。
(
  cd "$OUT_DIR"
  sha256_of() {
    if command -v sha256sum >/dev/null 2>&1; then
      sha256sum "$1" | awk '{print $1}'
    else
      shasum -a 256 "$1" | awk '{print $1}'
    fi
  }
  printf '%s  %s\n' "$(sha256_of "$APK_NAME")" "$APK_NAME" >SHA256SUMS
  printf '%s  %s\n' "$(sha256_of latest.json)" "latest.json" >>SHA256SUMS
)

# ── 9. 自校验：清单里写的 sha256 必须就是刚放进去的那个包 ────────
# 这一步防的是「复制/截断/写错变量」这类最蠢但最难查的错：
# 客户端拿到清单后校验失败会拒绝安装，而用户只会说「装不上」。
PUBLISHED_SHA="$(sha256_of "${OUT_DIR}/${APK_NAME}")"
JSON_SHA="$(json_field "${OUT_DIR}/latest.json" sha256)"
JSON_CODE="$(json_field "${OUT_DIR}/latest.json" version_code)"
if [[ "$JSON_SHA" != "$PUBLISHED_SHA" ]]; then
  die "自校验失败：清单里的 sha256（${JSON_SHA}）与落盘 APK 的 sha256（${PUBLISHED_SHA}）不一致。"
fi
if [[ "$JSON_CODE" != "$APK_VERSION_CODE" ]]; then
  die "自校验失败：清单里的 version_code（${JSON_CODE}）与包内版本（${APK_VERSION_CODE}）不一致。"
fi
ok "自校验通过：清单 sha256 与落盘 APK 一致"

# 记录「已发出的最后一个 versionCode」，供 android/app/build.gradle.kts 的
# 断言 3 使用（低于它就构建失败）。只由本脚本写入。
LPC_FILE="android/last-published-code.txt"
if [[ -f "$LPC_FILE" ]]; then
  LPC_OLD="$(tr -d ' \r\n' <"$LPC_FILE")"
else
  LPC_OLD="0"
fi
if ! printf '%s' "$LPC_OLD" | grep -Eq '^[0-9]+$'; then
  LPC_OLD=0
fi
if [[ "$APK_VERSION_CODE" -gt "$LPC_OLD" ]]; then
  printf '%s\n' "$APK_VERSION_CODE" >"$LPC_FILE"
  info "已更新 ${LPC_FILE}：${LPC_OLD} → ${APK_VERSION_CODE}"
fi

# ── 10. 汇报 + 上传命令 ─────────────────────────────────────────
ABS_DIR="$(cd "$OUT_DIR" && pwd)"
APK_ABS="${ABS_DIR}/${APK_NAME}"

echo
ok "发布产物已生成"
echo "  APK        ：${APK_ABS}"
echo "  清单       ：${ABS_DIR}/latest.json"
echo "  校验和     ：${ABS_DIR}/SHA256SUMS"
echo "  versionCode：${APK_VERSION_CODE}"
echo "  versionName：${APK_VERSION_NAME}"
echo "  size       ：${APK_SIZE}"
echo "  sha256     ：${APK_SHA256}"
echo "  证书 SHA256：${CERT_SHA}"
echo
echo "清单内容："
cat "${ABS_DIR}/latest.json"

cat <<UPLOAD

── 下一步：上传（本脚本不上传，也不改线上任何东西）──────────────
目标目录必须与目标机 server.env 里的 DANGEROUS_APK_DIR 一致。

  # n0（生产节点 · ssh 别名 pi）
  ssh pi "mkdir -p ${REMOTE_DL_DIR}"
  scp "${APK_ABS}" "${ABS_DIR}/latest.json" "pi:${REMOTE_DL_DIR}/"

  # n1（联邦测试节点 · 同一台机器，独立目录，只监听回环）
  ssh pi "mkdir -p ${REMOTE_N1_DL_DIR}"
  scp "${APK_ABS}" "${ABS_DIR}/latest.json" "pi:${REMOTE_N1_DL_DIR}/"

顺序要求：**先传 APK，再传 latest.json**。
  反了的话，客户端在两次 scp 之间拉到新清单、去下还没传完的包 ——
  sha256 校验必然失败，用户看到「下载的安装包校验不通过」。
  两条 scp 写在**同一条命令**里（如上）就是安全的：scp 先滚完第一个文件
  才开始第二个，latest.json 落地的瞬间包已经完整。

上传后自检（应返回 JSON，而不是 HTML）：
  curl -s -o /dev/null -w '%{http_code} %{content_type}\\n' "${URL_BASE}/latest.json"
    → 期望 200 application/json（若得到 200 text/html，说明 nginx 的 SPA fallback 又接住了）

⚠️ 首次上传前，目标机的 nginx 必须有 location /dl/ 代理到后端、且后端进程已重启
   （新版二进制才带这条路由）。两者任一缺失，下载地址都会返回 index.html。
UPLOAD
