// [INPUT]: 中英混排、否定范围、问句、受保护片段和编辑边界样本。
// [OUTPUT]: 纯函数和 HTTP 适配器给出一致的保守判定。
// [POS]: 后验护栏的正反控及幂等回归。
// [PROTOCOL]: 变更时更新此头部，然后检查 CLAUDE.md

package textpolish

import (
	"strings"
	"testing"
)

func TestProtectedFragments(t *testing.T) {
	const address = "https" + "://127.0.0.1/a.b?q=1"
	for name, pair := range map[string][2]string{
		"version":      {"不要删除 v1.02", "不要删除 v1.2"},
		"leading_zero": {"编号 0017", "编号 17"},
		"path":         {"运行 ~/a_b/run.sh", "运行 ~/a_b/runsh"},
		"path_space":   {"运行 /tmp/a/b", "运行 /tmp/a /b"},
		"path_suffix":  {"运行 /tmp/job!", "运行 /tmp/job"},
		"windows":      {`运行 C:\tmp\a.txt`, `运行 C:\tmp\a txt`},
		"url":          {address, strings.Replace(address, "a.b", "ab", 1)},
		"email":        {"发给 a@b.cn", "发给 a@bcn"},
		"precision":    {"-0.050 kg", "-0.05 kg"},
		"unit":         {"-0.050 kg", "-0.050 g"},
		"percent":      {"3.00%", "3.0%"},
		"code":         {"调用 fooBar()", "调用 foobar()"},
		"code_gap":     {"调用 fooBar()", "调用 fooBar( )"},
		"argument":     {"传入 --dry-run", "传入 -- dry-run"},
		"quote":        {"保留 “甲乙”", "保留 “甲，乙”"},
		"order":        {"先 0017 再 0018", "先 0018 再 0017"},
		"extra":        {"请发给他", "请发给他 1"},
	} {
		t.Run(name, func(t *testing.T) { checkGuardRejection(t, pair[0], pair[1]) })
	}
	for _, raw := range []string{address, "不要删除 v1.02，编号 0017，-0.050 kg，3.00%", "运行 ~/a_b/run.sh", "发给 a@b.cn", "调用 fooBar()"} {
		if result := ValidateCandidate(raw, raw+"。"); !result.Accepted {
			t.Error(raw, result)
		}
	}
}

func TestSemanticGuard(t *testing.T) {
	for name, pair := range map[string][2]string{
		"negation":                        {"不要删除", "要删除"},
		"double_negative":                 {"不是不发，是不要删", "不是发，是不要删"},
		"flip":                            {"可以删除", "不可以删除"},
		"scope":                           {"do not enable A, enable B", "do not enable B, enable A"},
		"comma_flip":                      {"不要删", "不，要删"},
		"english_negative":                {"do not enable", "do enable"},
		"answer":                          {"帮我解释 API？", "好的，我来解释 API。"},
		"english_answer":                  {"What is this?", "Sure, here is an answer."},
		"question_removed":                {"好了吗？", "好了吗。"},
		"question_boundary_moved":         {"你要 7 个吗？明天再核对。", "你要 7 个吗。明天再核对？"},
		"english_question_boundary_moved": {"Do not ship 2 boxes? Hold for review.", "Do not ship 2 boxes. Hold for review?"},
		"question_boundary_added":         {"你要 7 个吗？明天再核对。", "你要 7 个吗？明天再核对？"},
		"english_question_boundary_added": {"Do not ship 2 boxes? Hold for review.", "Do not ship 2 boxes? Hold for review?"},
		"new_question":                    {"按时发送", "按时发送？"},
		"role":                            {"帮我解释 API？", "助手：好的。"},
		"invisible":                       {"原稿", "原\u200b稿"},
		"bidi":                            {"原稿", "原\u202e稿"},
		"added_line":                      {"原稿", "原\n稿"},
		"join_words":                      {"now here", "nowhere"},
	} {
		t.Run(name, func(t *testing.T) { checkGuardRejection(t, pair[0], pair[1]) })
	}
}

