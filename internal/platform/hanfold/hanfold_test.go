package hanfold

import (
	"runtime"
	"strings"
	"testing"
	"unicode/utf8"
)

func TestSimplified(t *testing.T) {
	input := "台灣繁體字：這個軟體需要啟動，請按下按鈕。"
	want := input
	if runtime.GOOS == "darwin" {
		want = "台湾繁体字：这个软体需要启动，请按下按钮。"
	}
	if got := Simplified(input); got != want {
		t.Fatalf("Simplified(%q) = %q, want %q", input, got, want)
	}
}

func TestSimplifiedBatchKeepsLineBreaksAndRuneCount(t *testing.T) {
	input := "繁體提示\n這個軟體需要啟動。\n\n請按下按鈕。"
	got := Simplified(input)
	if strings.Count(got, "\n") != strings.Count(input, "\n") {
		t.Fatalf("newline count changed: got %q", got)
	}
	if utf8.RuneCountInString(got) != utf8.RuneCountInString(input) {
		t.Fatalf("rune count changed: got %q", got)
	}
	if !sameLineBreaks(input, got) {
		t.Fatalf("line break positions changed: got %q", got)
	}
	if runtime.GOOS == "darwin" && !strings.Contains(got, "繁体提示\n这个软体需要启动。") {
		t.Fatalf("batch conversion did not transform each line: %q", got)
	}
}

func TestSimplifiedConcurrent(t *testing.T) {
	const workers = 12
	results := make(chan string, workers)
	for i := 0; i < workers; i++ {
		go func() {
			results <- Simplified("這個輸入包含繁體字。")
		}()
	}
	for i := 0; i < workers; i++ {
		got := <-results
		want := "這個輸入包含繁體字。"
		if runtime.GOOS == "darwin" {
			want = "这个输入包含繁体字。"
		}
		if got != want {
			t.Fatalf("concurrent Simplified result = %q, want %q", got, want)
		}
	}
}

func TestSimplifiedReturnsInvalidUTF8Unchanged(t *testing.T) {
	input := "繁" + string([]byte{0xff}) + "體"
	if got := Simplified(input); got != input {
		t.Fatalf("Simplified(invalid UTF-8) = %q, want unchanged %q", got, input)
	}
}

func BenchmarkSimplifiedBatch(b *testing.B) {
	input := strings.Repeat("台灣繁體字：這個軟體需要啟動，請按下按鈕。\n", 16)
	b.ReportAllocs()
	b.SetBytes(int64(len(input)))
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		_ = Simplified(input)
	}
}
