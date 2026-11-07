// Package seeds 内嵌预置敏感词库（T03/C1）。
//
// 词库为「通用运营治理词」6 类约 280 条，仅含真实但通用的运营治理词条；
// 明确排除政治敏感词表、露骨色情词、暴恐词、真实手机号/证件号/银行卡号。
// 词条正文只存在于 preset_terms.tsv 数据文件内，代码 / 文档 / 注释不复述。
package seeds

import _ "embed"

// PresetTermsTSV 是编译期内嵌的预置词库 TSV。
// 列：preset_key \t category \t term_or_pattern \t rule_type \t scope \t match_mode \t priority
//
//go:embed preset_terms.tsv
var PresetTermsTSV []byte
