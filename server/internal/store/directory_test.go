package store

import (
	"regexp"
	"strconv"
	"strings"
	"testing"
)

// 这一组测试全部只盯「语句与不变式」，不连库。
//
// 理由：directory.go 里最贵的三条错误（越权覆盖、手机号密文外泄、
// 占位符与参数错位）都**不会让编译失败、也不会让任何行为测试变红**——
// 前两条是「功能正常但安全破了」，第三条要等真连上库才在运行时炸。
// 所以必须在源码层面把它们钉死。

// TestUpsertRemoteAccountSQLGuardsOwnership 钉死 ON CONFLICT 的归属守卫。
//
// 少了 `WHERE accounts.home_node = EXCLUDED.home_node`，n1 只要知道 n0 某个
// 账号的 id，就能把它的 password_hash 换成自己的哈希，直接接管账号；
// 而被改的那个人照常能登录、照常能聊天，没有任何症状。
func TestUpsertRemoteAccountSQLGuardsOwnership(t *testing.T) {
	sql := upsertRemoteAccountSQL
	if !strings.Contains(sql, "ON CONFLICT (id) DO UPDATE") {
		t.Fatalf("缺少 ON CONFLICT (id) DO UPDATE，同步会退化成「插入失败即放弃」")
	}
	if !strings.Contains(sql, "WHERE accounts.home_node = EXCLUDED.home_node") {
		t.Fatalf("🔴 缺少归属守卫 WHERE accounts.home_node = EXCLUDED.home_node：\n" +
			"任何人只要猜到别人账号的 id 就能覆盖它的密码哈希")
	}

	// 守卫必须真的落在 UPDATE 分支上：在 INSERT 之前出现同样字样是无效的。
	idxConflict := strings.Index(sql, "ON CONFLICT (id) DO UPDATE")
	idxGuard := strings.Index(sql, "WHERE accounts.home_node = EXCLUDED.home_node")
	if idxGuard < idxConflict {
		t.Fatalf("归属守卫出现在 ON CONFLICT 之前，实际不生效")
	}

	// SET 子句里绝不允许出现 home_node —— 那等于允许「把别人的账号搬到我的名下」。
	setPart := sql[idxConflict:idxGuard]
	if strings.Contains(setPart, "home_node") {
		t.Fatalf("SET 子句里出现了 home_node，远端可以篡改账号归属：\n%s", setPart)
	}
}

// TestUpsertRemoteAccountSQLNeverCarriesPhone 手机号密文绝不跨节点。
//
// 各节点 KEK 不同：搬过去的密文在本机解不开，phone_hash 也不是同一把钥匙
// 算出来的。真搬过去，管理员会在用户详情里看到一坨乱码，
// 而「按手机号查重」会给出随机结果。
func TestUpsertRemoteAccountSQLNeverCarriesPhone(t *testing.T) {
	sql := upsertRemoteAccountSQL
	if !strings.Contains(sql, "phone_cipher, phone_hash") {
		t.Fatalf("INSERT 列清单应显式列出 phone_cipher / phone_hash 并写 NULL")
	}
	if !strings.Contains(sql, "VALUES ($1,$2,$3,$4,NULL,NULL,") {
		t.Fatalf("phone_cipher / phone_hash 必须在 VALUES 里写死 NULL（不是参数）")
	}
	for _, col := range []string{"phone_cipher", "phone_hash"} {
		if strings.Contains(sql, col+" = EXCLUDED."+col) {
			t.Fatalf("🔴 ON CONFLICT 里同步了 %s：跨节点搬手机号密文必然解不开", col)
		}
	}
	// last_seen_at 是「在线位置」不是身份，两边都可能是对的，不许互相覆盖。
	if strings.Contains(sql, "last_seen_at") {
		t.Fatalf("ON CONFLICT 里同步了 last_seen_at：两台机器会互相覆盖「谁最后见过他」")
	}
}

