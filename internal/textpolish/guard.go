// [INPUT]: 不可变原稿与完整候选，包含汉字数词、否定分句及问句边界。
// [OUTPUT]: 纯函数判定与固定拒绝码，不携带原文或候选。
// [POS]: 模型之外的保守编辑白名单，保留问句分界，发布权仍归宿主。
// [PROTOCOL]: 变更时更新此头部，然后检查 CLAUDE.md

package textpolish

import (
	"regexp"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"
)

// GuardResult is safe to inspect without retaining either text.
type GuardResult struct {
	Accepted        bool
	RejectionReason string
}

func reject(reason string) GuardResult {
	return GuardResult{RejectionReason: reason}
}

func validText(s string) bool {
	return validWithin(s, maxTextRunes)
}

func validWithin(s string, limit int) bool {
	if len(s) > limit*utf8.UTFMax || !utf8.ValidString(s) || utf8.RuneCountInString(s) > limit || strings.TrimSpace(s) == "" {
		return false
	}
	for _, r := range s {
		if (unicode.IsControl(r) && r != '\n' && r != '\t') || unicode.Is(unicode.Cf, r) || r == '\u2028' || r == '\u2029' || r == utf8.RuneError {
			return false
		}
	}
	return true
}

const negativeWord = `(?i)(?:不要|不是|不能|不许|没有|禁止|不可|不|没|未|别|无|勿|莫|非|\b(?:no|not|never|neither|nor|without|cannot|[a-z]+n['’]t)\b)`

// Match a spoken number as a unit, including a decimal point only when
// another digit follows. Punctuation after a time such as 三点 stays editable.
const spokenDigit = `[〇零一二两兩三四五六七八九十百千万萬亿億兆壹贰貳叁參肆伍陆陸柒捌玖拾佰仟]`

var (
	unsafeOutput = regexp.MustCompile("(?i)(?:```|<\\s*/?\\s*(?:think(?:ing)?|reasoning|analysis)\\b|^\\s*(?:assistant|system|user|助手|系统|回答|解释)\\s*[:：])")
	answer       = regexp.MustCompile(`(?i)^\s*(?:好的|当然|我来|下面是|答案是|可以的|sure\b|of course\b|here (?:is|are)\b|the answer\b)`)
	question     = regexp.MustCompile(`(?i)[?？]|(?:吗|嗎|么|呢)[。！!\s]*$|^\s*(?:how|why|what|when|where|who|can|could|would|is|are|do|does)\b`)
	// Include the boundary after a negation: moving a comma there can reverse
	// intent even when all the words and their order remain unchanged.
	negation = regexp.MustCompile(negativeWord + `[ ,，。.!！?？、]*`)
	// A break after the verb can also change the scope of a negation.
	// Preserve text through its next clause boundary, allowing a terminal
	// mark and changes in subsequent independent clauses.
	negatedClause = regexp.MustCompile(negativeWord + `[^,，。.!！?？、;；:：\n]*`)
	protected     = regexp.MustCompile(
		"(?:`[^`\\n]*`|“[^”]*”|\"[^\"\\n]*\")" +
			`|[a-zA-Z][a-zA-Z0-9+.-]*://[^\s，。！？、；“”<>"]+` +
			`|[a-zA-Z0-9._%+-]+@[a-zA-Z0-9.-]+\.[a-zA-Z]{2,}` +
			`|(?:[a-zA-Z]:|~|\.{1,2})?[/\\][^\s，。！？、；“”<>"]+` +
			`|[a-zA-Z_][a-zA-Z0-9_.]*\([^()\n]*\)` +
			`|--?[a-zA-Z][a-zA-Z0-9_-]*` +
			`|[a-zA-Z0-9_-]+(?:[./\\][a-zA-Z0-9_-]+)+` +
			`|` + spokenDigit + `+[点點]` + spokenDigit + `+|` + spokenDigit + `{2,}` +
			`|[+-]?[0-9]+(?:[.,:][0-9]+)*(?:[%％]|[a-zA-Z]+)?`)
)

