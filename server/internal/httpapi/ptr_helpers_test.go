package httpapi

// 表格化用例里需要「指向字面量的指针」（slotInput 的可选字段是 *float64 / *int）。
// 定义一个而不是到处写局部变量，是为了让用例表本身能被一眼读完。

func floatPtr(v float64) *float64 { return &v }

func intPtr(v int) *int { return &v }
