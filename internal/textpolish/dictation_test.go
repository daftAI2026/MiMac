// [INPUT] Synthetic final dictations, explicit corrections and adversarial edits.
// [OUTPUT] Exactly one authorized completion, without weakening the manual route.
// [POS] Post-stop speech adapter tests.
package textpolish

import (
	"io"
	"net/http"
	"strings"
	"testing"
)

func TestDictationSpokenRevision(t *testing.T) {
	for _, tc := range []struct {
		name, raw, edit string
		accept          bool
	}{
		{"format", "明天开会", "明天开会。", true},
		{"filler", "呃，我们明天出发。", "我们明天出发。", true},
		{"preserve_reply", "嗯，我同意。", "我同意。", false},
		{"retain_context", "工单 42 不要删。我们周三开会，改到周四开会。", "工单 42 不要删。我们周四开会。", true},
		{"modify_context", "工单 42 不要删。我们周三开会，改到周四开会。", "工单 43 不要删。我们周四开会。", false},
		{"carry_day", "明天上午开会，改到下午开会。", "明天下午开会。", true},
		{"partial_date", "明天上午开会，改到下午开会。", "下午开会。", false},
		{"two_people", "我和小李明天开会，改到后天开会。", "我和小李后天开会。", true},
		{"quoted_context", "标题用“计划”。我们明天开会，改到后天开会。", "标题用“计划”。我们后天开会。", true},
		{"quote_spans_sentences", "原话是“这件事。我们明天开会，改到后天开会。”", "原话是“这件事。我们后天开会。”", false},
		{"two_targets", "周三和周四，改成周五。", "周三和周五。", false},
		{"replace", "我们明天上午开会，改成明天下午开会。", "我们明天下午开会。", true},
		{"cross_piece", "项目照常。会议安排在周三。不对，改到周四。", "项目照常。会议安排在周四。", true},
		{"changing_day", "我们周三开会，不对，周四开会。", "我们周四开会。", true},
		{"last_slot", "时间是周三，改为周五。", "时间是周五。", true},
		{"new_day", "我们周三开会，不对，周四开会。", "我们周五开会。", false},
		{"two_days", "周三和周四都开会。", "周四开会。", false},
		{"keep_subject", "甲方周三开会，改成周四开会。", "乙方周四开会。", false},
		{"other_verb", "我们明天开会，改成明天出差。", "我们明天出差。", false},
		{"money", "金额是500元，改为600元。", "金额是600元。", false},
		{"negation", "不要把周三改成周四。", "周四。", false},
		{"deny", "不要上传录音。", "上传录音。", false},
		{"question", "周三，改成周四吗？", "周四。", false},
		{"quote", "原文是“周三，改成周四”。", "原文是“周四”。", false},
		{"code", "变量 x=3，改成 x=4。", "变量 x=4。", false},
		{"extra", "我们明天开会。", "好的，明天开会。", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			calls := 0
			client := providerClient(t, deepSeekChatEndpoint, func(r *http.Request) (*http.Response, error) {
				calls++
				b, _ := io.ReadAll(r.Body)
				if !strings.Contains(string(b), dictationPrompt) || !strings.Contains(string(b), tc.raw) || strings.Contains(string(b), "scoped_terms\":[") {
					t.Error("unexpected outbound data")
				}
				return providerJSON(200, `{"id":"test","object":"chat.completion","created":1,"model":"fixed","choices":[{"index":0,"message":{"role":"assistant","content":"`+tc.edit+`"},"finish_reason":"stop"}]}`)
			})
			got, err := client.PolishDictation(t.Context(), Request{Mode: ModeAutoCloudExplicit, ExplicitlyAuthorized: true, RawText: tc.raw})
			if calls != 1 || (err == nil && got.Status == StatusAccepted && got.Candidate == tc.edit) != tc.accept || !tc.accept && got.Candidate != "" {
				t.Fatalf("accept=%v calls=%d status=%s reason=%v", tc.accept, calls, got.Status, err)
			}
		})
	}
}
