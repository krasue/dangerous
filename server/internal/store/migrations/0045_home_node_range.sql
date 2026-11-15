-- ═══════════════ 0045_home_node_range.sql · v0.54.0 ═══════════════
-- 给 accounts 与 bot_learning_items 的 home_node 补上节点号域的 CHECK。
--
-- ── 一句话 ──
-- 线上 schema 一共 **28 列**节点号列（`attname ~ 'node'` 且整数类型），其中
-- **13 列**有 `CHECK (... BETWEEN 0 AND 1023)`，**15 列没有**。本迁移只补 2 列，
-- 补完还剩 **13 列**没有 —— 这是已知缺口，不是没见过（清单见下）。
--   · 本文件补：accounts.home_node（0021 ADD COLUMN 时就没带）、
--     bot_learning_items.home_node（0041 建表时没带）；
--   · **补完之后仍然没有**（13 列，两端实测越界均 0 行）：
--       federation_friend_pending.peer_node   articles.origin_node
--       article_comments.origin_node          article_likes.origin_node
--       bot_personas.origin_node              messages.origin_node
--       image_blobs.origin_node               moments.home_node
--       moments.origin_node                   moment_comments.home_node
--       moment_comments.origin_node           moment_likes.home_node
--       moment_likes.origin_node
-- 先补这两列的理由见下一节：它们是复制通道的**归属判据**，写错直接改变"这行归
-- 谁"；其余列多数只表示"这份副本从哪来"，影响面小一个量级 —— 但**一样该补**，
-- 只是要单开一支（这一版不夹带）。
--
-- ⚠️ 这个数字在本版被更正过**两次**，两次都是同一类错：
--    第一版「只有 accounts 与 bot_learning_items 这两列漏了」——
--           `grep 'BETWEEN 0 AND 1023'` 只看得到**已经写了的**，看不见**没写的**；
--    第二版「另外 5 列也没有」（合计 7 列）—— 改成"先枚举列名再查"了，但枚举的
--           依据仍是**迁移文件里的 grep**；`moments` / `moment_comments` /
--           `moment_likes` / `messages` / `image_blobs` 这几张表的列根本没被枚举到；
--    第三版（本版）直接查**线上 schema**：28 / 13 / 15。
--    判据：数"缺什么"时，全集必须取自**运行库**（pg_attribute / information_schema），
--    不能取自源码 grep —— 源码里没写的，恰恰就是要数的那些。
--
-- ── 为什么现在补（不是洁癖）──
-- 1. home_node 是复制通道的**归属判据**，不是装饰：学习条目接收端的两道闸
--    （UpsertRemoteLearningItem 的号段闸与语义闸）、PruneRemoteFriendships 的
--    判据 A（`ra.home_node <> $1`）、目录通道的 validateRemote 全都拿它当权威。
--    一个越界的 home_node（比如人工把某台账号改成 9000）不会让任何读路径报错，
--    只会让那台账号"属于一个谁也不认识的节点"：它的知识永远同步不过去，
--    好友对账把它当成别人的行 —— 而日志里一条异常都没有。
-- 2. 越界值可能来自人工改库，也可能来自某个忘了校验的写入点。前者库层能挡；
--    后者库层是最后一道防线。本仓对这类事故有明确记录：`admin_audit_action_check`
--    是一个**逐版整体重建**的白名单，0018 / 0039 / 0041 都在自己文件里重建过它，
--    并写明失败模式「新增 action 忘了同步 CHECK 枚举 → 23514 → 接口 500」
--    （0041 文件头转述的原始出处是 0016:1-10 / 0018:7-9 / 0039:42-51）。
--    方向是一致的：库层兜住**取值域**，Go 层兜住**语义**。
-- 3. 取值域本身是部署不变量：节点号是高 10 位（store.GlobalIDShift = 43，
--    node_config.go；0021/0024 的 node_id CHECK 是同一口径），0..1023 之外
--    的值不可能对应任何节点。写进去就是脏行，晚一天发现就多一份人工核对。
--
-- ── 为什么是 NOT VALID，而不是干脆 ADD CONSTRAINT 一把过 ──
-- 🔴 迁移在**单个事务**里执行（store.go 的 applyOne），失败即 return err，
--    而启动流程会因为这个错误**起不来**。而 `ADD CONSTRAINT ... CHECK (...)`
--    不带 NOT VALID 会**立刻全表校验**：存量只要有一行越界 → 23514 →
--    整支迁移回滚 → 服务停机。一条脏行不该让整台服务起不来，所以分两步：
--      a) NOT VALID：对新写入**立刻生效**、**不扫存量**、不会因存量脏行失败；
--      b) 再扫一遍存量，**干净才** VALIDATE。
--
-- 🔴 上面 a) 的理由是「不扫存量」，**不是**「不锁表」。
--    v0.54.0 的第一版注释在这里写了「不锁表」，是**错的**，QA 在 PG 17.11 上用
--    临时库实测推翻了它（错论据比缺注释贵：下一个人照着「不锁表」评估风险，
--    会得出错的结论）。真实情况是：
--      · `DROP CONSTRAINT` / `ADD CONSTRAINT ... NOT VALID` 取的是
--        **ACCESS EXCLUSIVE** —— 与扫不扫存量无关。NOT VALID 省掉的是
--        **校验扫描**，不是锁；
--      · 整份 0045 在一个事务里（applyOne 把整份文件交给一次 tx.Exec），
--        所以 A 段拿到的 ACCESS EXCLUSIVE **一直持有到 COMMIT**：
--        B 段的全表扫描、C 段的自检全在这把锁底下；
--      · 实测：会话 A 占住 bot_learning_items 的 ACCESS SHARE，会话 B 跑 0045
--        卡在 bot_learning_items，此时**另一个会话纯读 accounts**
--        （`SELECT count(*)`）被挡了 5 秒 —— 直接证明 accounts 的
--        ACCESS EXCLUSIVE 从第一条 ALTER 一直持有到 COMMIT；
--      · 锁窗口：50k 行 **3–11 ms**（首次跑偏冷，10–11 ms；之后 3–4 ms）、
--        200 万行 **90–100 ms**（QA 用 pg_locks 采样**持锁窗口**，不掐客户端墙钟）。
--        早期这段记过「几十行 20 ms / 5 万行 27 ms」，与上面对不上、差 7 倍 ——
--        **那组数没有记录量具**，无法与锁窗口对齐，所以这里只作废、不解释原因。
--        引用锁窗口时认前一组。
--    「VALIDATE 只取 SHARE UPDATE EXCLUSIVE、不阻塞读写」这半句单独看是对的，
--    但在这里**没有意义**：它跑在 A 段那把锁之下，读者根本进不来。
--    所以它不再是本迁移的理由，删掉。
--
-- ── 那真正的风险是什么（别拿「不锁表」当挡箭牌，也别把它当 0045 特产）──
-- 最坏情形：启动那一刻有别的会话正持有冲突锁（长事务 / 人工 psql / 备份），
-- 于是进入 FIFO 锁队列，最长等到 Migrate 的 ctx 超时
-- （cmd/dangerous-server/main.go 里是 **30 s**）→ 超时 → applyOne 返回 err →
-- os.Exit(1) → **服务起不来**。本仓 internal/store 下**没有** lock_timeout /
-- statement_timeout，所以等待上限是那个 30 s ctx，不是数据库给的。
-- 这不是 0045 新引入的：**任何 DDL 迁移都是这个形态**。本仓此前加过 CHECK 的
-- 0018/0039/0041 同样是 ACCESS EXCLUSIVE + 持到 COMMIT。0044 别当「小改动」的例子：
--   · 0018：`ALTER TABLE accounts ADD CONSTRAINT accounts_account_kind_check`
--     （0018_ai_bot.sql:16-17）—— 既有表 + ADD CONSTRAINT，与 0045 完全同形；
--   · 0039 / 0041：都在既有的 admin_audit 上重建 admin_audit_action_check；
--   · 0044：**不是建表**（全文一处 CREATE TABLE 都没有）。它是两条语句，而且
--     两条的锁模式**不是一回事**，不能合成一句「0044 也很重」：
--       1) 在 0041 建的 bot_learning_items 上跑**非 CONCURRENTLY** 的
--          CREATE INDEX → **SHARE** 锁：**挡写、不挡读**，代价按行数
--          （QA 实测：200 万行 1.17–1.19 s、5 万行 12–19 ms；同期
--          `SELECT count(*)` 一次都没进过 Lock 等待）；
--       2) 在 0023 建的 federation_peers 上加列 → **ACCESS EXCLUSIVE**：
--          **挡住一切（含普通 SELECT）**，但 PG ≥ 11 是 fast default，只改
--          元数据，**200 µs 级且与行数无关**（50k 与 2M 中位都是 200 µs，最坏
--          一次 1.4 ms）。两个前提必须一起说，否则这句会变成错的：
--            · 默认值必须**非易失**（`0` 满足；`now()` / `random()` 会重写整表）；
--            · PG ≥ 11 才有 fast default —— **这是文档事实，本机只测过 17.11**。
--     所以「论窗口」0044 的建索引更大，「论谁都进不来」是它那条 0.2 ms 的加列。
--     **窗口大小不等于风险大小，锁模式才是。**
--
-- 0045 自己的窗口同样不由「两条 ALTER」决定：ADD CONSTRAINT 只要 0.1–0.6 ms，
-- 真正占时间的是**它罩住的扫描**，但不是"两次全表扫描"：VALIDATE 两表都全扫，
-- 而脏行 count(*) 只有 bot_learning_items 是全扫 —— accounts 上有
-- accounts_home_node_idx ON (home_node)，`home_node < 0 OR > 1023` 这两段几乎为空，
-- 规划器必走 Bitmap Index Scan（QA 实测 20 万行 0.03 ms，`EXPLAIN ANALYZE` 无 Seq Scan）。QA 实测
-- 同构事务：50k 行 3–11 ms、200 万行 90–100 ms（脏行扫描 20–31 ms、
-- VALIDATE 54–72 ms），期间**同表的 SELECT 与 INSERT 都被挡**。
-- 0044 那个部分索引帮不上忙 —— 谓词 `fed_seq > 0` 不被 `home_node < 0 OR
-- home_node > 1023` 蕴含，`EXPLAIN (ANALYZE)` 仍是 Parallel Seq Scan。
-- 本仓线上这个规模（2026-11-15 只读实测：n0 accounts 29 行 /
-- 学习条目 7 行，n1 accounts 34 行 / 学习条目 7 行）落在**亚毫秒–2 ms** 档
-- （QA 在真实 schema 上进程内实测：min 400–500 µs、median 500–700 µs、max 6.6 ms；
-- 上面那个 3–11 ms 是 **5 万行**的数，别把两档混用），所以这个窗口是**行数给的**，
-- 不是结构给的 —— 表一大就跟着涨，别把「现在毫秒级」读成「永远是毫秒级」。
-- ⚠️ 这段第一版写过「0044 是建表，新表上没有并发读者，所以那个窗口没人会撞上」
--    —— 三条都不成立（没有 CREATE TABLE / 两张表都有并发读者 / 建索引虽然不挡读
--    但挡写），方向也反了。留在这里是因为**错论据正是这一整节要防的东西**。
-- 超时之后是**干净回滚**（QA 实测：失败后约束保持上一状态，不留半应用），
-- 所以「重试一次启动」是安全处置，不需要人工修库。
--
-- ── 跳过 VALIDATE 意味着什么（必须写清，否则等于撒谎）──
-- 若存量有越界行，本次迁移只 RAISE WARNING 打出计数与样例 id，**跳过 VALIDATE
-- 但迁移照常成功**。此时约束的 pg_constraint.convalidated 是 false：
--   · 它**对新写入完全生效** —— 这才是安全边界，脏行不会再增加；
--   · 它**对存量不生效** —— 已有的越界行既不会被清理，也不会报错。
--     「约束加上去了」与「存量被验过了」是两件事，混淆它们就是自欺。
--
-- 人工补救路径（迁移已记入 schema_migrations，**不会重跑**）：
--   1. 看还有多少行越界：
--        SELECT count(*) FROM accounts            WHERE home_node < 0 OR home_node > 1023;
--        SELECT count(*) FROM bot_learning_items  WHERE home_node < 0 OR home_node > 1023;
--   2. 逐行修：改回它真正的归属节点，或按 ROLLBACK.md 的口径注销那台账号
--      （注意改归属会让该行的知识/关系归属判据跟着变，动手前先确认它的来源）；
--   3. 修到 0 行后**手工** VALIDATE（迁移不会替你重跑这一步）：
--        ALTER TABLE accounts           VALIDATE CONSTRAINT accounts_home_node_ck;
--        ALTER TABLE bot_learning_items VALIDATE CONSTRAINT bot_learning_items_home_node_ck;
--   4. 确认已生效：
--        SELECT conname, convalidated FROM pg_constraint
--         WHERE conname IN ('accounts_home_node_ck', 'bot_learning_items_home_node_ck');
--
-- ── bot_learning_items 的存量"应该"干净，但仍然要扫 ──
-- 它的写路径只有两个来源：本机 nodeID（learn.Store.Create）与对端 peerNode
-- （0044 的复制通道），两者都来自 node_config 或经过清单验证的节点号。
-- 但「我以为它一定是干净的」不是判据 —— 0045 之前这两列都没有库层约束，
-- 人工改库与更早版本的写入都绕过了 Go 层校验。扫一次是把它变成事实的唯一做法。
--
-- 本文件在事务里执行（store.go 的 applyOne），**不写** BEGIN/COMMIT。
-- 只新增、不改写 0001–0044；幂等（DROP CONSTRAINT IF EXISTS + ADD）；
-- 无 UPDATE 回填、无破坏性改列。
-- **本迁移不碰 admin_audit_action_check**：加约束不是可审计的后台动作。

