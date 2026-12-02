package textoutput

import "testing"

func TestR7StitchSuffix(t *testing.T) {
	for _, tc := range []struct {
		name, prefix, full, suffix string
		status                     SuffixStatus
	}{
		{"Chinese punctuation", "今天下午", "今天下午，开会。", "，开会。", SuffixReady},
		{"temporary punctuation", "今天下午．", "今天下午，开会。", "开会。", SuffixReady},
		{"normalize trailing stops", "今天下午! ", "今天下午，开会。", "开会。", SuffixReady},
		{"only punctuation differs", "今天下午。", "今天下午！", "", SuffixAlreadyComplete},
		{"repeated anchor", "今天下午", "今天下午，今天下午开会。", "", SuffixAmbiguous},
		{"overlapping repetition", "哈哈", "哈哈哈，好的。", "", SuffixAmbiguous},
		{"anchor repeats in longer prefix", "今天下午安排线上全体会议", "今天下午安排线上全体会议，再开另一场线上全体会议", "", SuffixAmbiguous},
		{"short anchor", "对", "对，开会。", "", SuffixAmbiguous},
		{"different prefix", "昨天下午", "今天下午，开会。", "", SuffixNoAlignment},
		{"cannot erase internal stop", "我们去。", "我们去散步。", "", SuffixNoAlignment},
		{"combining mark", "recent cafe", "recent cafe\u0301 today", "", SuffixNoAlignment},
		{"emoji join", "今天来了👩", "今天来了👩\u200d🚒，开会。", "", SuffixNoAlignment},
		{"absent prefix", "。", "今天下午开会。", "", SuffixNoAlignment},
		{"invalid UTF8", "\xff", "今天下午开会。", "", SuffixNoAlignment},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, status := stitchSuffix(tc.prefix, tc.full)
			if got != tc.suffix || status != tc.status {
				t.Fatalf("suffix=%q status=%s, want %q %s", got, status, tc.suffix, tc.status)
			}
		})
	}
}
