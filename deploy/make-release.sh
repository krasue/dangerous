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

# ── 指针完整性：CURRENT / PREVIOUS 必须指向真实存在的快照（v0.45.0）──────
# 判据只问一件事：指针字符串对应的目录**此刻存不存在**。
#
# 🔴 为什么必须在 `git tag` 之前、而且在最前面：
#   本脚本末尾是 `cp releases/CURRENT releases/PREVIOUS`。只要 CURRENT 里写着
#   一个不存在的目录，这一句就把那条悬空路径**原样抄进 PREVIOUS**，而脚本其余
#   每一步都是绿的。后果不在本次发布 —— 在**下一次回滚**：rollback.sh 读
#   PREVIOUS 去跑 verify-release.sh，报的是「快照校验失败」，看起来像发布物坏了，
#   实际是几天前的一次指针污染。修它的人会去翻快照、重打 tag，方向全错。
#
#   这不是假想：v0.44.0 第一次打 tag 后撤回过一版快照（二进制 commit 与 tag 不符），
#   删掉快照目录时 CURRENT 仍指向被删的那份。当时若直接重跑本脚本，v0.43.0 这个
#   回滚点就会被覆盖成一条不存在的路径 —— 而屏幕上不会有任何异常。
#
#   所以判定放在最前：宁可这一次发不出去，也不要把污染传给 PREVIOUS。
#   两个指针分开报，因为修法不同（CURRENT 指错 = 本次发布的起点错；
#   PREVIOUS 指错 = 回滚链已经断了，而回滚链只在回滚时才会被人看）。
pointer_abort() { # <指针文件> <指针值> <诊断> <后果>
  echo "🔴 releases/$1 指向不存在的目录：${2}" >&2
  echo "   $3" >&2
  echo "   ⇒ $4" >&2
  echo "   ⇒ 先确认现有快照：ls -1dt releases/*/ | head -n 3" >&2
  exit 1
}
if [[ -f releases/CURRENT ]]; then
  CUR_PTR="$(tr -d '[:space:]' < releases/CURRENT)"
  if [[ -z "$CUR_PTR" ]]; then
    echo "🔴 releases/CURRENT 是空文件 —— 指针读不出任何快照名。" >&2
    echo "   ⇒ 指回最后一份真实快照，或删掉这个文件表示「从未发布」。" >&2
    exit 1
  fi
  if [[ ! -d "$CUR_PTR" ]]; then
    pointer_abort "CURRENT" "$CUR_PTR" \
      "它是本次发布的起点，写错说明上一版快照被删或被移动过。" \
      "不修的后果在末尾：cp 会把这条悬空路径抄进 PREVIOUS，下一次回滚才炸（报「快照校验失败」，根因在这里）。"
  fi
fi
if [[ -f releases/PREVIOUS ]]; then
  PREV_PTR="$(tr -d '[:space:]' < releases/PREVIOUS)"
  if [[ -n "$PREV_PTR" && ! -d "$PREV_PTR" ]]; then
    pointer_abort "PREVIOUS" "$PREV_PTR" \
      "回滚链**现在**就是断的：rollback.sh 正指望它。" \
      "这次的发布不受影响，但下一次要回滚时才发现，那时已经在救火了；修法是把它指回真实快照。"
  fi
fi

if git rev-parse -q --verify "refs/tags/$VERSION" >/dev/null; then
  echo "tag $VERSION 已存在，请勿重复发布" >&2
  exit 1
fi

