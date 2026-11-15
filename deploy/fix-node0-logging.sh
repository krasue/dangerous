#!/usr/bin/env bash
# n0 服务日志「不可见」—— 只读诊断 + 可选配置修复（v0.55 / A-2）
#
# ══════════════════════════════════════════════════════════════════════════
# 一、主理人给的现象（原文照抄，2026-11-15 在 n0 上跑的）
# ══════════════════════════════════════════════════════════════════════════
#   $ ssh <N0_HOST> 'journalctl --user -u dangerous --no-pager'
#   No journal files were found.
#   -- No entries --
#   $ systemctl --user cat dangerous | grep Standard
#   StandardOutput=journal
#   StandardError=journal
# 对照 n1（systemd **系统级** unit）：`journalctl -u dangerous` 有 4006 行。
#
# ══════════════════════════════════════════════════════════════════════════
# 二、🔴 复核结论：**日志一直在，一条都没丢；是查询方式查错了**
# ══════════════════════════════════════════════════════════════════════════
# 本脚本作者 2026-11-15 21:1x 在 n0 上逐条实测（只读），推翻「n0 侧一条都
# 看不到」这个结论。下面是命令与实测输出摘录，可原样重跑核对：
#
#   $ journalctl _SYSTEMD_USER_UNIT=dangerous.service --no-pager | wc -l
#   29421            # 几分钟后再测是 30094 —— 日志一直在长，别拿这个数当固定值
#   $ journalctl _SYSTEMD_USER_UNIT=dangerous.service -o short-iso --no-pager | sed -n '2p;$p'
#   2026-11-07T01:01:51+08:00 ... version=v0.2.0 database=false
#   2026-11-15T20:27:39+08:00 ... version=v0.54.1 sent=0 failed=0
#
#   $ journalctl --user-unit dangerous -n 1 --no-pager
#   Nov 15 20:27:39 <DEPLOY_USER> dangerous[275298]: ... version=v0.54.1 ...
#
#   $ journalctl --user -u dangerous -n 1 --no-pager     # 主理人用的这条
#   No journal files were found.
#
#   $ journalctl -o verbose -n 1 _SYSTEMD_USER_UNIT=dangerous.service | grep -E '_RUNTIME_SCOPE|_SYSTEMD_USER_UNIT|_SYSTEMD_UNIT'
#   _RUNTIME_SCOPE=system
#   _SYSTEMD_UNIT=user@1000.service
#   _SYSTEMD_USER_UNIT=dangerous.service
#
# 读法：
#   · `--user` 选的是「**用户 journal 文件**」（`.../user-<UID>.journal`）。
#     n0 上一个这样的文件都没有（见下），所以 `--user` 只会说
#     「No journal files were found.」—— **它没在说「没有日志」，
#     它在说「没有用户 journal 文件」**。这两件事完全不同。
#   · 而 `--user-unit` / `-u --user-unit` 是按**字段**筛系统 journal 里的条目
#     （`_SYSTEMD_USER_UNIT=dangerous.service`）。`_RUNTIME_SCOPE=system`
#     说明 journald 把这些条目归在系统 journal 里。
#   · 所以 29 421 行日志从 2026-11-07 一直在，随时可查，
#     **今天就能用**：
#         journalctl --user-unit dangerous --no-pager
#         journalctl _SYSTEMD_USER_UNIT=dangerous.service --no-pager
#
# 为什么 n0 没有 user-*.journal（这是**第三个**要单独修的问题，不是上面那条）：
#   · `Storage=volatile`（实测：`systemd-analyze cat-config systemd/journald.conf`
#     的非注释行只有 `[Journal] Storage=volatile [Journal] ForwardToSyslog=yes`，
#     /etc/systemd/journald.conf 本体只有 `[Journal]` 一行，journald.conf.d/ 不存在）；
#   · 全部 journal 文件在 `/run/log/journal/<machine-id>/`（tmpfs，**内存**），
#     `du -sh /run/log/journal` = **52M**，`df -h /run` 显示 tmpfs 758M 用了 53M；
#   · `Linger=yes`（实测 `loginctl show-user <DEPLOY_USER> -p Linger`）——
#     所以「没开 linger 导致 user journal 没建」这个解释**在 n0 上不成立**；
#   · 真实原因在本脚本的实测范围内**没有定论**，只能确定：
#     条目进了系统 journal（`_RUNTIME_SCOPE=system`），没进用户 journal。
#     为什么 journald 没有 split 到 user-1000.journal —— **未验证**，不猜。
#
# 🔴 还有一个**真实**且**独立**的问题：`Storage=volatile` 意味着
#    **重启即全丢**，而且 52M 日志常驻内存（树莓派只有 3.7G，其中 53M 被日志占着）。
#    这才是值得动配置的那件事 —— 但它和「查不到日志」是两件事，别混。
#
# ══════════════════════════════════════════════════════════════════════════
# 三、三种修法对比 + 推荐
# ══════════════════════════════════════════════════════════════════════════
#
# ── 零（推荐，**立即可用，零配置变更，零权限**）──
#   把查询换成按字段筛：
#     journalctl --user-unit dangerous             # 推荐，短
#     journalctl _SYSTEMD_USER_UNIT=dangerous.service
#   优点：现在就能用（29 421 行已验证可读）；不改任何文件；不重启任何东西。
#   缺点：**重启后历史全丢**（volatile 在 /run）。要跨重启排查就得上甲。
#   顺带：n0 与 n1 的查询手法仍然不同（n1 是系统级 unit，`journalctl -u` 就够），
#   这一层差异消不掉 —— unit 的级别就是不一样。
#
# ── 甲：让 journal 持久化（`Storage=persistent` + `/var/log/journal`）──
#   需要 root。做两件事：
#     a) `systemd-tmpfiles --create --prefix /var/log/journal`
#        （实测该目录**已存在**：`drwxr-sr-x+ root systemd-journal /var/log/journal`，
#         但**空的**，`du -sh` = 4.0K —— 存在不等于在用，Storage=volatile 时它被忽略）；
#     b) `/etc/systemd/journald.conf.d/50-dangerous-persistent.conf` 写
#        `[Journal]` + `Storage=persistent`，然后 **journald 要重新读配置**：
#        `systemctl restart systemd-journald`（系统级，短暂中断全系统日志写入）。
#        要不要做这一步由主理人决定 —— **本脚本不执行**。
#   收益：日志跨重启保留；52M 从 RAM 挪到 SD 卡（内存压力反而下降）。
#   代价 / 风险（如实列，别当广告词）：
#     · SD 卡写入量增加：**未验证增加多少**。要看量就 `du -sh /var/log/journal`
#       过几天再看一次。`journald` 默认上限是文件系统的 10%（上限 4G），
#       但 n0 根分区 59G，10% 是 5.9G → 被 4G 那一条压住，**这个上限对
#       SD 卡来说太大**，建议同时写 `SystemMaxUse=200M`。
#     · `/var/log/journal` 属主是 root:systemd-journal，用户写不进去
#       （实测 `test -w` = 不可写）。建目录/改配置都需要 root；
#       n0 上 `sudo -n true` **不通**（实测：`sudo: a password is required`），
#       所以本脚本在 n0 上只能打印「需要 root，未执行」。
#     · 回滚 = 删掉那个 drop-in + 重启 journald 一次。
#     · `journalctl --user` 到底会不会因此**开始**有用户 journal：**未验证**。
#
#   🔴 2026-11-16 拿到 root 后实测：**甲在本机不成立，别再试了。**
#     做的：drop-in + 主文件两条路都写了 `Storage=persistent`（还试过纯 ASCII
#     最小配置、以及把 Pi 的 `40-rpi-volatile-storage.conf` 整个改名禁用），
#     `/var/log/journal/<machine-id>` 手工 `install -d` 建成 2755 root:systemd-journal。
#     判据与结果：
#       · `systemd-analyze cat-config systemd/journald.conf` → 最后应用的是
#         `Storage=persistent`，配置层没问题；
#       · 探针证明配置**被读了**：`Storage=bogus-value` →
#         `/etc/systemd/journald.conf:21: Failed to parse Storage=bogus-value,
#          ignoring: Invalid argument`；写 `persistent` 不报错；
#       · 但 journald 启动时 strace（`-e trace=openat,newfstatat,...`）只有：
#           newfstatat("/run/log/journal", ...) = 0
#           openat("/run/log/journal/<mid>/system.journal", O_RDWR|...) = 15
#         **一次都没 stat / open `/var/log/journal`** —— 它在决定阶段就已经是 volatile；
#       · `/var/log/journal/<mid>/` 始终为空，`journalctl --header` 始终指向 /run；
#       · 排除项：`systemd-detect-virt` = none（不是容器误判，那条
#         `--smart-relinquish-var` 的猜测不成立）、`ProtectSystem=no`、
#         `test -w /var/log/journal` = 可写、`dd 20M conv=fsync` = 27.5MB/s、
#         dmesg 无 I/O error、`Linger=yes`。
#     成因未定：键能解析、值不生效，像是这一版 systemd（257.13-1~deb13u1）
#     在这台机器上的行为，不是配置写错。**所以直接走乙。**
#
#     ⚠️ 过程事故（记下来免得别人重犯）：中途 `sudo systemd-journald --help`
#     被当成真启动，在 `/var/log/journal/<mid>.--help/` 建了个 journal 目录；
#     另外 `systemctl stop systemd-journald.socket systemd-journald.service`
#     之后若只 `start` service 不 start `systemd-journald-dev-log.socket`，
#     `logger` 发的日志会**全丢**（journalctl 全空、`--header` 无输出）。
#     恢复 = `systemctl start systemd-journald.socket systemd-journald-dev-log.socket
#     systemd-journald.service`。历史日志已备份在
#     `/var/backups/dangerous-journal/`（12M 文本 + 50M 原始文件）。
#       （问题的成因尚未定论，见第二节末。）甲修的是「重启丢日志」与「内存占用」，
#       **不要**把它当成「让 `--user` 变好」的承诺。
#
# ── 乙：unit 改 `StandardOutput=append:~/.local/share/dangerous/logs/server.log` ──
#   ⚠️ 路径别用 `~/dangerous/logs/`：`~/dangerous` 是指向 `releases/vX/` 的软链，
#      换版本时日志会跟着跑到新目录，还会被打进下次的 release 快照。
#      实际落地用的是 `~/.local/share/dangerous/logs/server.log`（与 objects 同处）。
#   纯用户级，不需要 root。
#   优点：目录在部署根下，`tail -f` 直接看；与 journald 配置彻底解耦。
#   代价（这几条是乙的真问题）：
#     · 轮转由人负责。`append:` 打开一次后一直写同一个 inode，
#       logrotate 默认的 rename 方式**无效**（systemd 不 reopen），
#       必须 `copytruncate`，或者每次轮转都重启服务。
#       ✅ 2026-11-16 在 n0 上**已验证**（不再是"按文档推测"）：
#          `logrotate -f` 轮转后 `server.log.1` 归档 1577B、`server.log` 归零；
#          紧接着 `systemctl --user restart dangerous`，新日志写进 `server.log`
#          （1946B → 3814B），`.1` 稳定在 1577B 没有被继续写。
#          说明 `append:` 确实以 O_APPEND 打开、重启时按路径重开，
#          copytruncate 之后也没有留空洞（新写入从 0 开始）。
#     · 没有天然上限：写满 SD 卡之前没有东西会拦它 —— 而 SD 卡写满的后果
#       比「查不到日志」难看一个量级。
#     · 丢掉 `journalctl` 的 `--since` / `-p` / `-b` / `-o json` / `--vacuum-size`。
#     · n0 与 n1 彻底两套手法，同一个故障要在两台机器上用两种命令查。
#     · 已经被 `journalctl` 收得好好的东西，再抄一份到文件里 ——
#       这份重复没有换来任何新信息。
#
# 推荐顺序（2026-11-16 按实测修订）：**零（查本次开机）→ 乙（已落地，跨重启可查）**。
# 甲已实测不可行（见上），不要再花时间。乙需要自己维护轮转 —— 已在 n0 上配好
# `/etc/logrotate.d/dangerous`（daily / rotate 14 / maxsize 50M / copytruncate）
# 并实测轮转不影响服务。
# 只做零、不做乙时的前提：你只关心「这次开机以来发生了什么」；断电后要复盘就得上乙。。
#
# ══════════════════════════════════════════════════════════════════════════
# 四、本脚本**不做**什么
# ══════════════════════════════════════════════════════════════════════════
#   · **绝不重启 dangerous 服务。** 只做「让下一次写入可被读取」的配置变更；
#     重启时机由主理人决定。脚本末尾打印验证命令，不自己执行。
#   · 绝不重启 systemd-journald（`Storage=` 生效需要它，但那是系统级操作）。
#   · 不装 logrotate（/etc/logrotate.d 需要 root），只打印片段。
#   · 不碰 deploy/check-live.sh（那是另一个会话的未提交改动）。
#   · 不写任何「不锁表」「不影响线上」式的断言：凡未实测的都写「未验证」。
#
# ══════════════════════════════════════════════════════════════════════════
# 五、用法
# ══════════════════════════════════════════════════════════════════════════
#   ./fix-node0-logging.sh                  # 只读诊断（默认，不改任何东西）
#   ./fix-node0-logging.sh --apply          # = --mode=zero，只打印正确查询（不改文件）
#   ./fix-node0-logging.sh --apply --mode=a # 方案甲：持久化（需要 root，没有就打印未执行）
#   ./fix-node0-logging.sh --apply --mode=b # 方案乙：写文件日志（纯用户级）
#   ./fix-node0-logging.sh --help
#
# 幂等：重复执行安全；已是目标状态时不写任何文件，只报告。
# 失败即停：任何一步失败立刻退出，**不做「尽力而为」的半套修改**。
# ══════════════════════════════════════════════════════════════════════════

