-- ═══════════════ 0044_bot_learning_fed.sql · v0.53.0 ═══════════════
-- 学习条目的联邦复制：让**机器人的知识库跟着机器人走**。
--
-- ── 一句话 ──
-- 0041 已经把知识与记忆合并成 bot_learning_items，并预留了 home_node / fed_seq
-- 两列，注释里写着「编号由写路径负责」。本文件兑现那句承诺：建一条独立的变更
-- 序列（写路径 nextval 赋号）、给存量行补号、建增量拉取索引，并在
-- federation_peers 上加一条**独立**游标。
--
-- ── 为什么必须做这件事 ──
-- 不做的话，知识库属于「写它的那台机器」而不是那台机器人：用户在 n1 私聊一台
-- 住在 n0 的机器人，n1 的运行时 PickCandidates 查的是**本地** bot_learning_items，
-- 一条都没有 → 机器人照样回话、语气正常、但什么都不知道，两边日志全绿。
-- 这与 v0.49.0 修掉的「机器人配置没复制」是同一个故障形状，只是更难发现：
-- 配置缺失时机器人一声不吭（能从"不回话"看出来），知识缺失时它会自信地胡说。
--
-- ── 为什么是独立序列，不复用 bot_learning_items_id_seq ──
-- id 回答「这一行叫什么」（主键，也是 LearnAAD 的输入），fed_seq 回答
-- 「这一行什么时候变的」（增量游标）。混用会让一次普通归档把 id 序列推高
-- 一大截，而 id 是跨节点主键 + 密文 AAD 的一部分 —— 它的水位不该被
-- 「改了一条知识」影响。与 accounts_fed_seq(0023) / rooms_fed_seq(0030) /
-- articles_fed_seq(0033) / moment_fed_seq(0035) / article_event_seq(0036) 同款。
--
-- ── 为什么写路径负责编号（而不是触发器）──
-- 与 bot_personas(0039:90) 同一句口径，但**必须写清两者的差别**：
-- bot_personas 的 fed_seq 至今恒为 0、复制走「每轮全量按 account_id 键集分页」，
-- 没有任何读路径按 fed_seq 取行；本表的复制走**增量**，fed_seq 是唯一信号源。
-- 所以本表的两条写路径（learn.Store.Create 的 INSERT、learn.Store.Archive 的
-- UPDATE）都必须显式赋号 —— 漏一条，那种变更就永远传不到对端：
--   · 漏 Create → 新喂的知识在对端不存在；
--   · 漏 Archive → **归档（软删）的知识在对端仍是 active**，会被召回并念给用户。
--
-- ── 为什么回填存量 ──
-- 现网已有的行全是 fed_seq = 0。增量条件是 `fed_seq > 游标`，游标从 0 起 ——
-- 0 号行永远落在游标之后，一条都拉不到。表现是「新喂的知识会同步，上个月喂的
-- 几百条在对端就是不存在」，而日志里只有一行「本轮 0 条」。
--
-- 本文件在事务里执行（store.go 的 applyOne），不写 BEGIN/COMMIT。
-- 只新增、不改写 0001–0043；幂等（IF NOT EXISTS / WHERE fed_seq = 0 可重放）。

-- ── A. 独立的变更序列 ──
CREATE SEQUENCE IF NOT EXISTS bot_learning_fed_seq;

-- ── B. 存量补号 ──
-- 照 0035:61-73 的写法（事件序列的存量补号），逐字同构。
-- ORDER BY id 只是**尽力**让补号顺序稳定（PG 不保证 SELECT 列表里的 nextval
-- 按 ORDER BY 求值）；正确性不依赖它 —— 每一行只要拿到一个唯一号就够了，
-- 号的大小顺序只影响「第一轮先发哪几条」。
-- WHERE fed_seq = 0 保证幂等：已编过号的行绝不重编 —— 重编会让对端漏行
-- （游标已经越过它，而它的号变小了）。
UPDATE bot_learning_items b SET fed_seq = s.seq
  FROM (SELECT id, nextval('bot_learning_fed_seq') AS seq
          FROM bot_learning_items WHERE fed_seq = 0 ORDER BY id) s
 WHERE b.id = s.id;

-- ── C. 增量拉取索引 ──
-- 导出条件是 `home_node = $1 AND fed_seq > $2 ORDER BY fed_seq LIMIT n`。
-- 部分索引（WHERE fed_seq > 0）把还没编过号的行挡在外面：它们本来就不该出现在
-- 导出集合里，也没有任何读路径按它们排序。
-- 前缀列是 home_node（不是 id）：导出**只发本节点自己拥有的行**，
-- 少了这个前缀就会每轮全表扫一遍 —— 知识库上千行时那是一轮几十毫秒的固定开销，
-- 而这件事每分钟都在发生。
CREATE INDEX IF NOT EXISTS bot_learning_fed_seq_idx
  ON bot_learning_items (home_node, fed_seq)
  WHERE fed_seq > 0;