# ── 前端产物必须先与 VERSION 对齐（v0.44.0）────────────────────────
# 与下面后端那段**同一个位置（git tag 之前）、同一个理由**：错配一旦被 tag 固定，
# 补救只能是再发一版。而在此之前，前端产物在手上前**没有任何自动校验**：
#   · 本脚本的 add_artifact 只是 cp，web/dist 缺失只打一行 ⚠；
#   · verify-release.sh（快照期）只查 web/dist/index.html 存在 + SHA256SUMS，不比版本值；
#   · check-version.sh 会比，但**没有任何脚本调用它**（DEPLOY.md 只用散文提了一句）；
#   · check-live.sh 的 4c 也在，但那已经在**切软链之后**了。
# 这就是 v0.38.5 加「自包含产物」时留下的不对称：后端缺产物会被构建，前端缺产物只警告。
#
# 判据本身在 deploy/check-frontend-version.sh（check-live.sh 4c 用的是同一份实现）。
# 🔴 不能直接调 check-version.sh：它要求快照布局（$DIR/bin/dangerous-server-*），
#    在工作区根上会因「没有 bin/」直接判红 —— 那是拿一个为快照设计的脚本去判工作区。
if [[ -f web/dist/index.html ]]; then
  # stdout 是版本号（成功时要它）；失败原因全在 stderr。两条流**分开收**：
  # 合起来收（2>&1）会把成功路径下的 "v0.44.0" 混进失败详情里，读的人会以为
  # 那行也是诊断的一部分 —— 实测过，很难看。
  FE_ERR_FILE="$(mktemp)"
  if FE_V="$(bash "$ROOT/deploy/check-frontend-version.sh" web/dist/index.html "$VERSION" 2>"$FE_ERR_FILE")"; then
    rm -f "$FE_ERR_FILE"
    echo "✓ 前端产物版本与 VERSION 一致：${FE_V}"
  else
    FE_RC=$?
    # v0.45.0：这里不再断言「对不上」——脚本有 3/4/5/6 四种失败事实，把某一种的
    # 因果写进通用首句，就是「文案替退出码下结论」（本轮已修过三次）。具体事实与
    # 修法由脚本自己的 stderr 一字不改地带出来，本脚本不复制那份文案（只留下面
    # 这张「码 → 事实」的对照，避免运维去翻脚本源码）。
    echo "🔴 前端产物自检未通过（退出码 ${FE_RC}）：" >&2
    if [[ -s "$FE_ERR_FILE" ]]; then
      sed 's/^/    /' "$FE_ERR_FILE" >&2
    else
      echo "    （判据没有输出诊断信息，这本身就不正常：看看 check-frontend-version.sh 是否可执行）" >&2
    fi
    rm -f "$FE_ERR_FILE"
    echo "  码 → 事实：3 = dist 里没有 meta（旧 vite.config 构建，哨兵静默失效）" >&2
    echo "             5 = meta 与 VERSION 不符（dist 没跟着重建，用户会看到消不掉的横幅）" >&2
    echo "             6 = public/ 与 dist/ 的静态资源不符（sw.js / manifest.json / 图标）" >&2
    exit 1
  fi
else
  echo "⚠ web/dist/index.html 不存在：这份快照不自包含，前端版本哨兵也无从校验" >&2
  echo "  （部署后 check-live.sh 4c 会红；要自包含请先 (cd web && npm ci && npm run build)）" >&2
fi

# ── 二进制产物（v0.44.0）───────────────────────────────────────────
# 缺产物就先交叉编译一遍，且**必须走 build-backend.sh**：它把版本注入二进制
# （-X ...httpapi.buildVersion），这是 /api/v1/version 的 build_version 字段的
# 唯一来源。以前这段命令只活在人的 shell 历史里，于是线上二进制没有版本信息，
# 部署自检也就查不出「server.env 的 DANGEROUS_VERSION 与二进制错配」——
# 而 v0.44.0 起错配会让每个用户看到一条点刷新也消不掉的假更新横幅。
#
# 🔴 位置在 `git tag` **之前**：构建失败时不能留下一个已经打好的 tag。
#
# ── v0.45.0：文件在也要验，不能「在就跳过」────────────────────────────
# v0.44.0 的判据是「两个二进制都在 → 不构建」，而它被自己的缓存坑了一次：
# 有人在打 tag 前 5 分钟构建过一份，那份二进制里 `vcs.revision` 是他构建时的
# HEAD（52484a5），而 tag 打在 565a639 —— MANIFEST 写 565a639、二进制里是
# 52484a5，check-version.sh 当场红，整版重发。
#
# 🔴 为什么「缓存」这件事在别的脚本里无害、在这里致命：
#    Go 会把**构建那一刻的 commit** 编进二进制（`vcs.revision` / `vcs.time`），
#    而 MANIFEST 记的是 **tag 的 commit**。两者必须同源。这是**必然**关系，
#    不是偶发 —— 只要复用旧产物，两个 commit 迟早不一致，而屏幕上一切正常。
#
#  所以判据从「文件在不在」换成「文件是不是从 HEAD 构建的」。验三件事：
#    ① 读得到 vcs.revision（读不到 = 不是本仓库构建的，或根本不是 Go 二进制）；
#    ② 它等于 `git rev-parse HEAD`；
#    ③ 二进制里有版本串 $VERSION（`-X` 注入生效的旁证，路径写错是静默忽略）。
#  任一不满足 → 删掉重建，而不是警告。重建后**再核一次**：工作树若在构建期间
#  被改动（vcs.modified=true 或 revision 变了），宁可不发。
BUILD_DIR="build/${VERSION}"
NEED_BUILD=0
BUILD_WHY=""
HAVE_GO=0
if command -v go >/dev/null 2>&1; then HAVE_GO=1; fi

