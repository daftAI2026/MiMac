package textpolish

import (
	"strings"
	"testing"
)

func TestCompletePrefix(t *testing.T) {
	tests := []struct {
		name string
		in   string
		want string
	}{
		{name: "empty", in: "", want: ""},
		{name: "unfinished", in: "还没说完", want: ""},
		{name: "chinese sentence then unfinished", in: "第一句。第二句还没说完", want: "第一句。"},
		{name: "english sentence then unfinished", in: "First sentence. Second one is open", want: "First sentence."},
		{name: "terminal ascii period waits for context", in: "First sentence.", want: ""},
		{name: "english closing quote stays with sentence", in: `He said, "Done." Next thought`, want: `He said, "Done."`},
		{name: "closing quote stays with sentence", in: "他说：“好了。”下一句还没说完", want: "他说：“好了。”"},
		{name: "mixed end marks stay together", in: "Are you sure?! Next thought", want: "Are you sure?!"},
		{name: "version number", in: "当前版本 v1.2 仍在使用", want: ""},
		{name: "decimal and dotted number", in: "数值是 3.14，版本是 1.2.3", want: ""},
		{name: "url scheme and query", in: "查看 https://example.com/search?q=go?next=1 后续", want: ""},
		{name: "url query marker at snapshot end is held", in: "Open https://example.com?", want: ""},
		{name: "bare url and query", in: "查看 example.com/path?q=go 后续", want: ""},
		{name: "ellipsis is not a boundary", in: "等等……还没结束", want: ""},
		{name: "ascii ellipsis is not a boundary", in: "Wait... maybe later", want: ""},
		{name: "ellipsis before later sentence", in: "Wait... Really?", want: "Wait... Really?"},
		{name: "terminal url punctuation", in: "Open https://example.com/path. Next thought", want: "Open https://example.com/path."},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			got := CompletePrefix(test.in)
			if got != test.want {
				t.Fatalf("CompletePrefix(%q) = %q, want %q", test.in, got, test.want)
			}
			if len(got) > len(test.in) || test.in[:len(got)] != got {
				t.Fatalf("result %q is not a byte-exact prefix of %q", got, test.in)
			}
		})
	}
}

func TestCompletePrefixLongTailLimit(t *testing.T) {
	short := strings.Repeat("界", carryPrefixMaxRunes)
	long := short + "界"
	if got := CompletePrefix(short); got != "" {
		t.Fatalf("400-rune unfinished tail = %q, want empty", got)
	}
	if got := CompletePrefix(long); got != long {
		t.Fatalf("401-rune unfinished tail length = %d, want %d", len([]rune(got)), len([]rune(long)))
	}

	longAfterSentence := "完成。" + long
	if got := CompletePrefix(longAfterSentence); got != longAfterSentence {
		t.Fatalf("long unfinished suffix was not released in full")
	}
}

func TestCompletePrefixAppendOnlyMonotonicity(t *testing.T) {
	snapshotsBySequence := [][]string{
		{"前句。", "前句。下一句", "前句。下一句话", "前句。下一句话！", "前句。下一句话！再说一点"},
		{"First sentence.", "First sentence. Next"},
		{"3.", "3.1", "3.14", "3.14. Next"},
		{"Open https://example.com?", "Open https://example.com?q=1", "Open https://example.com?q=1. Next"},
		{strings.Repeat("界", 400), strings.Repeat("界", 401), strings.Repeat("界", 401) + "。", strings.Repeat("界", 401) + "。后文"},
	}
	for _, snapshots := range snapshotsBySequence {
		previousPrefix := ""
		for _, snapshot := range snapshots {
			prefix := CompletePrefix(snapshot)
			if !strings.HasPrefix(prefix, previousPrefix) {
				t.Fatalf("append-only snapshot retracted prefix: previous=%q current=%q", previousPrefix, prefix)
			}
			previousPrefix = prefix
		}
	}
}