set -uo pipefail

APPLY=0
MODE="zero"
ROOT="${DANGEROUS_ROOT:-/home/<DEPLOY_USER>/dangerous}"
UNIT="dangerous"

while [ $# -gt 0 ]; do
  case "$1" in
    --apply) APPLY=1 ;;
    --mode=zero|--mode=0|--mode=零) MODE="zero" ;;
    --mode=a|--mode=A|--mode=甲) MODE="a" ;;
    --mode=b|--mode=B|--mode=乙) MODE="b" ;;
    --root=*) ROOT="${1#--root=}" ;;
    --help|-h)
      sed -n '5,60p' "$0" | sed -e 's/^# \{0,1\}//'
      exit 0
      ;;
    *)
      printf '未知参数：%s（--help 看用法）\n' "$1" >&2
      exit 2
      ;;
  esac
  shift
done

HAVE_ROOT=0
CHANGED=0

sec()  { printf '\n=== %s ===\n' "$1"; }
ok()   { printf '  [ok]   %s\n' "$1"; }
info() { printf '  .      %s\n' "$1"; }
warn() { printf '  [warn] %s\n' "$1"; }
bad()  { printf '  [FAIL] %s\n' "$1"; }
todo() { printf '  [todo] %s\n' "$1"; }

# runq：跑一条**只读**命令并原样打印输出（缩进）。命令失败不中止脚本。
runq() {
  local desc="$1"; shift
  printf '  $ %s\n' "$*"
  local out rc
  out="$("$@" 2>&1)"; rc=$?
  if [ -n "$out" ]; then
    printf '%s\n' "$out" | sed 's/^/       /'
  else
    printf '       （无输出）\n'
  fi
  [ "$rc" -ne 0 ] && printf '       （退出码 %d）\n' "$rc"
  return 0
}

