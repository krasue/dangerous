-- ═══════════════════ 0030_room_directory.sql · v0.28.0 ═══════════════════
-- P4-2 第三段：房间目录的跨节点复制。
--
-- 群消息要跨节点，光扇消息是不够的：对面那台机器上没有这个房间、没有成员表，
-- 消息落了库也渲染不出会话、算不出未读、判不出权限。所以先复制「房间 + 成员」，
-- 再谈消息。这与 P1 的账号目录是同一类问题，直接复刻那套「不推只拉 + 摘要对账」。
--
-- 四件事：
--   A. rooms.home_node —— 房间的归属节点（只有它是权威）
--   B. rooms.fed_seq   —— 房间变更序号（对端按它增量拉取）
--   C. 成员变更也要涨号（否则「踢了人」永远同步不出去）
--   D. federation_peers 加第二套游标（room_cursor / room_digest）
--
-- 本文件在事务里执行（store.go 的 applyOne），不写 BEGIN/COMMIT。

-- ── A. 归属节点 ──
-- 🔴 为什么必须显式存一列，而不是从 id 里算：
--   `rooms.id` 在 v0.28.0 之前是**纯自增**（BIGSERIAL），不是全局 ID。
--   也就是说 n0 上第 5 个群和 n1 上第 5 个群都叫 5 —— 两台机器各自建群，
--   id 必然相撞，而所有引用（messages.room_id / room_members.room_id）
--   都是靠 id 关联的。所以从本版起建房时把节点号拼进高位：
--   id = (node_id << 43) | local_seq，与账号/消息的全局 ID 同一套规则。
--   n0 的节点号是 0，于是 `0 << 43 | seq == seq` —— 存量房间一个都不用改。
--
-- 存量归零之后按 id 高 43 位纠正一次：真的在 n>0 节点上建过群的环境，
-- 升级后能自己认回来（本版之前建的群 id 没有高位，只能落到 0，见下面注释）。
ALTER TABLE rooms ADD COLUMN IF NOT EXISTS home_node SMALLINT NOT NULL DEFAULT 0;

ALTER TABLE rooms DROP CONSTRAINT IF EXISTS rooms_home_node_check;
ALTER TABLE rooms ADD CONSTRAINT rooms_home_node_check
  CHECK (home_node BETWEEN 0 AND 1023);

-- 高 43 位非零 = 这个群本来就是某个非零节点建的。
UPDATE rooms SET home_node = (id >> 43)::int
 WHERE home_node = 0 AND (id >> 43) <> 0;

-- ⚠️ 已知升级边界：如果某个节点号 > 0 的机器在 v0.28.0 **之前**就建过群，
-- 那些群的 id 没有高位，这里只能把它们算成属于 n0。需要人工纠正：
--   UPDATE rooms SET home_node = <本节点号> WHERE home_node = 0 AND id < (1::bigint << 43);
-- 本项目只有 n0 有真实房间，所以不需要跑上面这句。

-- ── B. 房间变更序号 ──
-- 与 accounts.fed_seq 同款：触发器件维护，任何房间字段变化都涨号。
CREATE SEQUENCE IF NOT EXISTS rooms_fed_seq;

ALTER TABLE rooms ADD COLUMN IF NOT EXISTS fed_seq BIGINT NOT NULL DEFAULT 0;

-- 存量房间必须补号，否则它永远落在「游标 0 之后」的空档里，对端一条都拉不到。
UPDATE rooms SET fed_seq = nextval('rooms_fed_seq') WHERE fed_seq = 0;

CREATE OR REPLACE FUNCTION rooms_fed_bump() RETURNS trigger
LANGUAGE plpgsql AS $$
BEGIN
  IF TG_OP = 'INSERT' THEN
    -- 显式带了 fed_seq（联邦复制落库）→ 尊重来源，不改号。
    -- 别把这一条只写在 UPDATE 分支：复制走的是 INSERT ... ON CONFLICT，
    -- 首插走 INSERT 分支，改号就等于把对端的序号换成我们自己的。
    IF NEW.fed_seq <> 0 THEN
      RETURN NEW;
    END IF;
    NEW.fed_seq := nextval('rooms_fed_seq');
    RETURN NEW;
  END IF;

  -- 显式写了 fed_seq（联邦复制落库）→ 尊重来源，不改号。
  IF NEW.fed_seq IS DISTINCT FROM OLD.fed_seq THEN
    RETURN NEW;
  END IF;

  NEW.fed_seq := nextval('rooms_fed_seq');
  RETURN NEW;
END $$;

DROP TRIGGER IF EXISTS rooms_fed_bump_trg ON rooms;
CREATE TRIGGER rooms_fed_bump_trg
  BEFORE INSERT OR UPDATE ON rooms
  FOR EACH ROW EXECUTE FUNCTION rooms_fed_bump();

-- ── C. 成员变更要顶起父房间的序号 ──
-- 少了这一段，「踢人 / 加人 / 改群角色」不会让房间那一行发生任何变化，
-- 于是 fed_seq 不动、对端永远拉不到新的成员表：被踢的人还在群里收消息，
-- 而两边界面看起来都正常。这是本版最容易漏的一处。
--
-- 注意更新的目标是 rooms.fed_seq 本身，而 rooms 的触发器看到「显式改了 fed_seq」
-- 就直接返回，所以不会递归。
--
-- 🔴 复制进来的成员表必须**跳过**这一段（dangerous.fed_replica='on'）：
--   2000 人的群整份替换 = 2000 条 INSERT/UPDATE，每条都去 UPDATE 同一个 rooms 行。
--   那是一次群同步里的 2000 次父子行争用（还是同一个热点行），
--   在树莓派上足以把一次目录同步拖成几十秒 —— 而这个号对副本毫无意义，
--   副本的 fed_seq 永远不会被任何人读取（ListDirectoryRooms 只取 home_node = 自己）。
CREATE OR REPLACE FUNCTION room_members_fed_bump() RETURNS trigger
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

DROP TRIGGER IF EXISTS room_members_fed_bump_trg ON room_members;
CREATE TRIGGER room_members_fed_bump_trg
  AFTER INSERT OR UPDATE OR DELETE ON room_members
  FOR EACH ROW EXECUTE FUNCTION room_members_fed_bump();

-- 增量拉取固定是「本节点自己的房间 + fed_seq > 游标 + 按 fed_seq 升序」。
CREATE INDEX IF NOT EXISTS rooms_home_fed_seq_idx ON rooms (home_node, fed_seq);
-- 摘要要扫「本节点自己的全部房间」。
CREATE INDEX IF NOT EXISTS rooms_home_idx ON rooms (home_node);

-- ── D. 第二套游标 ──
-- 故意与账号目录分开：两件事的体量、失败模式、修复节奏都不同。
-- 混用一个游标的话，「房间拉取炸了」会把账号目录一起卡住（反之亦然），
-- 而账号目录是登录的前提 —— 那是拿一次次要故障换一次全站故障。
ALTER TABLE federation_peers ADD COLUMN IF NOT EXISTS room_cursor BIGINT NOT NULL DEFAULT 0;
ALTER TABLE federation_peers ADD COLUMN IF NOT EXISTS room_digest TEXT NOT NULL DEFAULT '';

-- 成员表按 (room_id, ...) 取整份，主键已经够用；但替换成员集时会按 room_id 删，
-- 主键前缀正好覆盖，不需要额外索引。