// TestUpsertRemoteAccountSQLPlaceholders 列数 / 值数 / 参数个数三者必须对齐。
//
// 错位的后果是运行期 `bind message has 22 parameters but statement requires 23`，
// 单测不连库就永远抓不到 —— 而它一上线就是「同步整轮失败、游标不前进」。
func TestUpsertRemoteAccountSQLPlaceholders(t *testing.T) {
	sql := upsertRemoteAccountSQL

	const marker = "INSERT INTO accounts ("
	i := strings.Index(sql, marker)
	if i < 0 {
		t.Fatalf("找不到 INSERT 列清单")
	}
	rest := sql[i+len(marker):]
	j := strings.Index(rest, ")")
	if j < 0 {
		t.Fatalf("INSERT 列清单未闭合")
	}
	cols := splitTopLevel(rest[:j])
	if len(cols) != 26 {
		t.Fatalf("INSERT 列数 = %d，期望 26：%v", len(cols), cols)
	}

	k := strings.Index(rest, "VALUES (")
	if k < 0 {
		t.Fatalf("找不到 VALUES")
	}
	valuesPart := rest[k+len("VALUES ("):]
	end := strings.Index(valuesPart, ")\n\t\tON CONFLICT")
	if end < 0 {
		end = strings.Index(valuesPart, ") ON CONFLICT")
	}
	if end < 0 {
		t.Fatalf("找不到 VALUES 的收尾（ON CONFLICT 之前）")
	}
	vals := splitTopLevel(valuesPart[:end])
	if len(vals) != len(cols) {
		t.Fatalf("列数 %d ≠ 值数 %d\n列：%v\n值：%v", len(cols), len(vals), cols, vals)
	}

	// 参数个数 = 代码里实际传进去的 23 个。
	re := regexp.MustCompile(`\$(\d+)`)
	seen := map[int]bool{}
	maxIdx := 0
	for _, m := range re.FindAllStringSubmatch(sql, -1) {
		n, err := strconv.Atoi(m[1])
		if err != nil {
			t.Fatalf("占位符 %q 解析失败", m[0])
		}
		seen[n] = true
		if n > maxIdx {
			maxIdx = n
		}
	}
	if maxIdx != 23 {
		t.Fatalf("最大占位符 $%d，期望 $23（upsertRemoteAccount 传 23 个参数）", maxIdx)
	}
	for n := 1; n <= maxIdx; n++ {
		if !seen[n] {
			t.Fatalf("占位符 $%d 没有出现在语句里", n)
		}
	}
}

// TestUpsertRemoteAccountRejectsForeignOwnership 越权写入必须在**碰库之前**被拒。
//
// 顺序很重要：若先判库，无库模式下会返回 ErrDisabled（看起来像服务端故障），
// 调用方就不会把这次尝试记成安全事件，越权探测被静默吞掉。
func TestUpsertRemoteAccountRejectsForeignOwnership(t *testing.T) {
	var s *Store // 故意不给库
	peer := int16(1)

	cases := []struct {
		name    string
		homeNod int16
	}{
		{"属于自己", 1},
		{"属于别的节点", 0},
		{"属于另一个对端", 2},
		{"负号（未初始化）", -1},
	}
	for _, c := range cases {
		err := s.UpsertRemoteAccount(t.Context(), peer, DirectoryAccount{HomeNode: c.homeNod})
		if c.homeNod == peer {
			if err != ErrDisabled {
				t.Fatalf("%s：归属正确时应走到连库检查并返回 ErrDisabled，实际 %v", c.name, err)
			}
			continue
		}
		if err != ErrRemoteOwnership {
			t.Fatalf("🔴 %s：应返回 ErrRemoteOwnership，实际 %v —— 越权写入没有被拦住", c.name, err)
		}
	}
}

// TestDirectoryDigestFormat 指纹格式跨版本、跨机器比较，必须逐字节稳定。
func TestDirectoryDigestFormat(t *testing.T) {
	cases := []struct {
		rows, maxSeq int64
		want         string
	}{
		{0, 0, "0:0"},
		{1, 1, "1:1"},
		{280, 280, "280:280"},
		{3, 9007199254740991, "3:9007199254740991"},
	}
	for _, c := range cases {
		if got := formatDirectoryDigest(c.rows, c.maxSeq); got != c.want {
			t.Fatalf("formatDirectoryDigest(%d,%d) = %q，期望 %q", c.rows, c.maxSeq, got, c.want)
		}
	}
	// 行数变化与序号变化都必须换指纹，否则漂移检测抓不到。
	if formatDirectoryDigest(1, 5) == formatDirectoryDigest(2, 5) {
		t.Fatalf("行数变化没改变指纹")
	}
	if formatDirectoryDigest(1, 5) == formatDirectoryDigest(1, 6) {
		t.Fatalf("序号变化没改变指纹")
	}
}

// TestDemoteTreatsNodeZeroAsPeer 0 是合法节点号，不许被当成「未赋值」短路掉。
//
// 这条测试原来断言的是**相反**的行为：`peerNode <= 0` 时直接返回 (0,nil)，
// 理由是「一个没赋值的 int16（默认 0）传进来会把本节点全部账号软删」。
// 担心的事故是真的，但结论错了 —— 0 恰恰是最常见的对端（第一个部署的机器），
// 短路掉它等于「n0 上删掉的人，在别的节点上永远下不掉」。
//
// 真事故（这是本组测试唯一一次把错行为钉死）：
//
//	federation_peers 的 CHECK (node_id BETWEEN 1 AND 1023) 让 n1 存不下
//	「我拉到 n0 的哪儿了」，于是每 10 秒全量重拉一遍，而账号其实是同步成功的。
//
// 现在负数是唯一的非法值；调用方保证 peerNode 来自 ParseNodeID 校验过的清单条目。
func TestDemoteTreatsNodeZeroAsPeer(t *testing.T) {
	var s *Store // 故意不给库：要证明它**走到了**连库检查，而不是提前返回
	for _, node := range []int16{-1, -32768} {
		n, err := s.DemoteMissingRemoteAccounts(t.Context(), node, nil)
		if err != nil || n != 0 {
			t.Fatalf("peerNode=%d 应返回 (0,nil)，实际 (%d,%v)", node, n, err)
		}
	}
	// 0 和正数都必须走到连库那一步（无库 → ErrDisabled），说明没有被短路。
	for _, node := range []int16{0, 1, 3} {
		if _, err := s.DemoteMissingRemoteAccounts(t.Context(), node, nil); err != ErrDisabled {
			t.Fatalf("🔴 peerNode=%d 无库时应返回 ErrDisabled（证明它被当成真对端处理），实际 %v",
				node, err)
		}
	}
}