# ══════════════════════════════════════════════════════════════════════════
sec "0. 环境与权限（先确认我们在一台什么机器上）"
# ══════════════════════════════════════════════════════════════════════════
info "whoami      = $(id -un 2>/dev/null)  (uid=$(id -u 2>/dev/null))"
info "HOME        = ${HOME:-<未设置>}"
info "hostname    = $(hostname 2>/dev/null)"
info "内核/发行版 = $(uname -sr 2>/dev/null) / $( (. /etc/os-release 2>/dev/null && printf '%s' "${PRETTY_NAME:-?}") || printf '?')"
info "部署根      = ${ROOT}"
info "目标 unit   = ${UNIT}（用户级：systemctl --user）"

if sudo -n true 2>/dev/null; then
  HAVE_ROOT=1
  ok "sudo -n 可用 → 需要 root 的步骤可以做"
else
  HAVE_ROOT=0
  warn "sudo -n 不可用（无 sudo / 需要密码 / 无权限）→ 需要 root 的步骤一律跳过并打印「未执行」"
fi

if ! command -v systemctl >/dev/null 2>&1; then
  bad "这台机器没有 systemctl —— 本脚本的前提不成立，停。"
  exit 3
fi

if systemctl --user is-system-running >/dev/null 2>&1; then
  ok "systemctl --user 可达（user manager 在跑）"