-- ── A. 两条 CHECK，都是 NOT VALID ──
-- 约束必须**显式命名**：PG 没有 `ALTER TABLE ... VALIDATE CONSTRAINT <匿名约束>`
-- 这种写法，名字是 VALIDATE 的唯一入口；自动生成的
-- accounts_home_node_check 这种名字还会与将来手工加的约束撞名。
-- DROP + ADD 是幂等写法（ADD CONSTRAINT 没有 IF NOT EXISTS）：重跑时会把
-- convalidated 重置为 false，B 段随后会重新判定要不要 VALIDATE —— 自愈。
ALTER TABLE accounts
  DROP CONSTRAINT IF EXISTS accounts_home_node_ck;

ALTER TABLE accounts
  ADD CONSTRAINT accounts_home_node_ck
  CHECK (home_node BETWEEN 0 AND 1023) NOT VALID;

ALTER TABLE bot_learning_items
  DROP CONSTRAINT IF EXISTS bot_learning_items_home_node_ck;

ALTER TABLE bot_learning_items
  ADD CONSTRAINT bot_learning_items_home_node_ck
  CHECK (home_node BETWEEN 0 AND 1023) NOT VALID;

-- ── B. 扫存量：干净才 VALIDATE，不干净只 WARN ──
-- 🔴 PL/pgSQL 的 DO 块里**不能直接写 DDL**（ALTER TABLE 会报语法错误），
--    必须走 EXECUTE 动态执行。这一点在写之前实际核过：DO 块的语句会被
--    PL/pgSQL 解析器自己处理，它只认 SQL 表达式与它自己的控制结构。
DO $$
DECLARE
  bad     bigint;
  sample  text;