-- ── D. 每个对端一条独立游标 ──
-- 与 article_cursor（0033:128）分开：学习条目同步炸了不该把文章一起卡住，
-- 反过来也一样。两件事的体量、时序、故障模式完全不同，共用一个游标时
-- 「知识库很大」会变成「文章也停在同一个位置」。
-- NOT NULL DEFAULT 0 = 「还没拉过」，首次同步走全量（与其它增量通道一致）。
ALTER TABLE federation_peers
  ADD COLUMN IF NOT EXISTS learning_cursor BIGINT NOT NULL DEFAULT 0;

-- ── E. 自检：四件事都到位了才允许提交 ──────────────────────────
-- 本机没有 PostgreSQL，这些断言未经真库执行（真库验证放在 n0 / 测试库上做）。
-- 它们的价值不在「防御未来的错误」，而在「确认上面几段真的执行了」：
-- applyOne 把整份文件塞进一次 Exec，中间某段被误删时不会有人报错。
DO $$
DECLARE
  residue bigint;
BEGIN
  -- E1. 序列在。丢了它，**所有**写条目的路径都会 42P01 ——
  --     包括管理端的「新增知识」接口，而报错信息里只有一句 relation does not exist。
  IF to_regclass('bot_learning_fed_seq') IS NULL THEN
    RAISE EXCEPTION '0044: 序列 bot_learning_fed_seq 不存在（写条目会 42P01）';
  END IF;

  -- E2. 索引在。丢了它只是变慢（不会报错），所以只能靠这条断言发现。
  IF NOT EXISTS (
    SELECT 1 FROM pg_indexes
     WHERE schemaname = current_schema()
       AND tablename = 'bot_learning_items'
       AND indexname = 'bot_learning_fed_seq_idx'
  ) THEN
    RAISE EXCEPTION '0044: 缺少索引 bot_learning_fed_seq_idx（增量导出会全表扫）';
  END IF;

  -- E3. 游标列在。丢了它，GetPeerLearningState / SavePeerLearningProgress 会 42703，
  --     而 fedsync 会把它当成「读进度失败」，于是学习条目一轮都不拉 —— 日志里
  --     只有一行 WARN，功能上表现为「知识库永远不同步」。
  IF NOT EXISTS (
    SELECT 1 FROM information_schema.columns
     WHERE table_schema = current_schema()
       AND table_name = 'federation_peers'
       AND column_name = 'learning_cursor'
  ) THEN
    RAISE EXCEPTION '0044: federation_peers 缺少 learning_cursor 列（读游标会 42703）';
  END IF;

  -- E4. 兜底再补一次号。
  --     上面 B 段与这里之间可能插进来旧二进制的写入（滚动重启期间旧进程仍在
  --     跑 Create，那条 INSERT 不带 fed_seq），补一次把它捞进增量流。
  --     🔴 这里**故意不 RAISE**：补号失败（极小概率的并发写入）不该让整支迁移
  --     回滚 —— 迁移失败等于服务起不来，而后果只是「那一条知识晚一轮同步，
  --     等它下次被修改时会自己补上」。WARNING 落在 PG 日志里，能被查到。
  UPDATE bot_learning_items b SET fed_seq = s.seq
    FROM (SELECT id, nextval('bot_learning_fed_seq') AS seq
            FROM bot_learning_items WHERE fed_seq = 0 ORDER BY id) s
   WHERE b.id = s.id;

  SELECT count(*) INTO residue FROM bot_learning_items WHERE fed_seq = 0;
  IF residue > 0 THEN
    RAISE WARNING '0044: 仍有 % 条学习条目 fed_seq = 0（它们不会进入增量流，下一次被修改时自动补号）', residue;
  END IF;
END $$;

-- ══════════════════════════════════════════════════════════════════
-- F. 彻底回退用的 DROP 清单
--
-- 🔴 迁移不回滚，只回滚代码：把 learning.go 的 syncLearning 调用注释掉、
--    或让对端不再提供该端点，两条通道各自退化成 v0.52.0 的行为，本文件加的
--    序列 / 索引 / 游标列留着不用就是零影响 —— 那才是默认的回退方式。
--    ⚠️ 但 fed_seq 的写入（learn.Store 两处 nextval）不需要回退：它只多写一列，
--       没人读的时候不产生任何行为差异。
--
-- 只有在「必须把 0044 从库里彻底抹掉」时才执行下面这些：
--
--   DROP INDEX IF EXISTS bot_learning_fed_seq_idx;
--   ALTER TABLE federation_peers DROP COLUMN IF EXISTS learning_cursor;
--   DROP SEQUENCE IF EXISTS bot_learning_fed_seq;
--
-- 顺序：先删索引（引用表），再删列，最后删序列。序列被上面的 UPDATE 用过，
-- 删掉它不影响已写入的 fed_seq 值（它们只是数字）。
-- ══════════════════════════════════════════════════════════════════