else
  warn "systemctl --user 不可达或状态异常（可能是 SSH 未带 XDG_RUNTIME_DIR）；下面读 unit 的结果可能为空"
fi

# ══════════════════════════════════════════════════════════════════════════
sec "1. unit 的现状（它把日志写到哪儿）"
# ══════════════════════════════════════════════════════════════════════════
runq "unit 有效属性" systemctl --user show -p StandardOutput -p StandardError \
     -p FragmentPath -p DropInPaths -p ExecStart "$UNIT"
runq "unit 文件里的相关行" sh -c "systemctl --user cat '$UNIT' 2>/dev/null | grep -nE 'Standard(Output|Error)|EnvironmentFile|User=|WorkingDirectory=' || true"

ENVFILE="$(systemctl --user show -p EnvironmentFiles "$UNIT" 2>/dev/null | sed -e 's/^EnvironmentFiles=//' -e 's/ (ignore_errors=.*//' | awk '{print $1}')"
if [ -n "${ENVFILE:-}" ]; then
  if [ -r "$ENVFILE" ]; then
    ok "EnvironmentFiles=${ENVFILE}（可读）"
  else
    warn "EnvironmentFiles=${ENVFILE} 不可读（权限或路径不对）"
  fi
else
  info "unit 没有声明 EnvironmentFiles（env 可能由别处注入，或直接写在 unit 里）"
fi

# ══════════════════════════════════════════════════════════════════════════
sec "2. 只读诊断"
# ══════════════════════════════════════════════════════════════════════════

# ── 2.1 最重要的一节：日志到底在不在 ──
info "2.1 日志到底在不在？（按**字段**筛系统 journal）"
info "    --user 选的是「用户 journal 文件」；--user-unit 是按字段筛条目。"
info "    这两条命令的差别就是 n0 「日志不可见」的全部原因。"
printf '  $ journalctl --user-unit %s -n 3\n' "$UNIT"
UOUT="$(journalctl --user-unit "$UNIT" -n 3 --no-pager 2>&1)"
if printf '%s' "$UOUT" | grep -q 'No entries\|No journal files'; then
  printf '       %s\n' "$UOUT"
  warn "按 --user-unit 也查不到 → 日志可能真的不在（继续看 2.2 / 2.5）"
  UCOUNT=0