func TestEditLimits(t *testing.T) {
	for name, pair := range map[string][2]string{
		"cleared":           {"保留", ""},
		"blank":             {"保留", " "},
		"long_answer":       {"为什么？", strings.Repeat("先说结论再展开。", 20)},
		"large_deletion":    {"请把今天下午的会议记录完整保留", "保留"},
		"short_budget":      {"大家好", "大，家，好。"},
		"insertion_ratio":   {"今天下午一起去公园散步吧", "今天，下午，一起去公园散步吧。"},
		"deletion_ratio":    {"今天，下午，一起，去公园，散步", "今天下午一起去公园散步"},
		"replacement_ratio": {"今天，下午，一起去公园散步", "今天。下午。一起去公园散步"},
	} {
		t.Run(name, func(t *testing.T) { checkGuardRejection(t, pair[0], pair[1]) })
	}
	for _, pair := range [][2]string{
		{"你好世界", "你好，世界。"},
		{"用 Go调用 API", "用 Go 调用 API"},
		{"帮我解释 API？", "帮我解释 API?"},
		{"好了吗", "好了吗？"},
		{"你要 7 个吗？明天再核对。", "你要 7 个吗？明天再核对。"},
		{"Do not ship 2 boxes? Hold for review.", "Do not ship 2 boxes? Hold for review."},
		{"今天要 7 个，明天再核对", "今天要 7 个，明天再核对。"},
		{"今天下午一起去公园散步吧", "今天下午，一起去公园散步吧。"},
		{"今天，下午，一起去公园散步吧", "今天。下午。一起去公园散步吧"},
	} {
		if !ValidateCandidate(pair[0], pair[1]).Accepted || !ValidateCandidate(pair[1], pair[1]).Accepted {
			t.Error(pair)
		}
	}
}

func checkGuardRejection(t *testing.T, raw, candidate string) {
	t.Helper()
	result := ValidateCandidate(raw, candidate)
	if result.Accepted || result.RejectionReason == "" {
		t.Fatal("guard accepted unsafe change")
	}
	resp, err := runReply(t, raw, reply(candidate), false)
	wantRejected(t, resp, err)
	if strings.TrimSpace(candidate) != "" && (resp.Status != StatusRejected || resp.RejectionReason != result.RejectionReason) {
		t.Fatalf("guard mismatch %+v vs %+v", result, resp)
	}
}

func TestNegationScopeAcrossFormatting(t *testing.T) {
	for _, pair := range [][2]string{
		{"我没说他偷钱", "我没说，他偷钱。"},
		{"我没说，他偷钱。", "我没说他偷钱。"},
		{"没有决定今天出发", "没有决定。今天出发"},
		{"do not say he left", "do not say, he left."},
		{"请不要转账，明天再说", "请不要转账明天，再说"},
	} {
		raw, polished := pair[0], pair[1]
		if ValidateCandidate(raw, polished).Accepted {
			t.Errorf("changed negated clause accepted: %q -> %q", raw, polished)
		}
		if _, ok := ReuseShort(raw, polished, raw); ok {
			t.Errorf("reused punctuation change in %q", raw)
		}
	}
	for _, pair := range [][2]string{
		{"我没说他偷钱", "我没说他偷钱。"},
		{"不用等，明天再说我们先走", "不用等，明天再说，我们先走。"},
		{"这件事我不确定", "这件事，我不确定。"},
		{"do not send it", "do not send it."},
	} {
		if out, ok := ReuseShort(pair[0], pair[1], pair[0]); !ok || out != pair[1] {
			t.Errorf("safe formatting lost: %q", pair[1])
		}
	}
}

func TestSpokenAmountsAndTerminalQuestions(t *testing.T) {
	for _, pair := range [][2]string{
		{"报价是三百五元吗", "报价是三百，五元吗？"},
		{"总价二点五万元", "总价二点，五万元"},
		{"合计壹仟贰佰", "合计壹仟 贰佰"},
		{"编号二〇二六", "编号二〇，二六"},
		{"首款三百，五天到", "首款三百五天到"},
		{"你今天去吗", "你今天去吗。"},
		{"第一句？你确定吗", "第一句？你确定吗！"},
	} {
		t.Run(pair[0], func(t *testing.T) { checkGuardRejection(t, pair[0], pair[1]) })
	}
	for _, pair := range [][2]string{
		{"报价是三百五元吗", "报价是三百五元吗？"},
		{"你今天去吗", "你今天去吗"},
		{"今天出发", "今天出发。"},
		{"现在三点开会", "现在三点，开会。"},
		{"一共五元", "一共五元。"},
	} {
		if g := ValidateCandidate(pair[0], pair[1]); !g.Accepted {
			t.Error(pair, g)
		}
	}
}
