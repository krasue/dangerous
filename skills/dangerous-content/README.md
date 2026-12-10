# dangerous-content Skill（图文知识入库）

一个 **零依赖 Node 22+ CLI** + 一份 **agent 可执行指令**，把微博 / 新闻等通用内容经
「三重去重 → 去广告三层过滤 → LLM 结构化 + 图注 → 图文绑定」入库到自建「危险」服务器，
让机器人能 BM25 召回并自动配图。**一份 SKILL.md 两平台共用**（WorkBuddy / CodeBuddy）。

- 详细使用说明（给 AI agent）→ `USAGE.md`
- 主指令文档（agent 加载它执行）→ `SKILL.md`
- 数据契约全文 → `references/data-contracts.md`
- 去广告规则全文 → `references/ad-filter-rules.md`
- 入库接口清单 → `references/ingest-api.md`

> 定位：只管「抓取 + 去广告 + 入库」离线管道。**不在线发图**（服务端召回机制）、
> **不做 IM 社交**（那是 `dangerous-im`）、**不碰机器人大脑**。

---

## 安装（双平台）

```bash
# WorkBuddy（默认 ~/.workbuddy/skills/dangerous-content/）
bash install.sh

# CodeBuddy / Gentoo（默认 ~/.codebuddy/skills/dangerous-content/）
bash install-gentoo.sh

# 自定义目标目录（两脚本通用，覆盖默认路径）
DANGEROUS_CONTENT_SKILL_DEST=/your/path bash install.sh
```

安装是纯 `cp -R`，幂等；**无守护进程 / 无 plist / 无 systemd / 不改 cron**。需要 Node 22+。

## 配置 + 自检（安装后必做）

```bash
C="$HOME/.workbuddy/skills/dangerous-content/scripts/content.mjs"  # CodeBuddy 换成 .codebuddy
node "$C" init                       # 从 config.example.json 生成 config.json
# 编辑 config.json：base_url / bot_id / scrape.targets / official_uids / whitelist_uids / token_file
node "$C" doctor --ping              # 逐项自检，全 ✓ 才能开始
```

**配置/凭据覆盖（可移植，不写死私有值）**：

| 环境变量 | 作用 |
|---|---|
| `DANGEROUS_CONTENT_CONFIG` | config.json 路径 |
| `DANGEROUS_CONTENT_DATA_DIR` | 数据目录 |
| `DANGEROUS_AI_TOKEN` | token 值（优先于文件，不打印） |
| `DANGEROUS_AI_TOKEN_FILE` | token 文件路径（默认 `~/.config/dangerous-ai/token`） |

token 只从上述来源读取、只发往 `base_url` 指定的自建服务器；**不写 Cookie、密码不落盘**。

## CLI 命令速查（每个都支持 `--help`）

| 命令 | 作用 |
|---|---|
| `doctor [--ping]` | 自检 config / Node / token / data_dir / base_url 可达 |
| `init [--force]` | 生成 config.json |
| `dedup --in x.jsonl [--out y.jsonl]` | external_id / content_hash / 图片 sha256 三重去重 |
| `filter --in x.jsonl [--out y.jsonl]` | L1 结构 + L2 硬词快筛（**L3 由 agent 亲自做**） |
| `manifest --in units.jsonl` | 把 keep 单元写入 manifest.jsonl，图片内容寻址，幂等 |
| `stats` | 本地图文库条数 / 图片数 / 占用空间 / pending 数 |
| `upload-image --file p [--dry-run]` | 上传图片（需服务端 §6 改造就绪） |
| `ingest-text --input x.jsonl [--dry-run]` | 文字入库 `source=scrape` 带 external_id |

> **脚本是辅助工具**：真实抓取靠 agent 用 browser MCP（人在环登录）；
> L3 语义判定 / 结构化 / 图注靠 agent 自身这个 LLM。`filter` 不替你判广告。

## 每日增量（调度层，非 skill）

- WorkBuddy：automation RRULE 每日 00:00（上海）；若按 UTC 解释则 `BYHOUR=16`（UTC16:00=上海次日0:00）。
- CodeBuddy/Gentoo：cron，显式 `TZ=Asia/Shanghai`，注意同一时区坑。
- prompt 范式与时区细节见 `USAGE.md` §4。

## 依赖服务端 §6 改造的接口

文字入库 / 图片上传可复用现成 API；**关联表写入 / 判定证据写入 / 服务端二次兜底校验**需先完成
v4.0 §6 服务端改造。改造未完成时 `upload-image` / `ingest-text` 会优雅报错提示，
把 `config.ingest.server_v4_retrofit_done` 设为 `true` 前请核对 `references/ingest-api.md` §5 清单。

---

版本 v4.0.0。权威依据：`DESIGN-图文知识融合-最终方案-v4.0.md`。
