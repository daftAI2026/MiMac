// [INPUT] One complete utterance and its protection mask.
// [OUTPUT] An explicitly spelled filename with its original cue and punctuation.
// [POS] Opt-in closed grammar for filename reconstruction.
// [PROTOCOL]: 变更时更新此头部，然后检查 CLAUDE.md
package textcleanup

import "regexp"

var spelling = regexp.MustCompile(`^(?:文件名为?|保存为) [A-Za-z]{1,32}( 点 )(?:sh|go|py|txt|ts)[。！？.!?]?$`)

func filename(s string, locked mask) (string, bool) {
	p := spelling.FindStringSubmatchIndex(s)
	if p == nil || locked.touches(0, len(s)) {
		return s, false
	}
	return s[:p[2]] + "." + s[p[3]:], true
}