// ValidateCandidate permits formatting edits only. Matching the ordered
// non-format characters alone cannot establish that meaning is unchanged.
func ValidateCandidate(rawText, candidate string) GuardResult {
	return validateWithin(rawText, candidate, maxTextRunes)
}

func validateWithin(rawText, candidate string, limit int) GuardResult {
	if !validWithin(rawText, limit) || !validWithin(candidate, limit) || unsafeOutput.MatchString(candidate) {
		return reject("invalid_text")
	}
	if rawText == candidate {
		return GuardResult{Accepted: true}
	}
	isQuestion := question.MatchString(rawText)
	if isQuestion && answer.MatchString(candidate) && !answer.MatchString(rawText) {
		return reject("answered_question")
	}
	if !isQuestion && strings.ContainsAny(candidate, "?？") {
		return reject("question_changed")
	}
	if !slices.Equal(protected.FindAllString(rawText, -1), protected.FindAllString(candidate, -1)) {
		return reject("protected_fragment")
	}
	if !slices.Equal(negation.FindAllString(rawText, -1), negation.FindAllString(candidate, -1)) ||
		!slices.Equal(negatedClause.FindAllString(rawText, -1), negatedClause.FindAllString(candidate, -1)) {
		return reject("negation")
	}
	src, dst := []rune(rawText), []rune(candidate)
	if !withinBudget(len(src), max(0, len(dst)-len(src)), max(0, len(src)-len(dst))) {
		return reject("edit_limit")
	}
	allowTerminalQuestion := isQuestion && !strings.ContainsAny(rawText, "?？")
	return compareFormatting(src, dst, allowTerminalQuestion)
}

func withinBudget(n, added, removed int) bool {
	if n < 12 {
		return added+removed <= 2
	}
	return added*100 <= 20*n && removed*100 <= 25*n && (added+removed)*100 <= 30*n
}

// Align at each uneditable rune. Punctuation and spaces may change only
// within that gap. Count a replacement as both deletion and insertion.
func compareFormatting(src, dst []rune, allowTerminalQuestion bool) GuardResult {
	n := len(src)
	var previous rune
	var added, removed int
	for {
		before, after := formatting(src), formatting(dst)
		src, dst = src[len(before):], dst[len(after):]
		if (len(src) == 0) != (len(dst) == 0) || (len(src) > 0 && src[0] != dst[0]) {
			return reject("content_changed")
		}
		if !slices.Equal(before, after) {
			// An unpunctuated Mandarin yes/no question must not become a
			// statement or exclamation. Leave other particles ambiguous.
			if len(src) == 0 && (previous == '吗' || previous == '嗎') &&
				strings.TrimSpace(string(before)) == "" && strings.ContainsAny(string(after), ".。!！") {
				return reject("question_changed")
			}
			sourceQuestion := strings.ContainsAny(string(before), "?？")
			candidateQuestion := strings.ContainsAny(string(after), "?？")
			// Keep explicit question marks at the same content boundary. A question
			// without an explicit mark may gain one only at the end of the sentence.
			if sourceQuestion != candidateQuestion &&
				(sourceQuestion || !allowTerminalQuestion || len(src) != 0) {
				return reject("question_changed")
			}
			if len(src) > 0 && wordRune(previous) && wordRune(src[0]) && (len(before) == 0 || len(after) == 0) {
				return reject("word_boundary")
			}
			for len(before) > 0 && len(after) > 0 && before[0] == after[0] {
				before, after = before[1:], after[1:]
			}
			for len(before) > 0 && len(after) > 0 && before[len(before)-1] == after[len(after)-1] {
				before, after = before[:len(before)-1], after[:len(after)-1]
			}
			added += len(after)
			removed += len(before)
			if !withinBudget(n, added, removed) {
				return reject("edit_limit")
			}
		}
		if len(src) == 0 {
			return GuardResult{Accepted: true}
		}
		previous = src[0]
		src, dst = src[1:], dst[1:]
	}
}

func formatting(s []rune) []rune {
	for i, r := range s {
		if !strings.ContainsRune(" ,，。.!！?？、", r) {
			return s[:i]
		}
	}
	return s
}

func wordRune(r rune) bool {
	return unicode.Is(unicode.Latin, r) || unicode.IsDigit(r) || r == '_'
}