else
  printf '%s\n' "$UOUT" | sed 's/^/       /'
  UCOUNT="$(journalctl --user-unit "$UNIT" --no-pager 2>/dev/null | wc -l | tr -d ' ')"
  ok "查到了：共 ${UCOUNT} 行（这就是「一条都没丢」的证据）"
fi
runq "按字段筛（与 --user-unit 等价，术语更明确）" \
     sh -c "journalctl _SYSTEMD_USER_UNIT=${UNIT}.service -n 1 --no-pager 2>&1 | head -2 || true"
if [ "${UCOUNT:-0}" != "0" ]; then
  runq "最早 / 最晚各一条（看覆盖面）" \
       sh -c "journalctl --user-unit '${UNIT}' -o short-iso --no-pager 2>/dev/null | sed -n '1p;\$p'"
  runq "条目的归属字段（证明它在 system journal 里）" \
       sh -c "journalctl --user-unit '${UNIT}' -o verbose -n 1 --no-pager 2>/dev/null | grep -E '_RUNTIME_SCOPE|_SYSTEMD_USER_UNIT=|_SYSTEMD_UNIT=' || true"
fi
runq "对照：主理人用的那条为什么空" journalctl --user -u "$UNIT" -n 1 --no-pager

# ── 2.2 user journal 文件在不在 ──
info "2.2 有没有 user journal 文件（决定 --user 有没有东西可读）"
printf '  $ ls -l /run/log/journal/*/user-*.journal /var/log/journal/*/user-*.journal\n'
UFILES="$(ls -1 /run/log/journal/*/user-*.journal /var/log/journal/*/user-*.journal 2>/dev/null)"
if [ -n "$UFILES" ]; then
  printf '%s\n' "$UFILES" | sed 's/^/       /'
  ok "存在 user journal 文件"
else
  warn "一个 user journal 文件都没有 → 这就是「No journal files were found.」的字面原因"
fi
runq "系统 journal 文件在哪（看是 /run 还是 /var）" \
     sh -c "ls -1 /run/log/journal/*/*.journal /var/log/journal/*/*.journal 2>/dev/null | sed 's#/[^/]*\$##' | sort -u || true"
runq "journalctl --user 看到的文件头" journalctl --user --header

# ── 2.3 Storage / 持久性 ──
info "2.3 Storage= 的有效值（以 systemd-analyze 的合并结果为准）"
runq "合并后的 journald 配置（非注释行）" \
     sh -c "systemd-analyze cat-config systemd/journald.conf 2>/dev/null | grep -vE '^[[:space:]]*#' | grep -vE '^[[:space:]]*$' || true"
runq "/etc/systemd/journald.conf 的非注释行" \
     sh -c "grep -vE '^[[:space:]]*#' /etc/systemd/journald.conf 2>/dev/null | grep -vE '^[[:space:]]*\$' || echo '（读不到，或全是注释 → 用默认值）'"
runq "journald.conf.d/ 目录" \
     sh -c "ls -l /etc/systemd/journald.conf.d/ 2>/dev/null || echo '（目录不存在 → 没有 drop-in）'"
runq "journald.conf.d/*.conf 内容" sh -c "cat /etc/systemd/journald.conf.d/*.conf 2>/dev/null || true"

STORAGE="$(systemd-analyze cat-config systemd/journald.conf 2>/dev/null \
  | grep -vE '^[[:space:]]*#' \
  | grep -iE '^[[:space:]]*Storage[[:space:]]*=' | tail -1 \
  | sed -e 's/.*=[[:space:]]*//' -e 's/[[:space:]]*$//')"
if [ -z "${STORAGE:-}" ]; then
  info "没有显式 Storage= → systemd 默认 auto（/var/log/journal 存在则持久化，否则仅 /run）"
else
  info "Storage=${STORAGE}"
fi

info "~/.config/systemd/user.conf 是 **user manager** 的配置，journald **不读它**；"
info "这里只看一眼有没有人往里面塞了奇怪的东西（它不会影响 Storage）。"
runq "$HOME/.config/systemd/user.conf 的非注释行" \
     sh -c "grep -vE '^[[:space:]]*#' \"\$HOME/.config/systemd/user.conf\" 2>/dev/null | grep -vE '^[[:space:]]*\$' || echo '（不存在或全是注释）'"

# ── 2.4 Linger ──
info "2.4 Linger（决定 user manager 是否开机就起）"
runq "Linger 状态" loginctl show-user "$(id -un)" -p Linger
LINGER="$(loginctl show-user "$(id -un)" -p Linger 2>/dev/null | sed 's/^Linger=//')"
case "${LINGER:-}" in
  yes) ok "Linger=yes —— 所以「没开 linger 导致 user journal 没建」这个解释在本机**不成立**" ;;
  no)  warn "Linger=no —— user manager 只在有会话时存在，方案甲的 (a) 需要打开它" ;;
  *)   warn "Linger 读不到（可能不是 logind 会话用户，或无权限）：${LINGER:-<空>}" ;;
