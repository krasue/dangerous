-- ═══════════════ 0046_image_blob_stored_sha256.sql · v0.55 ═══════════════
-- 给 image_blobs 加一列 stored_sha256：**落盘那份明文字节的摘要**。
--
-- ── 一句话 ──
-- 现有 `sha256` 列表示「上传用户的原图摘要」，它**不是**落盘字节的摘要。
-- 跨节点回源拿的是落盘字节，却拿它去比 `sha256` —— 只要上传时那张图被
-- 重编码过，就必然不符。本迁移加一列专库存盘摘要，`sha256` 一个字不改。
--
-- ── 为什么必须加这一列（不是洁癖，是线上 1307 条告警）──
-- 两条写路径对不上：
--   · httpapi/media.go:385 `digest := media.SHA256(decoded.Original)`
--     → 落进 `image_blobs.sha256`。`Original` 按 media/image.go:76 的定义是
--       「原图字节（仅用于 SHA256 幂等重传，不下发）」；
--   · httpapi/media.go:398 `app.MsgCipher.Seal(decoded.Bytes, …)`
--     → 落盘的密文里装的是 `Bytes`（重编码 / 缩放后的字节）。
-- （行号按 v0.54.1 之后的 HEAD 3a9a408 核过。任务书里写的是 380 / 390 / 82 /
--   federation_blob.go:158，比实际小 5 / 8 / 1 —— 那些是旧快照的行号。）
-- `media/image.go` 的 DecodeAutoOrient 有四个分支，只有**重编码**那一条
-- （第 4 分支：解码 + 等比缩到 ImageMaxSide + 统一 JPEG）会让
-- `Original != Bytes`。三条透传分支（GIF / 达标 PNG / 达标无旋转 JPEG）
-- 里两者是同一份字节，摘要相等 —— 这正是这个 bug 能藏 28 个版本的原因：
-- 前端会把图压到 1600 以内再传，绝大多数图片走的就是透传。
--
-- 生产证据（n1 journal，2026-11-11 起，到 2026-11-15 20:38 累计 1307 次）：
--   blob_01a1b659717818ea4c964cbe3d5a: 回源摘要不符：
--   期望 e8adbeee…（= n0 上 image_blobs.sha256，原图摘要）
--   实际 9461432c…（= 回源拿到的明文，即 n0 落盘那份字节的摘要）
-- 而 httpapi/federation_blob.go 原第 157–160 行拿「实际」去比 b.SHA256（原图摘要）
-- —— 这条路径从 v0.27.0 起**一次都没成功过**（n1 上 origin_node IS NOT NULL
-- 的行数 = 1，成功率 0）。本机读图不走这条校验，所以一直没暴露。
--
-- ── 为什么不让 `sha256` 直接改成存落盘摘要 ──
-- `ProbeImageBlobBySHA256`（store/media_meta.go）的幂等去重靠它：弱网下客户端
-- 会把同一张图重传多次，判据是「同一 owner + 同一会话 + 同 sha256 且未过期」。
-- 那个「同」是**用户视角的同一张图**，即原图；换成落盘摘要会让「同一张原图在
-- 不同压缩参数下产生不同落盘字节」时去重失效。两列语义不同，必须分开。
--
-- ── 为什么 NULL 而不是 NOT NULL DEFAULT '' ──
-- 存量行（v0.55 之前写入的所有 blob）**拿不到这个值**：字节已经落盘，原图
-- 早就不在了，无法反推。给一个假值（空串 / 全 0）比给 NULL 更糟 —— 读路径
-- 会把假值当成真摘要去比对，失败现象与这次事故一模一样。NULL 是诚实的
-- 「我不知道」，读路径按「退化路径」处理（见 federation_blob.go 的注释）。
--
-- ── 锁与回滚 ──
-- `ADD COLUMN`（无可变的默认值）在 PG ≥ 11 上只改元数据、不重写表，
-- 取的是 **ACCESS EXCLUSIVE**，与 0045 的 ADD CONSTRAINT 同一把锁；
-- 本文件在**单个事务**里执行（store.go 的 applyOne 把整份文件交给一次
-- tx.Exec），所以这把锁持有到 COMMIT。窗口是 µs 级、与行数无关
-- （前提：默认值非易失；本列**没有**默认值）。
-- ⚠️ 上面「只改元数据 / 与行数无关」是 PG 文档事实；本文件的**执行**已在
--    真库上验过（见 E 段），但那一版验的是「能跑通、自检会红」，
--    **没有**在几十万行的大表上量过锁等待 —— 别把文档结论当成实测数字。
--
-- ══════════════════════════════════════════════════════════════════
-- A. 加列
-- ══════════════════════════════════════════════════════════════════

