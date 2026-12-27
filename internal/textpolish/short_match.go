// [INPUT] A preview, its formatting candidate, and authoritative Final.
// [OUTPUT] A verified candidate or a miss for the normal Final path.
// [POS] No inference, cross-press state or delivery.
package textpolish

import (
	"slices"
	"strings"
	"unicode"
)

// ReuseShort takes words only from Final. Try the validated candidate first,
// then a single, uniquely anchored substitution near the end of the sentence.
func ReuseShort(preview, polished, final string) (string, bool) {
	if !ValidateCandidate(preview, polished).Accepted || !validText(final) {
		return "", false
	}
	if preview == final {
		return polished, true
	}
	if question.MatchString(preview) != question.MatchString(final) ||
		!slices.Equal(protected.FindAllString(preview, -1), protected.FindAllString(final, -1)) ||
		!slices.Equal(negation.FindAllString(preview, -1), negation.FindAllString(final, -1)) {
		return "", false
	}
	if ValidateCandidate(final, polished).Accepted {
		return polished, true
	}

	old, at := shortContent(polished)
	now, _ := shortContent(final)
	if len(old) != len(now) {
		return "", false
	}
	i := 0
	for i < len(old) && old[i] == now[i] {
		i++
	}
	if i < 4 || i == len(old) || len(old)-i > 3 {
		return "", false
	}
	end := len(old)
	if old[end-1] == now[end-1] {
		end--
	}
	if end-i > 2 || old[end-1] == now[end-1] {
		return "", false
	}
	polishedRunes := []rune(polished)
	near := polishedRunes[at[i-1]+1 : at[end-1]+1]
	if end < len(old) {
		near = polishedRunes[at[i-1]+1 : at[end]]
	}
	if strings.ContainsAny(string(near), ",，。.!！?？、") {
		return "", false
	}
	anchor := string(old[i-4 : i])
	for _, body := range [][]rune{old, now} {
		s := string(body)
		if strings.Index(s, anchor) != strings.LastIndex(s, anchor) {
			return "", false
		}
		for _, r := range body[i:end] {
			if !unicode.Is(unicode.Han, r) || strings.ContainsRune("零〇一二两三四五六七八九十百千万亿点半第壹贰叁肆伍陆柒捌玖拾佰仟吗么呢嘛吧改错对", r) {
				return "", false
			}
		}
	}
	patched := []rune(polished)
	for k := i; k < end; k++ {
		patched[at[k]] = now[k]
	}
	result := string(patched)
	if !ValidateCandidate(final, result).Accepted {
		return "", false
	}
	return result, true
}

// Use the guard's definition of editable gaps. Indices refer to the original
// rune sequence so no spacing or punctuation is reconstructed from bytes.
func shortContent(s string) ([]rune, []int) {
	all := []rune(s)
	var content []rune
	var indices []int
	for j := 0; j < len(all); {
		j += len(formatting(all[j:]))
		if j == len(all) {
			break
		}
		content = append(content, all[j])
		indices = append(indices, j)
		j++
	}
	return content, indices
}