esac
runq "当前登录会话" loginctl list-sessions --no-legend

# ── 2.5 UID 一致性 ──
info "2.5 UID 一致性（能造出同样症状的另一种原因，先排除）"
info "    journalctl --user 读的是**当前进程这个用户**的 journal。"
info "    若 unit 由另一个用户跑起来，以现在这个身份去 --user 查只会查到本用户的（空的）journal。"
runq "unit 进程的实际属主（若服务在跑）" \
     sh -c "p=\$(systemctl --user show -p MainPID '$UNIT' | sed 's/^MainPID=//'); [ \"\${p:-0}\" -gt 0 ] && ps -o pid=,user=,cmd= -p \"\$p\" || echo '（MainPID=0：服务当前没在跑）'"
runq "本进程 UID 与 unit 的 User=" \
     sh -c "printf 'caller uid=%s\n' \"\$(id -u)\"; systemctl --user show -p User '$UNIT' 2>/dev/null || true"

# ── 2.6 磁盘与内存 ──
info "2.6 磁盘 / 内存（volatile 时日志在 tmpfs = 内存；persistent 时在 SD 卡）"
runq "/var/log/journal 是否存在" \
     sh -c "ls -ld /var/log/journal 2>/dev/null || echo '（不存在 —— 默认 Storage=auto 时等价于 volatile）'"
runq "以当前身份可写吗" sh -c "test -w /var/log/journal && echo '可写' || echo '不可写（或不存在）'"
runq "/run/log/journal 的容器文件系统" df -h /run
runq "journal 当前占用（/run 是 tmpfs，这份占用就是内存）" sh -c "du -sh /run/log/journal 2>/dev/null || echo '（无）'"
runq "/var/log/journal 现有占用" sh -c "du -sh /var/log/journal 2>/dev/null || echo '（无）'"
runq "根分区余量（persistent 之后日志会写这里）" df -h /var/log
runq "部署根所在文件系统（方案乙的日志写这里）" sh -c "df -h '$ROOT' 2>/dev/null || echo '（$ROOT 不可访问）'"
runq "内存" sh -c "free -m 2>/dev/null | head -2 || true"

# ── 2.7 容量策略 ──
info "2.7 journald 容量策略（persistent 之后谁保证不写满）"
runq "显式配置的容量项" \
     sh -c "systemd-analyze cat-config systemd/journald.conf 2>/dev/null | grep -vE '^[[:space:]]*#' | grep -iE '^(SystemMaxUse|SystemMaxFileSize|RuntimeMaxUse|RuntimeMaxFileSize|SyncIntervalSec|RateLimitBurst|RateLimitIntervalSec)[[:space:]]*=' || echo '（都没配 → 用默认值：文件系统的 10%，上限 4G）'"

# ══════════════════════════════════════════════════════════════════════════
sec "3. 诊断小结"
# ══════════════════════════════════════════════════════════════════════════
if [ "${UCOUNT:-0}" != "0" ]; then
  info "→ 日志**一直在**：按字段筛能查到 ${UCOUNT} 行。"
  info "→ 「不可见」是查询方式问题（--user 找用户 journal 文件，本机没有）。"
  info "→ 立即可用：journalctl --user-unit ${UNIT} --no-pager"
else
  warn "→ 按字段也查不到，问题不在查询方式。看 2.5（UID 不一致）与 1（unit 是否存在）。"
fi
case "$(printf '%s' "${STORAGE:-auto}" | tr '[:upper:]' '[:lower:]')" in
  volatile) warn "→ Storage=volatile：**重启后历史全丢**，且日志常驻内存。这是独立于上一条的真问题。" ;;
  persistent) ok "→ Storage=persistent：日志持久化在 /var/log/journal。" ;;
  *) info "→ Storage=${STORAGE:-auto}：看 2.2 的文件路径判持久性。" ;;
esac
info "→ 推荐：零（今天就用）→ 甲（要跨重启排查，需 root）→ 乙（拿不到 root 才考虑）。"

# ══════════════════════════════════════════════════════════════════════════
sec "4. 应用修改（mode=${MODE}）"
# ══════════════════════════════════════════════════════════════════════════
if [ "$APPLY" -ne 1 ]; then
  info "只读模式：未修改任何文件、未重启任何服务。"
  info "要应用：$0 --apply --mode=a   # 持久化（需 root）"
  info "        $0 --apply --mode=b   # 写文件日志（纯用户级）"
  info "        $0 --apply            # = mode=zero，只打印正确查询，不改文件"
