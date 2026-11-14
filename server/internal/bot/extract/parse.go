package extract

// 解析模型回的那段 JSON。
//
// ── 为什么这一段必须「宽容读取、严格校验」──
// 读取宽容：模型经常把 JSON 包在 markdown 代码块里，或者在前后加一句废话。
// 因为「外面多了一行字」就整批丢弃，等于每次都在白烧一次调用。
//
// 校验严格：**单条非法只丢那一条**，不是整批失败。一次抽取里模型给了 3 条、
// 其中 1 条 body 超长，正确的结果是落 2 条 —— 整批丢弃会让「一条坏的把两条好的
// 一起废掉」，而整批接受会让超长内容进库（后面顶掉预算）。
//
// ── 这里出现的每个字符串都是格式契约，不是提示词 ──
// "items" / "kind" / "title" / "body" / "confidence" 是**字段名**，
// "fact" / "episode" / "relation" 是**枚举值**。它们属于程序与运营方之间的接口
// （见 docs/EXTRACT-contract-v1.0.md），不是「请从以下对话中提取事实」那类要发给
// 模型的句子 —— 后者归运营方，程序里一个字都不许写。
//
// 🔴 非法 JSON **不重试**：重试只会再烧一次钱，而且同一个模型对着同一段输入
// 大概率再吐一次同样的畸形输出。记 error_class=extract_parse 就够了。

import (
	"encoding/json"
	"errors"
	"sort"
	"strconv"
	"strings"

	"github.com/qclaw/dangerous/internal/bot/learn"
)

// ErrParse 表示模型的输出根本不是可解析的 JSON（连宽容读取也救不回来）。
var ErrParse = errors.New("extract: model output is not parseable json")

// 丢弃原因（进日志做分类计数，**不含任何内容**）。
const (
	DropKindInvalid      = "kind_invalid"
	DropTitleEmpty       = "title_empty"
	DropBodyEmpty        = "body_empty"
	DropTitleTooLong     = "title_too_long"
	DropBodyTooLong      = "body_too_long"
	DropConfidenceRange  = "confidence_range"
	DropOverResponseCap  = "over_response_cap"
	DropUnknownItemShape = "item_shape"
)

// Item 是一条通过校验的抽取结果（可直接转成 learn.Item 落库）。
type Item struct {
	Kind       learn.Kind
	Title      string
	Body       string
	Confidence float64
}

// Result 是一次解析的结果。
type Result struct {
	// Items 是通过校验的条目（顺序与模型给出的一致）。
	Items []Item
	// Dropped 是被丢弃的条数。
	Dropped int
	// Reasons 是丢弃原因的计数（按次数降序，便于日志里一眼看出主要问题）。
	Reasons []string
}

// wire 是模型的输出契约（宽容读取：items 缺失 / null 都按 0 条处理）。
type wire struct {
	Items *[]wireItem `json:"items"`
}

type wireItem struct {
	Kind       string   `json:"kind"`
	Title      string   `json:"title"`
	Body       string   `json:"body"`
	Confidence *float64 `json:"confidence"`
}

