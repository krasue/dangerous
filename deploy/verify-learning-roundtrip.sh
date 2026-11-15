#!/usr/bin/env bash
# 学习条目跨节点往返的**一条命令**验收入口（v0.55.0 / A-3）。
#
# 用法：
#   deploy/verify-learning-roundtrip.sh              # 起临时 PG 容器 → 跑完 → 删容器
#   deploy/verify-learning-roundtrip.sh --keep       # 跑完不删（排查用）
#   deploy/verify-learning-roundtrip.sh --run '^TestE2EFedBlob'
#                                                   # 换一个用例（默认只跑 A-3 那条）
#   deploy/verify-e2e.sh                            # 同一个容器里把两组 e2e 都跑一遍
#   DANGEROUS_E2E_PG_URL=postgres://... deploy/verify-learning-roundtrip.sh
#                                                   # 用你已有的库服务器，不起容器
#
# 它做的事只有三件：准备一个**有 CREATE DATABASE 权限的** PostgreSQL，
# 导出 DANGEROUS_E2E_PG_URL，然后跑 `go test -tags e2e`。
# 真正的断言全在 Go 里（server/internal/httpapi/learning_roundtrip_e2e_test.go），
# 脚本刻意不重复任何判断 —— 同一件事用 shell 和 Go 各写一遍，两边迟早不一样，
# 而"到底哪个才算数"这个问题没人答得出来。
#
# ── 为什么要有这个脚本，而不是让人自己记 go test 的参数 ──
# 这个验收要**两套真库**，而本机默认既没有 PostgreSQL 也没有那个环境变量。
# 结果就是"我手动跑过一次"—— 下一个人（或者三个月后的你）跑不起来，
# 也就没人能复核。一条命令的意义就是把「跑不起来」变成「跑得起来」。
#
# ── 会被写入什么（别误以为它只读）──
# 测试会创建两个库 `dangerous_e2e_<随机8位>_a` / `_b`，各跑一遍全部迁移，
# 结束时删掉。**它绝不碰已有的任何库**：名字带随机后缀，且只 DROP 自己建的
# 那一个名字。所以：
#   · 用容器时随便跑（容器是一次性的）；
#   · 指向**已有**的服务器时必须给一个有 CREATE DATABASE 权限的账号，
#     并且接受"跑挂了可能留下一个 dangerous_e2e_* 的空库"（脚本会把名字打出来）。
#
# ── 它不能证明什么 ──
# 两个节点跑在**同一个进程**里（原因与取舍写在那个测试文件头）。所以它证明的
# 是「密文原样过线、对端能逐字节解开、三道闸仍然拦得住、两端 KEK 不同会静默
# 失效」，**不是**「生产环境已验证」。别把前者写成后者。
set -euo pipefail

# ── 参数 ──
KEEP=0
# RUN_PATTERN 的默认值是 A-3 那一条。这个脚本的名字与默认值都保持 A-3 的含义不变：
# 它是最早的入口，已被别人引用过（测试文件头、交付说明），改名会让那些引用失效。
# 想跑别的用例就 --run（图片回源那组是 '^TestE2EFedBlob'）。
RUN_PATTERN="${E2E_RUN:-^TestE2ELearningRoundTrip$}"
while [ "$#" -gt 0 ]; do
  case "$1" in
    --keep) KEEP=1; shift ;;
    --run)
      if [ "$#" -lt 2 ]; then
        echo "--run 需要一个正则（例如 --run '^TestE2EFedBlob'）" >&2
        exit 2
      fi
      RUN_PATTERN="$2"; shift 2 ;;
    -h|--help)
      /usr/bin/sed -n '2,32p' "$0" | /usr/bin/sed 's/^# \{0,1\}//'
      exit 0
      ;;
    *)
      echo "未知参数：${1}（只支持 --keep / --run <pattern> / --help）" >&2
      exit 2
      ;;
  esac
done

# 仓库根目录：脚本在 deploy/ 下，Go 代码在 server/ 下。
ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
SERVER_DIR="${ROOT}/server"

if [ ! -d "${SERVER_DIR}/internal/httpapi" ]; then
  echo "找不到 ${SERVER_DIR}/internal/httpapi —— 这个脚本必须在仓库里跑" >&2
  exit 1
fi

# 镜像可以换。默认用官方名；国内网络拉不动时（本机实测 registry-1.docker.io
# 是超时的）换成镜像站的同一个 tag，功能完全一致。
PG_IMAGE="${E2E_PG_IMAGE:-postgres:17-alpine}"
PG_PASSWORD="${E2E_PG_PASSWORD:-e2e_tmp_pw}"

CONTAINER=""
CLEANUP_URL=""