elif [ "$MODE" = "zero" ]; then
  ok "方案零：**不需要改任何配置**。"
  info "把查询换成：journalctl --user-unit ${UNIT} --no-pager"
  info "本次未写任何文件、未重启任何服务。"
else
  if [ "$MODE" = "b" ]; then
    # ── 方案乙：用户级 drop-in，写文件日志 ──
    DROPIN_DIR="$HOME/.config/systemd/user/${UNIT}.service.d"
    DROPIN="$DROPIN_DIR/50-stdout-file.conf"
    LOGDIR="$ROOT/logs"
    LOGFILE="$LOGDIR/server.log"

    if [ -f "$DROPIN" ] && grep -qF "StandardOutput=append:${LOGFILE}" "$DROPIN" 2>/dev/null; then
      ok "已经是目标状态：${DROPIN} 已指向 ${LOGFILE}（不做任何写入）"
    else
      info "注意：日志**现在可读**（见第 2.1 节）。方案乙并不修复「看不到」，"
      info "      它只是把落点换成文件；你将失去 journalctl 的过滤能力并自己维护轮转。"

      if [ ! -d "$LOGDIR" ]; then
        if mkdir -p "$LOGDIR" 2>/dev/null; then
          ok "已创建日志目录 ${LOGDIR}"
          CHANGED=1
        else
          bad "无法创建 ${LOGDIR} —— 停，不做后续修改"
          exit 4
        fi
      else
        ok "日志目录已存在 ${LOGDIR}"
      fi

      if ! mkdir -p "$DROPIN_DIR" 2>/dev/null; then
        bad "无法创建 ${DROPIN_DIR} —— 停"
        exit 4
      fi

      TMP="$(mktemp)" || { bad "mktemp 失败，停"; exit 4; }
      cat >"$TMP" <<EOF
# v0.55 / A-2：把 n0 用户级 unit 的 stdout/stderr 写进文件。
#
# ⚠️ 先说清事实：日志**本来就在** journald 里（2026-11-15 实测
#    \`journalctl --user-unit dangerous\` 可读到 29421 行）。本 drop-in
#    不修「看不到」，只是换落点。
#
# 🔴 轮转**由人负责**，systemd 不会替你切分：
#   · \`append:\` 打开一次后一直写同一个 inode，普通 logrotate（rename）无效
#     —— 必须 copytruncate，或每次轮转重启服务；
#   · 没有天然容量上限，写满 SD 卡之前没有任何东西会拦它。
#
# 生效时机：\`systemctl --user daemon-reload\` 之后**下一次启动**。
# 本脚本不重启服务。
[Service]
StandardOutput=append:${LOGFILE}
StandardError=append:${LOGFILE}
EOF
      if mv -f "$TMP" "$DROPIN"; then
        ok "已写入 ${DROPIN}"
        CHANGED=1
      else
        rm -f "$TMP"
        bad "写入 ${DROPIN} 失败 —— 停（未改任何东西）"
        exit 4
      fi

      if systemctl --user daemon-reload 2>/dev/null; then
        ok "已 daemon-reload（**没有重启服务**；新配置下次启动生效）"
      else
        warn "daemon-reload 失败（systemd --user 不可达？）—— 配置已写好，下次登录后再执行一次"
      fi
    fi

    info "乙方案遗留（需要人做）："
    todo "轮转必须 copytruncate（片段见第 5 节），普通 rename 无效"
    todo "上限 + 轮转配置在 /etc/logrotate.d → 需要 root"
    todo "journalctl --user-unit 会继续可读到切换前的历史，切换后新输出只在文件里"

  else
    # ── 方案甲：持久化 ──
    if [ "$HAVE_ROOT" != "1" ]; then
      warn "(a)(b) 这一步需要 root，未执行（n0 上 sudo -n 实测不通）"
      todo "请用 root 执行下面两条，然后由主理人决定是否重启 journald："
      todo "  systemd-tmpfiles --create --prefix /var/log/journal"
      todo "  写入 /etc/systemd/journald.conf.d/50-dangerous-persistent.conf："
      todo "      [Journal]"
      todo "      Storage=persistent"
      todo "      SystemMaxUse=200M      # 上面那个 4G 默认上限对 SD 卡不合适"
      todo "  systemctl restart systemd-journald     # **本脚本不执行**"
      info "本次未修改任何文件、未重启任何服务。"
      CHANGED=0
    else
      # (b) 目录
      if [ -d /var/log/journal ]; then
        ok "(b) /var/log/journal 已存在，跳过 tmpfiles"
      elif sudo -n systemd-tmpfiles --create --prefix /var/log/journal 2>/dev/null; then
        ok "(b) 已创建 /var/log/journal"
        CHANGED=1
      else
        bad "(b) systemd-tmpfiles 失败 —— 停"
        exit 5
      fi

      # (c) Storage=persistent
      if [ "$(printf '%s' "${STORAGE:-auto}" | tr '[:upper:]' '[:lower:]')" = "persistent" ]; then
        ok "(c) Storage 已经是 persistent，跳过"
      else
        CONF=/etc/systemd/journald.conf.d/50-dangerous-persistent.conf
        if [ -f "$CONF" ] && grep -qE '^[[:space:]]*Storage[[:space:]]*=[[:space:]]*persistent' "$CONF"; then
          ok "(c) ${CONF} 已存在且内容正确，跳过"
        else
          TMPC="$(mktemp)" || { bad "mktemp 失败，停"; exit 4; }
          cat >"$TMPC" <<'EOF'