BEGIN
  -- B1. accounts
  SELECT count(*) INTO bad
    FROM accounts
   WHERE home_node < 0 OR home_node > 1023;

  IF bad = 0 THEN
    EXECUTE 'ALTER TABLE accounts VALIDATE CONSTRAINT accounts_home_node_ck';
  ELSE
    SELECT string_agg(format('%s(home_node=%s)', id, home_node), ', '
                      ORDER BY id) INTO sample
      FROM (SELECT id, home_node FROM accounts
             WHERE home_node < 0 OR home_node > 1023
             ORDER BY id LIMIT 5) s;
    -- 一个格式串写成一行：多行字面量拼接虽有 SQL 标准可依，但这条迁移本机
    -- 没有 PG 可验，不值得为排版引入「只在本机能跑」的风险。
    RAISE WARNING '0045: accounts 有 % 行 home_node 越界（样例：%）；已跳过 VALIDATE —— 该约束对新写入生效、对存量不生效。修完脏行后手工执行 ALTER TABLE accounts VALIDATE CONSTRAINT accounts_home_node_ck;', bad, sample;
  END IF;

  -- B2. bot_learning_items（理由见文件头最后一段：扫，不猜）
  SELECT count(*) INTO bad
    FROM bot_learning_items
   WHERE home_node < 0 OR home_node > 1023;

  IF bad = 0 THEN
    EXECUTE 'ALTER TABLE bot_learning_items VALIDATE CONSTRAINT bot_learning_items_home_node_ck';
  ELSE
    SELECT string_agg(format('%s(home_node=%s)', id, home_node), ', '
                      ORDER BY id) INTO sample
      FROM (SELECT id, home_node FROM bot_learning_items
             WHERE home_node < 0 OR home_node > 1023
             ORDER BY id LIMIT 5) s;
    RAISE WARNING '0045: bot_learning_items 有 % 行 home_node 越界（样例：%）；已跳过 VALIDATE —— 该约束对新写入生效、对存量不生效。修完脏行后手工执行 ALTER TABLE bot_learning_items VALIDATE CONSTRAINT bot_learning_items_home_node_ck;', bad, sample;
  END IF;
