// [INPUT] One completed local segment and the exact dictionary used to decode it.
// [OUTPUT] An optional suffix check. The second decode can only shorten the first.
// [POS] Inside the worker lease, before piece confirmation and text cleanup.
package localasr

import (
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"mimac.local/mimac/internal/platform/hanfold"
)

const echoStops = ".。!?！？…\n"
const echoMarks = echoStops + ",、;；，/"

type echoWord struct {
	key      string
	start    int // rune index in the original, unnormalized result
	sentence bool
	attached bool // at least two adjacent hints in prompt order, after a space
}

type echoReview struct {
	original string
	words    []echoWord
}

// Preserve one rune per source position. Only the comparison keys are folded.
func echoFold(s string) string {
	if strings.IndexFunc(s, func(r rune) bool { return unicode.Is(unicode.Han, r) }) >= 0 {
		s = hanfold.Simplified(s)
	}
	return strings.Map(func(r rune) rune {
		if r >= 0xff01 && r <= 0xff5e {
			r -= 0xfee0
		}
		return unicode.ToLower(r)
	}, s)
}

func echoKey(s string) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsSpace(r) {
			return -1
		}
		return r
	}, s)
}

func echoSep(r rune) bool { return unicode.IsSpace(r) || strings.ContainsRune(echoMarks, r) }

// Work backwards from the last non-punctuation rune. A candidate must be
// composed of complete entries. Inside a sentence require a consecutive list.
// Dots within a name belong to the longest match, never a free-standing suffix.
func dictionaryTail(text, prompt string) *echoReview {
	if text == "" || prompt == "" {
		return nil
	}
	keys := strings.Split(echoFold(prompt), "\n")
	for i, k := range keys {
		keys[i] = echoKey(k)
	}
	rs := []rune(echoFold(text))
	var words []echoWord
	end := len(rs)
	nextRank := -1
	ordered := true
	for end > 0 {
		for end > 0 && echoSep(rs[end-1]) {
			end--
		}
		if end == 0 {
			break
		}
		best, rank, width := end, -1, 0
		for i, key := range keys {
			if key == "" {
				continue
			}
			j := end
			size := 0
			for k := len(key); k > 0; {
				r, n := utf8.DecodeLastRuneInString(key[:k])
				k -= n
				for j > 0 && unicode.IsSpace(rs[j-1]) {
					j--
				}
				if j == 0 || rs[j-1] != r {
					size = 0
					break
				}
				j--
				size++
			}
			if size > width && (j == 0 || echoSep(rs[j-1])) {
				best, rank, width = j, i, size
			}
		}
		if rank < 0 {
			break
		}
		before := best
		for before > 0 && unicode.IsSpace(rs[before-1]) && rs[before-1] != '\n' {
			before--
		}
		boundary := before == 0 || strings.ContainsRune(echoStops, rs[before-1])
		if boundary && before >= 2 && rs[before-1] == '.' && before == best && !echoSep(rs[before-2]) &&
			rs[before-2] < 128 && rs[best] < 128 {
			boundary = false
		}
		attached := false
		if len(words) > 0 {
			gap := rs[end:words[len(words)-1].start]
			ordered = ordered && rank+1 == nextRank && len(gap) > 0 && strings.TrimSpace(string(gap)) == ""
			attached = ordered && before > 0 && before < best && !echoSep(rs[before-1])
		}
		nextRank = rank
		words = append(words, echoWord{keys[rank], best, boundary, attached})
		if len(words) > MaxContextTerms {
			return nil
		}
		end = best
	}
	for len(words) > 0 && !words[len(words)-1].sentence && !words[len(words)-1].attached {
		words = words[:len(words)-1]
	}
	if len(words) == 0 {
		return nil
	}
	slices.Reverse(words)
	return &echoReview{original: text, words: words}
}

// Count CJK syllables and contiguous alphabetic/numeric words. Hesitation
// noises in the plain pass do not confirm an otherwise empty recording.
func speechUnits(s string) int {
	n := 0
	start := -1
	flush := func(end int) {
		if start < 0 {
			return
		}
		switch s[start:end] {
		case "uh", "um", "hmm", "mm", "ah", "er", "eh":
		default:
			n++
		}
		start = -1
	}
	for i, r := range s {
		if r < 0x2e80 && (unicode.IsLetter(r) || unicode.IsDigit(r)) {
			if start < 0 {
				start = i
			}
			continue
		}
		flush(i)
		if (unicode.IsLetter(r) || unicode.IsDigit(r)) && !strings.ContainsRune("嗯呃啊额唔哦噢呣", r) {
			n++
		}
	}
	flush(len(s))
	return n
}

