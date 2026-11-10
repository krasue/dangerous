-- ═══════════════ 0031_room_invite_fed.sql · v0.30.0 ═══════════════
-- P4-2 第四段：群邀请跨节点。
--
-- 背景（v0.29.0 留下的洞）：房间与成员表归属节点权威、镜像只读，于是
-- 「邀请成员」这个入口在镜像节点被我一起挡掉了（否则镜像发出的邀请被接受后，
-- 归属节点整份覆盖成员表，人会「加进去又消失」）。结果是一个在阿里云上
-- 登录的群管理员根本没法拉人进群，只能跑到树莓派的域名下重登一次。
--
-- 本版按同一条铁律补上：**成员的权威只在归属节点，所以邀请也必须落在归属节点**。
-- 镜像节点上的「邀请 / 接受 / 拒绝」全部转发给归属节点执行（S2S 签名调用），
-- 邀请行本身跟随房间目录单向复制回镜像，让被邀请人在自己那台机器上就能看到待办。
--
-- 本文件在事务里执行（store.go 的 applyOne），不写 BEGIN/COMMIT。

-- ── A. 邀请的归属节点 ──
--
-- 🔴 语义是「这条邀请由哪台机器说了算」，它**等于房间的归属节点**，
--   不是「谁创建了这条邀请」、也不是「被邀请人住哪」。
--   写成后者会在下次读代码时立刻出错：镜像节点转发过来的邀请，
--   创建者是镜像上的人，但落库和接受仍然只能发生在归属节点。
ALTER TABLE room_invitations ADD COLUMN IF NOT EXISTS home_node SMALLINT NOT NULL DEFAULT 0;

ALTER TABLE room_invitations DROP CONSTRAINT IF EXISTS room_invitations_home_node_check;
ALTER TABLE room_invitations ADD CONSTRAINT room_invitations_home_node_check
  CHECK (home_node BETWEEN 0 AND 1023);

-- 存量邀请一律跟着房间走。
-- 默认值 0 对 n0 是对的（它的节点号就是 0），但对已经建过群的 n>0 节点是错的 ——
-- 那种环境里这些邀请会被判成「不归我」，于是永远转发出去、永远没人执行。
-- 一次 UPDATE 就能纠正，代价是一次全表扫描（这张表只有几十行）。
UPDATE room_invitations ri
   SET home_node = r.home_node
  FROM rooms r
 WHERE ri.room_id = r.id
   AND ri.home_node IS DISTINCT FROM r.home_node;

-- ── B. 邀请变更必须顶起房间的 fed_seq ──
--
-- 🔴 这一段是整个功能能不能工作的地方，漏了它会「看起来全都对、但邀请永远不同步」：
--   房间目录的增量判据是 `WHERE home_node = $1 AND fed_seq > $2`。
--   新建一条邀请只写 room_invitations，**不会**碰 rooms 一行 ——
--   于是这一轮增量里根本没有这个房间，镜像永远收不到那条邀请。
--   现象是「在阿里云登录的人永远收不到邀请」，而两边日志干净、队列为空。
--
-- 与 room_members_fed_bump 同款，包括 fed_replica 短路：
-- 复制自己写入的邀请不能反推自己的序号（否则 A→B→A 无限循环）。
CREATE OR REPLACE FUNCTION room_invites_fed_bump() RETURNS trigger
LANGUAGE plpgsql AS $$
BEGIN
  IF current_setting('dangerous.fed_replica', true) = 'on' THEN
    RETURN COALESCE(NEW, OLD);
  END IF;

  IF TG_OP = 'DELETE' THEN
    UPDATE rooms SET fed_seq = nextval('rooms_fed_seq') WHERE id = OLD.room_id;
    RETURN OLD;
  END IF;

  UPDATE rooms SET fed_seq = nextval('rooms_fed_seq') WHERE id = NEW.room_id;
  IF TG_OP = 'UPDATE' AND NEW.room_id IS DISTINCT FROM OLD.room_id THEN
    UPDATE rooms SET fed_seq = nextval('rooms_fed_seq') WHERE id = OLD.room_id;
  END IF;
  RETURN NEW;
END $$;

DROP TRIGGER IF EXISTS room_invites_fed_bump_trg ON room_invitations;
CREATE TRIGGER room_invites_fed_bump_trg
  AFTER INSERT OR UPDATE OR DELETE ON room_invitations
  FOR EACH ROW EXECUTE FUNCTION room_invites_fed_bump();

-- ── C. 复制用的索引 ──
--
-- 目录同步每一轮都要「按房间号取这个房间的全部 pending 邀请」，
-- 一个群里有多少 pending 邀请完全取决于用户行为（可能几百条）。
-- 现有的 room_invitations_pending_uq 是 (room_id, invitee_id) 的部分唯一索引，
-- 列顺序刚好能覆盖 room_id 前缀，所以不再建第二个索引 —— 多一个索引就多一份
-- 写入开销，而这张表的写入路径在「刚进群那阵子」是最热的。
--
-- 这里把话记下来，免得以后有人看到「按 room_id 查却只有一个唯一索引」就补索引。

-- ── D. 邀请 id 的全局化 ──
--
-- 邀请行要跨节点出现，id 就必须像 accounts / messages / rooms 一样带节点号高位，
-- 否则 n0 的第 7 条邀请和 n1 的第 7 条邀请撞号，复制过去会覆盖别人的行。
--
-- 🔴 这里**故意不写** setval / ALTER SEQUENCE：`setval()` 不随事务回滚，
--   而 ALTER SEQUENCE RESTART 重复执行会把已经涨上去的序列拉回起点、下一次插入
--   直接主键冲突。两件事都由启动流程里的 store.EnsureGlobalIDBase 负责（幂等）。
--   本版已把 room_invitations_id_seq 加进那份白名单。
--
-- n0 的节点号是 0，`0<<43 | seq == seq`，所以存量邀请一条都不用改号。