// ParseModelOutput 解析并校验模型输出。
//
// 返回的 error 只可能是 ErrParse（不是 JSON）；其余问题都体现为 Result.Dropped /
// Result.Reasons —— 调用方据此记一条日志，然后正常收工（不重试）。
func ParseModelOutput(raw string) (Result, error) {
	var out Result
	text := normalizeJSONText(raw)
	if text == "" {
		return out, ErrParse
	}
	var w wire
	if err := json.Unmarshal([]byte(text), &w); err != nil {
		return out, ErrParse
	}
	if w.Items == nil {
		// {"items": null} 或 {} 或 {"items":[]}：都是「这次没有值得记的」。
		return out, nil
	}

	reasons := make(map[string]int, 4)
	drop := func(reason string) {
		out.Dropped++
		reasons[reason]++
	}

	for i, it := range *w.Items {
		if i >= MaxItemsPerResponse {
			// 超长列表只取前 MaxItemsPerResponse 条（剩下的按丢弃计数），
			// 但真正的落库上限是配置里的 max_per_turn，这里只是防御性上限。
			drop(DropOverResponseCap)
			continue
		}
		kind := learn.Kind(strings.TrimSpace(it.Kind))
		switch kind {
		case learn.KindFact, learn.KindEpisode, learn.KindRelation:
		case "":
			drop(DropKindInvalid)
			continue
		default:
			// knowledge 也在这里被拒：知识是 bot 级（scope='bot'），
			// 不该由「这个人的对话」抽出来塞进他的记忆里。
			drop(DropKindInvalid)
			continue
		}
		title := strings.TrimSpace(it.Title)
		body := strings.TrimSpace(it.Body)
		if title == "" {
			drop(DropTitleEmpty)
			continue
		}
		if body == "" {
			drop(DropBodyEmpty)
			continue
		}
		// 超长**丢弃不截断**（截断会产生半句话，见 learn/budget.go 的裁决）。
		if len([]rune(title)) > MaxTitleChars {
			drop(DropTitleTooLong)
			continue
		}
		if len([]rune(body)) > MaxBodyChars {
			drop(DropBodyTooLong)
			continue
		}
		conf := DefaultConfidence
		if it.Confidence != nil {
			conf = *it.Confidence
			if conf < 0 || conf > 1 {
				drop(DropConfidenceRange)
				continue
			}
		}
		out.Items = append(out.Items, Item{
			Kind: kind, Title: title, Body: body, Confidence: conf,
		})
	}
	out.Reasons = sortedReasons(reasons)
	return out, nil
}

// normalizeJSONText 做三件宽容处理：去空白、剥 markdown 代码块、剥前后废话。
//
// 剥前後废话的判据是「第一个 { 到最后一个 }」—— 只在第一次 Unmarshal 失败后
// 才用（正常输出不该走这条路，所以它不会掩盖「模型多吐了一段对象」这种问题：
// 那种情况解析出来的是第一个对象，若它是 {} 则 0 条，不会误落内容）。
func normalizeJSONText(raw string) string {
	text := strings.TrimSpace(raw)
	if text == "" {
		return ""
	}
	if strings.HasPrefix(text, "```") {
		// 去掉第一行（``` 或 ```json）与结尾的 ```
		if nl := strings.IndexByte(text, '\n'); nl >= 0 {
			text = text[nl+1:]
		}
		if idx := strings.LastIndex(text, "```"); idx >= 0 {
			text = text[:idx]
		}
	}
	text = strings.TrimSpace(text)
	if json.Valid([]byte(text)) {
		return text
	}
	start := strings.IndexByte(text, '{')
	end := strings.LastIndexByte(text, '}')
	if start < 0 || end <= start {
		return text // 交给 Unmarshal 报错
	}
	return strings.TrimSpace(text[start : end+1])
}

// sortedReasons 把原因计数拍成「次数降序 + 名称升序」的字符串列表。
//
// 用排序后的 []string 而不是 map：日志里 map 的顺序不稳定，同一类故障在两次
// 日志里长得不一样，grep 与对比都变难。
func sortedReasons(counts map[string]int) []string {
	if len(counts) == 0 {
		return nil
	}
	type pair struct {
		reason string
		n      int
	}
	pairs := make([]pair, 0, len(counts))
	for reason, n := range counts {
		pairs = append(pairs, pair{reason: reason, n: n})
	}
	sort.Slice(pairs, func(i, j int) bool {
		if pairs[i].n != pairs[j].n {
			return pairs[i].n > pairs[j].n
		}
		return pairs[i].reason < pairs[j].reason
	})
	out := make([]string, 0, len(pairs))
	for _, p := range pairs {
		out = append(out, p.reason+"="+strconv.Itoa(p.n))
	}
	return out
}