END $$;

-- ── C. 自检：两条约束真的在，且确实是「节点号 0..1023」那一条 ──
-- 与 0041 的 E 段、0043 的 E 段同一个理由：applyOne 把整份文件塞进一次 Exec，
-- 上面任何一段被误删（或者在冲突处理里被顺手改成 IF NOT EXISTS 的不存在写法）
-- 都不会有人报错。这里只断言「存在 + 定义文本对」，不要求 convalidated 为真
-- —— B 段可能因为存量脏行**刻意**跳过了 VALIDATE，那不是错误。
--
-- 🔴 判据为什么从 `def NOT LIKE '%0%'` 改成钉住两个边界的**具体值**：
-- 旧判据匹配的是「定义里有没有字符 0」，于是 `%0%` 能匹配到 "10"、"20"、
-- "100"、"1020" 里的那个 0 —— 把下界写成 `BETWEEN 10 AND 1023` 时它**照样
-- 放行**，自检成了摆设。（2026-11-15 在 n0/n1 两端真库上做过反面实验，
-- 是实测到的放行，不是推演。）这与本仓反复记录的那类「恒真/过松判据」同族：
-- **一个能匹配到不该匹配的东西的判据，等于没有判据。**
-- 新判据在同一个真库上验过三个方向：
--   BETWEEN 0 AND 1023    → 通过
--   BETWEEN 10 AND 1023   → 拒绝（旧判据在此放行）
--   BETWEEN 0 AND 1024    → 拒绝
--
-- ⚠️ 前提：这两段字面量依赖 `pg_get_constraintdef` 的**格式化输出**
-- （两端实测都是 `CHECK (((home_node >= 0) AND (home_node <= 1023)))`）。
-- PG 大版本升级后要回来看一眼 —— 若它改了括号或空格的写法，本段会误报
-- 「定义不对」，那时改的是这两段字面量，**不是**判据的方向。
DO $$
DECLARE
  ck        text;
  def       text;
