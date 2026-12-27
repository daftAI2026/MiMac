// [INPUT]: Synthetic preview, accepted formatting, and Final correction pairs.
// [OUTPUT]: Reuse only for exact content or one uniquely anchored small tail edit.
// [POS]: Regression coverage for preserving safe formatting and rejecting drift.
// [PROTOCOL]: Changes follow internal/textpolish/CLAUDE.md.

package textpolish

import "testing"

func TestReuseShortExactContent(t *testing.T) {
	preview := "你好世界"
	polished := "你好，世界。"
	if got, ok := ReuseShort(preview, polished, preview); !ok || got != polished {
		t.Fatalf("ReuseShort() = %q, %v; want %q, true", got, ok, polished)
	}
}

func TestReuseShortFormattingDrift(t *testing.T) {
	preview := "你好世界"
	polished := "你好，世界。"
	final := "你好世界。"
	want := polished
	if got, ok := ReuseShort(preview, polished, final); !ok || got != want {
		t.Fatalf("ReuseShort() = %q, %v; want %q, true", got, ok, want)
	}
}

func TestReuseShortTailCorrectionKeepsPrefixAndSentencePunctuation(t *testing.T) {
	preview := "我们今天下午去公园散步"
	polished := "我们今天下午，去公园散步。"
	final := "我们今天下午去公园慢步"
	want := "我们今天下午，去公园慢步。"
	if got, ok := ReuseShort(preview, polished, final); !ok || got != want {
		t.Fatalf("ReuseShort() = %q, %v; want %q, true", got, ok, want)
	}
}

func TestReuseShortRejectsPunctuationAdjacentToTailCorrection(t *testing.T) {
	preview := "请确认设备已关机"
	final := "请确认设备已关闭"
	for name, polished := range map[string]string{
		"fullwidth_comma":   "请确认设备已关，机。",
		"enumeration_comma": "请确认设备已关、机。",
		"ascii_comma":       "请确认设备已关,机.",
		"full_stop":         "请确认设备已关。机。",
	} {
		t.Run(name, func(t *testing.T) {
			if got, ok := ReuseShort(preview, polished, final); ok || got != "" {
				t.Fatalf("ReuseShort() = %q, %v; want empty, false", got, ok)
			}
		})
	}
}

func TestReuseShortRejectsUnsafeOrAmbiguousDifferences(t *testing.T) {
	cases := map[string][3]string{
		"over_budget":     {"你好世界", "你好，世界。", "你好世界！"},
		"spoken_number":   {"今天上午开会时间是三点", "今天上午，开会时间是三点。", "今天上午开会时间是五点"},
		"repeated_anchor": {"我们今天出门我们今天回家", "我们今天出门，我们今天回家。", "我们今天出门我们今天到家"},
		"identifier":      {"简单记录功能开关 flagX", "简单记录，功能开关 flagX。", "简单记录功能开关 flagY"},
		"number": {
			"本次上限为12项内容",
			"本次上限为12项内容。",
			"本次上限为13项内容",
		},
		"negation": {
			"请今天不要发送给他",
			"请今天不要发送给他。",
			"请今天发送给他",
		},
		"code": {
			"请运行 fooBar() 后确认",
			"请运行 fooBar() 后确认。",
			"请运行 fooBaz() 后确认",
		},
		"question": {
			"这件事今天可以吗",
			"这件事今天可以吗？",
			"这件事今天可以吧",
		},
		"middle_correction": {
			"我们今天上午去公园散步",
			"我们今天上午，去公园散步。",
			"我们今天下午去公园散步",
		},
		"large_tail": {
			"我们计划今天下午去公园散步",
			"我们计划今天下午，去公园散步。",
			"我们计划下个月改在室内开会",
		},
		"repeated_phrase_ambiguity": {
			"请将目标选为甲，再将目标选为甲",
			"请将目标选为甲，再将目标选为甲。",
			"请将目标选为乙，再将目标选为甲",
		},
		"tail_deletion": {
			"我们今天下午去公园散步",
			"我们今天下午，去公园散步。",
			"我们今天下午去公园",
		},
	}

	for name, input := range cases {
		t.Run(name, func(t *testing.T) {
			if got, ok := ReuseShort(input[0], input[1], input[2]); ok || got != "" {
				t.Fatalf("ReuseShort() = %q, %v; want empty, false", got, ok)
			}
		})
	}
}

func TestReuseShortRejectsUnsafePolishedCandidate(t *testing.T) {
	if got, ok := ReuseShort("请保留原句", "请改写原句。", "请保留新句"); ok || got != "" {
		t.Fatalf("ReuseShort() = %q, %v; want empty, false", got, ok)
	}
}