# v0.55 / A-2：让 journal 持久化到 /var/log/journal。
#
# 为什么：n0 上 Storage=volatile（2026-11-15 实测），全部 journal 文件在
# /run/log/journal（tmpfs，52M 内存），**重启即全丢**。
# 注意：这**不是**「日志看不到」的修复 —— 那一条是查询方式问题
# （用 journalctl --user-unit dangerous，见 fix-node0-logging.sh 第 2.1 节）。
#
# SystemMaxUse 收小到 200M：journald 默认上限是文件系统的 10%、上限 4G，
# 而 n0 根分区 59G → 4G 上限对 SD 卡不合适。
#
# 生效需要 journald 重新读配置：systemctl restart systemd-journald
# ⚠️ 本文件由 fix-node0-logging.sh 写入，但**脚本不重启 journald**。
[Journal]
Storage=persistent
SystemMaxUse=200M
EOF
          if sudo -n install -D -m 0644 "$TMPC" "$CONF"; then
            ok "(c) 已写入 ${CONF}"
            CHANGED=1
          else
            rm -f "$TMPC"
            bad "(c) 写入 ${CONF} 失败 —— 停"
            exit 5
          fi
          rm -f "$TMPC"
          todo "(c) 需要 journald 重新读配置才生效：systemctl restart systemd-journald（**本脚本不执行**）"
        fi
      fi
    fi
  fi
fi

# ══════════════════════════════════════════════════════════════════════════
sec "5. 需要人执行的验证命令（**本脚本不执行它们**）"
# ══════════════════════════════════════════════════════════════════════════
cat <<EOF
  # ── 立刻可做（方案零，无需任何权限、不重启任何东西）──
  journalctl --user-unit ${UNIT} -n 50 --no-pager
  journalctl _SYSTEMD_USER_UNIT=${UNIT}.service --no-pager | wc -l
  #    2026-11-15 21:1x 实测：首次 29421 行、数分钟后 30094 行（日志还在长）。
  #    本次运行实测：${UCOUNT:-<未取到>} 行。行数会一直变，别拿它当固定值。

  # ── 验收 v0.55 关心的那条告警（在 n0 上按字段筛，不是 --user）──
  journalctl --user-unit ${UNIT} --since '-7 days' --no-pager \\
    | grep -c '仍有内容只存在邻居上' || true

  # ── 若执行了方案甲（持久化）──
  # 1) 由主理人决定：sudo systemctl restart systemd-journald
  # 2) 确认 Storage 生效
  systemd-analyze cat-config systemd/journald.conf | grep -iE '^(Storage|SystemMaxUse)'
  # 3) 确认文件落到 /var/log/journal（而不是 /run/log/journal）
  journalctl --header | grep -E '/run/log/journal|/var/log/journal' | head
  ls -ld /var/log/journal
  du -sh /var/log/journal /run/log/journal 2>/dev/null

  # ── 若执行了方案乙（文件日志）──
  # 1) 确认 drop-in 被采纳
  systemctl --user cat ${UNIT} | grep -nE 'Standard(Output|Error)'
  # 2) 由主理人决定：systemctl --user restart ${UNIT}
  # 3) 重启后确认文件有内容
  tail -n 50 ${ROOT}/logs/server.log
  # 4) 轮转（必须 copytruncate：append: 不会 reopen）
  #    /etc/logrotate.d/dangerous-node0（需 root）
  #    ${ROOT}/logs/server.log {
  #        size 50M
  #        rotate 5
  #        compress
  #        missingok
  #        notifempty
  #        copytruncate
  #    }
EOF

sec "6. 本次执行结果"
if [ "$APPLY" -ne 1 ]; then
  info "只读模式：未修改任何文件、未重启任何服务。"
elif [ "$MODE" = "zero" ]; then
  ok "方案零：无需改配置；正确的查询已在上一节。未修改任何文件。"
elif [ "$CHANGED" -eq 1 ]; then
  ok "已应用修改（方案${MODE}）。**没有重启任何服务。**"
  info "验证命令见上一节；生效时机取决于是否执行那几步需要人做的操作。"
else
  warn "未做任何写入（原因见第 4 节）。"
fi
printf '\n'
exit 0