BEGIN
  FOREACH ck IN ARRAY ARRAY['accounts_home_node_ck', 'bot_learning_items_home_node_ck'] LOOP
    SELECT pg_get_constraintdef(oid) INTO def
      FROM pg_constraint
     WHERE contype = 'c' AND conname = ck;
    IF def IS NULL THEN
      RAISE EXCEPTION '0045: 缺少约束 %（A 段的 ADD CONSTRAINT 没执行或名字被改了）', ck;
    END IF;
    IF def NOT LIKE '%home_node >= 0%' OR def NOT LIKE '%home_node <= 1023%' THEN
      RAISE EXCEPTION '0045: 约束 % 的定义不是 home_node 的节点号域 0..1023（实为 %）', ck, def;
    END IF;
  END LOOP;
END $$;

-- ══════════════════════════════════════════════════════════════════
-- D. 彻底回退用的 DROP 清单
--
-- 🔴 迁移不回滚，只回滚代码：v0.54.0 之前的代码根本不依赖这两条约束
--    （它读不了 home_node 越界值也写不出来），留着约束是零影响的收紧。
--    唯一的代价是「人工改库想写越界值时会被拦」—— 那正是它存在的目的。
--
-- 只有「必须把 0045 从库里彻底抹掉」时才执行：
--
--   ALTER TABLE accounts           DROP CONSTRAINT IF EXISTS accounts_home_node_ck;
--   ALTER TABLE bot_learning_items DROP CONSTRAINT IF EXISTS bot_learning_items_home_node_ck;
-- ══════════════════════════════════════════════════════════════════