func echoContent(s string) string {
	return strings.Map(func(r rune) rune {
		if echoSep(r) {
			return -1
		}
		return r
	}, s)
}

func (p *echoReview) resolve(plain string) string {
	// A word heard more often than in the body corroborates its sentence.
	// Keep through the last such sentence, then judge the remaining suffix
	// once, without another trip through the recognizer.
	raw := []rune(p.original)
	folded := []rune(echoFold(p.original))
	clean := echoFold(plain)
	// A list can be appended without a full stop. Unlike a standalone
	// sentence, only remove it when the entire remaining content agrees.
	var content string
	for _, word := range p.words {
		if !word.attached {
			continue
		}
		if content == "" {
			content = echoContent(clean)
			if content == "" {
				break
			}
		}
		prefix := string(folded[:word.start])
		if echoContent(prefix) == content {
			kept := strings.TrimSpace(string(raw[:word.start]))
			if strings.ContainsRune(echoStops, folded[len(folded)-1]) {
				kept += string(raw[len(raw)-1])
			}
			return kept
		}
	}
	if !p.words[0].sentence {
		return p.original
	}
	body := echoKey(string(folded[:p.words[0].start]))
	heard := echoKey(clean)
	remaining := map[string]int{}
	keep := 0
	for i, w := range p.words {
		n, ok := remaining[w.key]
		if !ok {
			n = strings.Count(heard, w.key) - strings.Count(body, w.key)
		}
		remaining[w.key] = n - 1
		if n > 0 {
			keep = i + 1
		}
	}
	for keep < len(p.words) && !p.words[keep].sentence {
		keep++
	}
	if keep == len(p.words) {
		return p.original
	}
	tail := p.words[keep:]
	pos := tail[0].start
	// Similar-length unprompted speech may be a phonetic spelling of a
	// genuine name. Require missing speech evidence even for an ordered list.
	units := speechUnits(string(folded[pos:]))
	extra := speechUnits(clean) - speechUnits(string(folded[:pos]))
	if units == 0 || 2*extra >= units {
		return p.original
	}
	return strings.TrimSpace(string(raw[:pos]))
}

// finalReview borrows the active request. Nothing survives a segment.
type finalReview struct {
	prompt  string
	pcm     []byte
	timing  *WorkerTiming
	decided bool
	tail    *echoReview
}

// MLX pauses with its encoder output only when the detector actually
// admitted the prompt. No second encoder pass or PCM transfer.
func (r *finalReview) decide(w *modelWorker, id, text string) error {
	r.decided = true
	r.tail = dictionaryTail(text, r.prompt)
	return json.NewEncoder(w.input).Encode(map[string]any{"type": "review", "id": id, "plain": r.tail != nil})
}

func (r *finalReview) checked(tail *echoReview, plain string) string {
	result := tail.resolve(plain)
	if r.timing != nil {
		r.timing.Reviews++
		if result != tail.original {
			r.timing.Trimmed++
		}
	}
	return result
}

func (r *finalReview) finish(w *modelWorker, id string, reply workerResponse) (string, error) {
	if w.backend == mlxBackend {
		// Missing candidate means the detector withheld the dictionary.
		if r.tail == nil {
			return reply.Text, nil
		}
		if reply.Text != r.tail.original {
			return "", errors.New("local ASR: review candidate changed")
		}
		if reply.Plain == nil {
			return reply.Text, nil
		}
		return r.checked(r.tail, *reply.Plain), nil
	}
	tail := dictionaryTail(reply.Text, r.prompt)
	if tail == nil {
		return reply.Text, nil
	}
	// The bundled provider has no decoder-only operation. Use a distinct
	// ID with no prompt, parent, draft or review, under the same lease.
	// A broken wire must go through the existing retirement path.
	plain, _, err := w.transcribe(id+"-plain", r.pcm, RequestOptions{})
	if errors.Is(err, errWorkerInference) {
		// A matching error is terminal for this optional operation. Unlike a
		// cancellation or a broken wire, it leaves the primary result valid.
		return reply.Text, nil
	}
	if err != nil {
		return "", err
	}
	return r.checked(tail, plain), nil
}