// TestDropStaleTombstoneGuards SQL 层面的四条不变式，少一条就会删错人。
//
// 这条语句是**唯一**会物理删账号的同步路径。它跑在「对端送来一个与本机同名副本
// 冲突的账号」这个分支上，也就是最容易被数据异常触发的地方。
func TestDropStaleTombstoneGuards(t *testing.T) {
	sql := dropStaleTombstoneSQL

	// ① 只删对端的副本。有这一条，本地真人在册账号永远不可能被它删掉。
	if !strings.Contains(sql, "home_node = $1") {
		t.Fatalf("🔴 缺少 home_node = $1：会删到本节点自己的账号")
	}
	// ② 只删墓碑。在册副本同名时不删 —— 那种情况必须留给人判断。
	if !strings.Contains(sql, "deleted_at IS NOT NULL") {
		t.Fatalf("🔴 缺少 deleted_at IS NOT NULL：会把在册的同名副本删掉")
	}
	// ③ 不删即将写入的那一行。
	if !strings.Contains(sql, "id <> $2") {
		t.Fatalf("缺少 id <> $2：可能删掉刚写进去的那条")
	}
	// ④ 两个唯一索引分支都要覆盖，只写 username 会漏掉归一化同名的冲突。
	if !strings.Contains(sql, "username = $3") || !strings.Contains(sql, "username_norm = $4") {
		t.Fatalf("用户名匹配必须同时覆盖 username 与 username_norm")
	}
	// ⑤ 参数顺序与 dropStaleTombstone 传参必须一致（4 个参数）。
	if n := strings.Count(sql, "$"); n != 4 {
		t.Fatalf("占位符个数 = %d，期望 4（peerNode, id, username, usernameNorm）", n)
	}
	// ⑥ 绝不许出现「无条件删」的形状。
	if strings.Contains(strings.ToUpper(sql), "TRUNCATE") || !strings.Contains(sql, "WHERE") {
		t.Fatalf("🔴 语句不是带条件的 DELETE")
	}
}

// TestDropStaleTombstoneNoopWithoutDB 无库时安全返回，不 panic。
func TestDropStaleTombstoneNoopWithoutDB(t *testing.T) {
	var s *Store
	if _, err := s.dropStaleTombstone(t.Context(), 0, DirectoryAccount{ID: 1, Username: "a"}); err != ErrDisabled {
		t.Fatalf("无库时应返回 ErrDisabled，实际 %v", err)
	}
}

// TestDirectoryNoopWhenNoDB 无库模式下全部方法安全返回，不 panic。
// main.go 在 DANGEROUS_DB_DSN 缺失时仍会把这些方法挂上路由。
func TestDirectoryNoopWhenNoDB(t *testing.T) {
	var s *Store
	if _, _, err := s.DirectoryDigest(t.Context(), 1); err != ErrDisabled {
		t.Fatalf("DirectoryDigest 期望 ErrDisabled，实际 %v", err)
	}
	if _, _, _, err := s.ListDirectory(t.Context(), 1, 0, 500); err != ErrDisabled {
		t.Fatalf("ListDirectory 期望 ErrDisabled，实际 %v", err)
	}
	if _, err := s.CountRemoteAccounts(t.Context(), 1); err != ErrDisabled {
		t.Fatalf("CountRemoteAccounts 期望 ErrDisabled，实际 %v", err)
	}
}

// splitTopLevel 按逗号切分，但忽略括号内的逗号。
// SQL 里有 NULLIF($7,”)、($10 = 'admin') 这种带逗号的片段，直接 strings.Split 会切错。
func splitTopLevel(s string) []string {
	var out []string
	depth := 0
	cur := strings.Builder{}
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch c {
		case '(':
			depth++
			cur.WriteByte(c)
		case ')':
			depth--
			cur.WriteByte(c)
		case ',':
			if depth == 0 {
				out = append(out, strings.TrimSpace(cur.String()))
				cur.Reset()
				continue
			}
			cur.WriteByte(c)
		default:
			cur.WriteByte(c)
		}
	}
	if t := strings.TrimSpace(cur.String()); t != "" {
		out = append(out, t)
	}
	return out
}