-- IF NOT EXISTS：ADD COLUMN 支持它（ADD CONSTRAINT 不支持，所以 0045 用的是
-- DROP IF EXISTS + ADD）。schema_migrations 已经保证正常启动不会重跑，
-- 这一句是给「人工在 psql 里补跑 / 迁移表被清过」留的幂等。
ALTER TABLE image_blobs ADD COLUMN IF NOT EXISTS stored_sha256 BYTEA;

COMMENT ON COLUMN image_blobs.stored_sha256 IS
  '落盘那份明文字节的 SHA256（32 字节）。NULL = v0.55 之前的存量行，未知。与 sha256 的区别：sha256 是用户上传的原图摘要（幂等重传用），stored_sha256 是密文里那份字节的摘要（跨节点回源校验用）。';

-- ══════════════════════════════════════════════════════════════════
-- B. 自检
-- ══════════════════════════════════════════════════════════════════
-- 与 0043 / 0045 的 C 段同一个理由：applyOne 把整份文件塞进一次 Exec，
-- A 段被误删（或列名被顺手改掉）不会有任何人报错 —— 现象只是「跨节点回源
-- 又退回退化路径」，而那是**本次要修的故障形状**，无法与「对端是老版本」区分。
-- 这里断言三件事：列在、类型是 bytea、**没有** NOT NULL。
--
-- 🔴 「没有 NOT NULL」也是一条要断言的不变量：存量行拿不到这个值，
--    加上 NOT NULL 会让迁移在存量表上直接失败（或者更糟：被人用
--    DEFAULT '' 糊过去，于是读路径把空串当真摘要比对）。
--
-- 🔴🔴 变量名**不能**叫 `notnull`。PG 17.12 实测（见 E 段）：
--
--      ERROR: syntax error at or near "notnull"
--      DO $$ DECLARE notnull boolean; BEGIN notnull := false; END $$;
--
--    `NOTNULL` 是 SQL 保留字（`x IS NOTNULL` 的另一种写法），当变量名会在
--    PL/pgSQL 里直接语法错。第一版就是这么写的，而它只在**真库**上才会红 ——
--    在本机"没有 PostgreSQL"的那段时间里，这份文件从没被执行过一次。
--    改名成 `col_notnull`；错误信息里的人话仍写 NOT NULL（那是给运维看的）。
--
-- ⚠️ 这段自检的**第一条分支（列不存在）实际够不着**：它写在 COMMENT ON 之后，
--    而 COMMENT ON 一个不存在的列会先报 PG 的 `column ... does not exist`。
--    实测过（把 A 段的列名改成 stored_sha256x）：停在 COMMENT，走不到这里。
--    所以别把它当成"A 段被删的告警"—— 那条告警是 PG 自己发的（英文、
--    对运维不够直接，但**会**拦住启动）。这里真正的价值是后两条分支：
--    「列在、但类型不是 bytea」与「列在、但被人加了 NOT NULL」，
--    这两种 PG 自己不会报错，而 COMMENT 也照样成功 —— 实测两条都会红。
DO $$
DECLARE
  typ         text;
  col_notnull boolean;
BEGIN
  SELECT format_type(atttypid, atttypmod), attnotnull
    INTO typ, col_notnull
    FROM pg_attribute
   WHERE attrelid = 'image_blobs'::regclass
     AND attname  = 'stored_sha256'
     AND NOT attisdropped;

  IF typ IS NULL THEN
    RAISE EXCEPTION '0046: image_blobs.stored_sha256 不存在（A 段 ADD COLUMN 没执行或列名被改了）';
  END IF;
  IF typ <> 'bytea' THEN
    RAISE EXCEPTION '0046: image_blobs.stored_sha256 的类型是 %，不是 bytea', typ;
  END IF;
  IF col_notnull THEN
    RAISE EXCEPTION '0046: image_blobs.stored_sha256 带了 NOT NULL —— 存量行无法满足它（本列必须是可空）';
  END IF;
END $$;

