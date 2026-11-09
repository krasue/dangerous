package bot

// FailoverPlanner 是 D3 自动 failover 的纯决策器。
//
// 与「手动互切」彻底分离：本结构只读候选序列 / 错误分类，绝不持有也不写
// bot_profiles.primary_slot。运行时临时接管，只在 bot_call_logs 记实际槽位。
type FailoverPlanner struct{}

// ShouldFailover 判断某错误分类是否可降级：
// 仅 timeout / network（含 5xx）/ rate_limit（429）降级；
// 401/403（auth）、404（model_not_found）、400（unknown）、content_refused、
// unknown 一律不降级（配置 / 参数 / 内容类，重试无益且放大风险）。
func (p FailoverPlanner) ShouldFailover(c ErrorClass) bool {
	switch c {
	case ErrTimeout, ErrNetwork, ErrRateLimit:
		return true
	default:
		return false
	}
}

// Candidates 生成候选序列：[primary_slot] + 其余「已配置且 enabled」槽按槽号升序（去重），
// 最多 3 个。主为槽 2 时序列 = [2,1,3]。
//
// 🔴 本函数只读，绝不修改 primary 指针或任何槽位配置。
func (p FailoverPlanner) Candidates(primary int, slots []SlotRef) []int {
	seen := make(map[int]bool, MaxSlots+1)
	out := make([]int, 0, MaxSlots)

	// 主槽：即使未在 slots 里登记，也作为首候选（存在性由应用层保证）。
	if primary >= 1 && primary <= MaxSlots {
		seen[primary] = true
		out = append(out, primary)
	}
	// 其余已配置且 enabled 的槽，按槽号升序。
	for slot := 1; slot <= MaxSlots; slot++ {
		if seen[slot] {
			continue
		}
		found := false
		for _, ref := range slots {
			if ref.Slot == slot && ref.Enabled && ref.Configured {
				found = true
				break
			}
		}
		if !found {
			continue
		}
		seen[slot] = true
		out = append(out, slot)
		if len(out) >= MaxSlots {
			break
		}
	}
	return out
}

// MaxDowngrades 返回最多降级次数（2），即总最多 3 次调用。
func (p FailoverPlanner) MaxDowngrades() int { return MaxFailoverDowngrades }

// AllowedAttempts 计算在 failover_enabled 开关下允许的总调用次数：
// 关闭时只调主槽 1 次；开启时 min(候选数, 1+MaxDowngrades)。
func (p FailoverPlanner) AllowedAttempts(failoverEnabled bool, candidateCount int) int {
	if !failoverEnabled {
		return 1
	}
	n := 1 + p.MaxDowngrades()
	if candidateCount < n {
		n = candidateCount
	}
	if n < 1 {
		n = 1
	}
	return n
}

// FailoverPlan 是一次调用的状态机输入/输出描述，供 service 编排与单测断言。
type FailoverPlan struct {
	Candidates      []int
	AttemptsAllowed int
	UsedSlot        int  // 实际成功/最终使用的槽位
	FailoverFrom    *int // 非 nil 表示发生过降级，记录来源槽（通常是主槽）
	Attempt         int  // 0 起算的实际尝试序号
	Downgrades      int  // 实际降级次数
}