cleanup() {
  local code=$?
  if [ -n "${CONTAINER}" ]; then
    # 🔴 先取日志再删容器。第一版写反了顺序，而容器是 `--rm` 起的，
    # docker rm 之后 `docker logs` 只会回一句 "No such container" ——
    # 也就是说失败现场被清理动作本身吃掉了，只剩一个退出码。
    # 失败时把容器的最后几行日志贴出来：拉不起来 / 认证失败 / 端口被占
    # 都只在这一处有痕迹，而"退出码 1 + 没输出"是最难排查的形态。
    if [ "${code}" -ne 0 ] && [ "${KEEP}" -eq 0 ]; then
      echo "── 容器最后 20 行日志 ──" >&2
      docker logs --tail 20 "${CONTAINER}" >&2 || true
    fi
    if [ "${KEEP}" -eq 1 ]; then
      echo
      echo "容器保留着（--keep）：${CONTAINER}"
      echo "  连它： docker exec -it ${CONTAINER} psql -U postgres"
      echo "  删它： docker rm -f ${CONTAINER}"
    else
      docker rm -f "${CONTAINER}" >/dev/null 2>&1 || true
    fi
  fi
  exit "${code}"
}
trap cleanup EXIT INT TERM

# ── 1. 决定用哪个 PostgreSQL ──
if [ -n "${DANGEROUS_E2E_PG_URL:-}" ]; then
  echo "① 用现成的库服务器（DANGEROUS_E2E_PG_URL 已设置，不起容器）"
  echo "   注意：它需要 CREATE DATABASE 权限，测试会建/删两个临时库。"
else
  echo "① 起一个临时 PostgreSQL 容器（镜像 ${PG_IMAGE}）"
  if ! command -v docker >/dev/null 2>&1; then
    echo "没有 docker。两条路：装 docker，或者设 DANGEROUS_E2E_PG_URL 指向一个已有的 PG。" >&2
    exit 1
  fi
  if ! docker info >/dev/null 2>&1; then
    echo "docker 装了但没跑起来（Docker Desktop 开着吗？）。" >&2
    exit 1
  fi

  CONTAINER="dangerous-e2e-pg-$$"
  # --rm：容器退出即删；端口交给 docker 分配（-p 5432 不指定宿主端口），
  # 避免和本机已经在跑的 5432 撞车。
  if ! docker run -d --rm --name "${CONTAINER}" \
      -e POSTGRES_PASSWORD="${PG_PASSWORD}" \
      -e POSTGRES_HOST_AUTH_METHOD=scram-sha-256 \
      -p 5432 "${PG_IMAGE}" >/dev/null 2>"${TMPDIR:-/tmp}/e2e-pg-pull.$$.log"; then
    echo "拉/起 ${PG_IMAGE} 失败：" >&2
    /usr/bin/sed 's/^/    /' "${TMPDIR:-/tmp}/e2e-pg-pull.$$.log" >&2 || true
    rm -f "${TMPDIR:-/tmp}/e2e-pg-pull.$$.log"
    echo "国内网络常见原因：registry-1.docker.io 连不上。" >&2
    echo "可以换镜像站：E2E_PG_IMAGE=docker.m.daocloud.io/library/postgres:17-alpine $0" >&2
    CONTAINER=""
    exit 1
  fi
  rm -f "${TMPDIR:-/tmp}/e2e-pg-pull.$$.log"

  # 等它真的能接受连接。pg_isready 返回 0 才继续：只等"容器在跑"是不够的，
  # 官方镜像的第一次启动要先 initdb（几秒），那期间连接会被拒绝，
  # 而 go test 拿到这个错误会报成"连管理库失败"，与真因（还没起来）差得很远。
  echo -n "   等 PG 就绪"
  ready=0
  for _ in $(seq 1 60); do
    if docker exec "${CONTAINER}" pg_isready -U postgres -q >/dev/null 2>&1; then
      ready=1
      break
    fi
    echo -n "."
    sleep 1
  done
  echo
  if [ "${ready}" -ne 1 ]; then
    echo "60 秒内没就绪，放弃。" >&2
    exit 1
  fi

  HOST_PORT="$(docker port "${CONTAINER}" 5432/tcp | /usr/bin/head -1 | /usr/bin/awk -F: '{print $NF}')"
  if [ -z "${HOST_PORT}" ]; then
    echo "拿不到容器的宿主端口（docker port 没输出）" >&2
    exit 1
  fi
  CLEANUP_URL="postgres://postgres:${PG_PASSWORD}@127.0.0.1:${HOST_PORT}/postgres?sslmode=disable"
  export DANGEROUS_E2E_PG_URL="${CLEANUP_URL}"
  echo "   已就绪：127.0.0.1:${HOST_PORT}"
fi

# ── 2. 跑验收 ──
echo "② 跑 go test -tags e2e -run '${RUN_PATTERN}'（会建两个临时库、各跑一遍全部迁移，然后删掉）"
cd "${SERVER_DIR}"
set +e
go test -tags e2e -count=1 -run "${RUN_PATTERN}" -v ./internal/httpapi/
code=$?
set -e

if [ "${code}" -eq 0 ]; then
  echo "③ 通过。"
else
  echo "③ 失败（退出码 ${code}）。上面每一条 t.Fatalf 都写着「哪一层没成立」。" >&2
fi
exit "${code}"