-- ══════════════════════════════════════════════════════════════════
-- C. 本迁移**刻意不做**的两件事（写下来免得下一版重猜）
-- ══════════════════════════════════════════════════════════════════
-- 1. **不建索引。** 没有任何查询按 stored_sha256 过滤：读它是「按 blob_id
--    取到行之后顺带拿到的字段」，回源校验只需要这一行自己的值。
--    建一个没人用的索引只是让写入多一份维护成本。非 CONCURRENTLY 的
--    CREATE INDEX 还会取 SHARE 锁挡写（0045 文件头有实测数字），这一版不需要。
--
-- 2. **不加 CHECK (stored_sha256 IS NULL OR octet_length(stored_sha256) = 32)。**
--    它是合理的取值域约束（四个写入点都只会写 32 字节或 NULL），但它
--    **不是修这个 bug 的必要条件**，而 0045 文件头记过 23514 整体回滚的坑。
--    故障修复版不夹带 schema 收紧 —— 单开一支再说。
--    （读路径本来就必须容忍非 32 字节的值：那是「退化路径」的一部分。）
--
-- ══════════════════════════════════════════════════════════════════
-- D. 本迁移**不回填**存量行，这是有意的
-- ══════════════════════════════════════════════════════════════════
-- 能不能回填？能算出一部分：本机有 storage_path 的行，把文件读出来解密、
-- 算 SHA256 就知道真值。但这条路径有三处不肯定的地方：
--   · 需要在迁移里做「读对象存储 + 用 KEK 解密」——迁移只应碰 schema；
--   · 迁移跑在**服务启动时**，KEK / 对象根目录是否已就绪没有保证；
--   · 一个几万行的表逐行解密，会把启动时间从毫秒推到分钟级。
-- 收益也不大：存量行的 stored_sha256 只在「本机作为**源节点**被对端回源」
-- 时才有用，而那种情况对端要么也升到 v0.55（走退化路径 + 一次 WARN），
-- 要么还是老版本（本来就没有这个字段）。所以：**不回填，读路径按 NULL 处理。**
-- 真需要回填时，用一条独立的运维脚本（可重入、可限速），不要塞进迁移。
--
-- ══════════════════════════════════════════════════════════════════
-- E. 验证口径（第一版**没跑过**，跑完发现它是坏的；这一版跑过了）
-- ══════════════════════════════════════════════════════════════════
-- 时间线如实写下来，因为它比结论有用：
--
--   v0.55 第一版：开发机没有 PostgreSQL（`which psql pg_ctl initdb` 全空），
--     DDL 一次都没执行过，只在注释里写了「未在真库上验证」。
--     结果：**它是坏的**。B 段把 PL/pgSQL 变量取名叫 `notnull`，而那是 SQL
--     保留字，整份文件在 PG 17 上直接 42601：
--
--       ERROR:  syntax error at or near "notnull"
--       DO $$ DECLARE notnull boolean; BEGIN notnull := false; END $$;
--
--     更贵的一层：applyOne 失败会 `os.Exit(1)`，也就是说这版一上生产，
--     服务**起不来**。而被它修的那个 bug（跨节点回源）根本没机会跑。
--
--   现在：用 postgres:17-alpine（PostgreSQL 17.12, aarch64/musl）实测过：
--     ① 全新库跑完全部迁移（0001→0046）：通过，46 个文件全 applied；
--     ② 重跑（ADD COLUMN IF NOT EXISTS 幂等）：通过，只有 NOTICE skipping；
--     ③ 自检**真会红**，两条能走到的分支都试了：
--        · 列已存在但类型是 text → 「0046: … 的类型是 text，不是 bytea」；
--        · 列已存在且 bytea NOT NULL DEFAULT ''::bytea →
--          「0046: … 带了 NOT NULL —— 存量行无法满足它」。
--        第三条分支（列不存在）够不着，见 B 段的 ⚠️。
--
-- 复现方式（容器是一次性的，不碰任何真节点）：
--
--   docker run -d --rm --name pg -e POSTGRES_PASSWORD=x postgres:17-alpine
--   docker exec -i pg psql -U postgres -v ON_ERROR_STOP=1 \
--     -c 'CREATE TABLE image_blobs(id int);' -f /tmp/0046.sql
--
-- 🔴 教训一句话：**「注释里写明没验证」不等于可以被接受**。它让这份文件
--    在评审时看起来是诚实的，却没改变"它会在生产上把服务按死"这个事实。
--    该做的是把它跑一遍 —— 一个容器两条命令的成本。
--
-- 上生产前仍建议在**自己的库**（不是 n0/n1）上再跑一遍上面的 ①②③。
--
-- ══════════════════════════════════════════════════════════════════
-- F. 彻底回退用的 DROP 清单
--
-- 🔴 迁移不回滚，只回滚代码：v0.55 之前的代码根本不读这一列，
--    留着它是零影响的加宽（一行 NULL = 一个空值位图位）。
--
-- 只有「必须把 0046 从库里彻底抹掉」时才执行：
--
--   ALTER TABLE image_blobs DROP COLUMN IF EXISTS stored_sha256;
-- ══════════════════════════════════════════════════════════════════
