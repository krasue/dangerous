#!/usr/bin/env bash
# v0.55.0 的两组**跨节点** e2e，一条命令全跑（A-3 学习条目 + A-1 图片回源）。
#
# 用法：
#   deploy/verify-e2e.sh            # 起一个临时 PG 容器，跑完两组，删容器
#   deploy/verify-e2e.sh --keep     # 跑完不删（排查用）
#   DANGEROUS_E2E_PG_URL=postgres://... deploy/verify-e2e.sh   # 用已有库服务器
#
# 它本身不实现任何准备逻辑 —— 容器、等就绪、导出 DANGEROUS_E2E_PG_URL 全在
# deploy/verify-learning-roundtrip.sh 里。复制一份意味着两处会漂，而"哪份才算数"
# 没人答得出来。所以这里只做一件事：把 -run 换成两条用例的正则，转发过去。
#
# 两组用例覆盖的是**不同对象**，不要因为名字里都有 e2e 就合并：
#   · TestE2ELearningRoundTrip —— 学习条目（知识 / 记忆）密文原样过线、
#     对端逐字节解开、篡改必拒、三道 bot_id 闸、两端 KEK 不同会静默失效；
#   · TestE2EFedBlob*         —— 图片字节回源、两个 App + 两个库 + **两把不同的
#     KEK**、老行退化自愈、过期 404、篡改必拒。
# 前者的 KEK 两端相同，后者刻意不同：一个证明「往返成立」，一个证明
# 「回源不依赖两端 KEK 一致」（而前者 phase4 证明「一旦不同步就静默」）。
set -euo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
TARGET="${ROOT}/deploy/verify-learning-roundtrip.sh"

if [ ! -x "${TARGET}" ]; then
  echo "找不到可执行文件 ${TARGET}" >&2
  exit 1
fi

# 正则同时匹配两条：^(TestE2ELearningRoundTrip|TestE2EFedBlob)
exec env E2E_RUN='^(TestE2ELearningRoundTrip|TestE2EFedBlob)' "${TARGET}" "$@"