if [[ ! -f "$BUILD_DIR/dangerous-server-arm64" || ! -f "$BUILD_DIR/dangerous-server-amd64" ]]; then
  NEED_BUILD=1
  BUILD_WHY="build/${VERSION} 缺二进制"
elif [[ "$HAVE_GO" == "1" ]]; then
  WANT_REV="$(git rev-parse HEAD)"
  for _arch in arm64 amd64; do
    _bin="$BUILD_DIR/dangerous-server-${_arch}"
    # 🔴 `|| true` 不是装饰：`go version -m` 对一个**不是 Go 二进制**的文件返回 1，
    #    而本脚本是 `set -euo pipefail` —— 这行赋值会直接终止整个脚本，屏幕上只剩
    #    前端那条 ⚠，看起来像「什么都没发生」。判据报错时不能把自己变成静默；
    #    读不到就交给下面 `-z "$_rev"` 分支去说人话。实测踩到过（喂一个 txt 当二进制）。
    _rev="$(go version -m "$_bin" 2>/dev/null | sed -n 's/.*vcs\.revision=//p' | head -n 1 || true)"
    if [[ -z "$_rev" ]]; then
      NEED_BUILD=1; BUILD_WHY="在 ${_bin} 里读不到 vcs.revision（不是本仓库构建的产物）"; break
    elif [[ "$_rev" != "$WANT_REV" ]]; then
      NEED_BUILD=1; BUILD_WHY="${_bin} 构建自 ${_rev:0:12}，与 HEAD ${WANT_REV:0:12} 不一致"; break
    elif ! grep -aqF "$VERSION" "$_bin"; then
      NEED_BUILD=1; BUILD_WHY="${_bin} 里找不到版本串 ${VERSION}（-X 注入没生效）"; break
    fi
  done
else
  echo "⚠ build/${VERSION} 里有二进制，但本机没有 go，无法核对它是从哪个 commit 构建的：" >&2
  echo "  若它不是从 HEAD 构建的，MANIFEST 的 commit 与二进制的 vcs.revision 会不一致，" >&2
  echo "  快照过不了 check-version.sh。要做到确定性，请在有 go 的机器上重跑本脚本。" >&2
fi

if [[ "$NEED_BUILD" == "1" && "$HAVE_GO" == "1" ]]; then
  echo "── ${BUILD_WHY} → 交叉编译并注入版本 ──"
  rm -rf "$BUILD_DIR"
  "$ROOT/deploy/build-backend.sh" "$VERSION"
  if [[ -n "$(git status --porcelain)" ]]; then
    # 构建本身不该产生 tracked 改动；出现了说明前面某步动了工作区，宁可不发。
    echo "交叉编译后工作区不干净，请先核对：" >&2
    git status --short >&2
    exit 1
  fi
  # 重建后复核：构建期间工作树若被改过，stamp 就不是 HEAD 了。
  WANT_REV="$(git rev-parse HEAD)"
  for _arch in arm64 amd64; do
    _bin="$BUILD_DIR/dangerous-server-${_arch}"
    _rev="$(go version -m "$_bin" 2>/dev/null | sed -n 's/.*vcs\.revision=//p' | head -n 1 || true)"
    if [[ "$_rev" != "$WANT_REV" ]]; then
      echo "🔴 刚构建出来的 ${_bin} 的 commit 是 ${_rev:-（读不到）}，不等于 HEAD ${WANT_REV}" >&2
      echo "   ⇒ 构建期间工作树被改过？先确认 git status 干净，再重跑。" >&2
      exit 1
    fi
  done
  echo "✓ 二进制与 HEAD 同源：vcs.revision=${WANT_REV:0:12}"
elif [[ "$NEED_BUILD" == "1" ]]; then
  echo "⚠ ${BUILD_WHY}，且本机没有 go：快照将不自包含，" >&2
  echo "  且这两个二进制不会带 build_version（部署自检会跳过一致性检查）。" >&2
fi

git tag -a "$VERSION" -m "release $VERSION"
COMMIT="$(git rev-parse --short HEAD)"
STAMP="$(date +%Y%m%d_%H%M%S)"
SNAP="releases/${VERSION}_${STAMP}"
SNAP_NAME="$(basename "$SNAP")"
mkdir -p "$SNAP"

# 从 tag 导出纯净源码：不含 .git、node_modules、本地配置、releases/
git archive --format=tar "$VERSION" | tar -x -f - -C "$SNAP"

# ── 自包含产物（v0.38.5）────────────────────────────────────────────
# git archive 只导源码，于是旧快照**不自包含**：目标机得先 npm ci + npm run build
# 才跑得起来，而目标机经常既没有外网也没有 node（或者版本不对）。
# 这里把已经构建好/交叉编译好的产物一起装进快照：
#   · web/dist/                        —— 前端静态产物（含 index.html）
#   · bin/dangerous-server-<arch>      —— 服务端二进制（两份架构都带）
#
# 🔴 缺产物时**不许静默跳过**。静默跳过的结果是「快照看起来发布成功，
#    切上去白屏 / 起不来」，而 verify-release.sh 也没得可查。所以打一行显式
#    警告：这份快照不自包含，目标机仍需自行构建。
mkdir -p "$SNAP/bin"
ARTIFACTS=""
# add_artifact <源路径> <快照内相对路径>
add_artifact() {
  local src="$1" rel="$2"
  if [[ -e "$src" ]]; then
    mkdir -p "$SNAP/$(dirname "$rel")"
    cp -R "$src" "$SNAP/$rel"
    if [[ -n "$ARTIFACTS" ]]; then ARTIFACTS="${ARTIFACTS}, "; fi
    ARTIFACTS="${ARTIFACTS}\"${rel}\""
  else
    echo "⚠ 缺少 ${src}，快照不自包含（目标机需自行构建 ${rel}）" >&2
  fi
}
add_artifact "web/dist" "web/dist"
add_artifact "build/${VERSION}/dangerous-server-arm64" "bin/dangerous-server-arm64"
add_artifact "build/${VERSION}/dangerous-server-amd64" "bin/dangerous-server-amd64"
# bin/ 里一个二进制都没装进去时，别留一个空目录误导人。
if [[ -z "$(ls -A "$SNAP/bin" 2>/dev/null)" ]]; then
  rmdir "$SNAP/bin" 2>/dev/null || true
fi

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
  "artifacts": [${ARTIFACTS}],
  "dependency_locks": ["server/go.sum", "server/vendor/modules.txt", "web/package-lock.json"],
  "contents": "source + vendored Go deps + dependency locks + migrations + config templates + deploy scripts + prebuilt artifacts (web/dist, bin/dangerous-server-<arch>) when present",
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
4. 构建（vendor 已随快照，无需外网）：后端 ./deploy/build-backend.sh ${VERSION}（**不要**手写 go build：
   它负责把版本注入二进制，缺了这一步 /api/v1/version 的 build_version 会一直是空的）；
   前端 (cd web && npm ci && npm run build)。服务启动时自动执行数据库迁移。
   ⚠ make-release.sh 在**打 tag 之前**就会校验 web/dist/index.html 里的版本哨兵 meta 与 VERSION
   一致，不一致直接退出（避免打出一个让用户永远看到假横幅的快照）；web/dist 不存在时只警告。
   ⚠ v0.38.5 起快照里若已带 bin/dangerous-server-<arch> 与 web/dist/（见 MANIFEST 的 artifacts），
   这一步可以整段跳过 —— 那两份就是发布时构建好的产物，直接切软链即可。
   用 ./deploy/check-version.sh <本快照目录> 核对三处版本号是否一致。缺产物时本脚本会打警告。
   服务名不带架构后缀（ExecStart 是 bin/dangerous-server），这条软链由第 2 步的
   sync-to-server.sh 在同步完成后自动建好（bin/dangerous-server -> dangerous-server-<arch>）；
   只有手工搬快照时才需要自己补：ln -sfn dangerous-server-<arch> bin/dangerous-server
5. 切换：ln -sfn /opt/dangerous/releases/${SNAP_NAME} /opt/dangerous/current && sudo systemctl restart dangerous
6. 验收：./deploy/check-live.sh
   · healthz 返回的 version 应为 ${VERSION}；
   · v0.44.0 起第 4b 条还会比对「env 声称的版本」与「二进制里编进去的 build_version」，
     不一致直接报红 —— 那种错配会让用户看到一条点刷新也消不掉的假更新横幅。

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
