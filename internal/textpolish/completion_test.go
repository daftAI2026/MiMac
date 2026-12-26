// [INPUT]: 完整、截断、混流、工具调用和格式异常的模拟回包。
// [OUTPUT]: 整包及逐事件的唯一候选、结束和失败不泄漏断言。
// [POS]: 通过本机 HTTP 回放的响应协议回归。
// [PROTOCOL]: 变更时更新此头部，然后检查 CLAUDE.md

package textpolish

import (
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
)

const done = "data: [DONE]\n\n"

func event(index int, delta, finish string) string {
	return fmt.Sprintf(`data: {"id":"r","model":"fixed","choices":[{"index":%d,"delta":{%s},"finish_reason":%s}]}`+"\n\n", index, delta, finish)
}

func TestStream(t *testing.T) {
	first := event(0, `"role":"assistant","content":"你"`, "null")
	second := event(0, `"content":"好"`, "null")
	stop := event(0, "", `"stop"`)
	valid := first + second + stop + done
	for name, body := range map[string]string{
		"complete":        valid,
		"crlf":            strings.ReplaceAll(valid, "\n", "\r\n"),
		"multi_line":      strings.Replace(valid, `"choices":`, "\"choices\":\ndata: ", 1),
		"comment":         ": heartbeat\n\n" + valid,
		"content_on_stop": first + event(0, `"content":"好"`, `"stop"`) + done,
	} {
		t.Run(name, func(t *testing.T) {
			resp, err := runReply(t, "你好", body, true)
			if err != nil || resp.Candidate != "你好" || resp.FinishReason != "stop" || resp.Status != StatusAccepted {
				t.Fatal(resp, err)
			}
		})
	}
	for name, body := range map[string]string{
		"mixed_BAC":        event(1, `"role":"assistant","content":"B"`, "null") + event(0, `"content":"A"`, `"stop"`) + event(1, `"content":"C"`, `"length"`) + done,
		"nonzero_only":     event(1, `"role":"assistant","content":"你好"`, `"stop"`) + done,
		"late_nonzero":     first + event(1, `"content":"好"`, "null") + stop + done,
		"missing_index":    strings.Replace(valid, `"index":0,`, "", 1),
		"id_changed":       first + strings.Replace(second, `"id":"r"`, `"id":"x"`, 1) + stop + done,
		"model_changed":    first + second + strings.Replace(stop, "fixed", "other", 1) + done,
		"role_changed":     first + event(0, `"role":"user","content":"好"`, "null") + stop + done,
		"tool_delta":       first + event(0, `"tool_calls":[],"content":"好"`, "null") + stop + done,
		"reasoning_delta":  first + event(0, `"reasoning_content":"想","content":"好"`, "null") + stop + done,
		"no_done":          first + second + stop,
		"no_stop":          first + second + done,
		"two_stops":        first + second + stop + stop + done,
		"delta_after_stop": first + stop + second + done,
		"two_done":         valid + done,
		"unterminated":     strings.TrimSuffix(valid, "\n"),
		"bad_field":        first + "event: error\n" + second + stop + done,
		"malformed":        first + "data: {\n\n" + second + stop + done,
		"empty":            event(0, `"role":"assistant"`, "null") + stop + done,
		"split_think":      event(0, `"role":"assistant","content":"<thi"`, "null") + event(0, `"content":"nk>"`, `"stop"`) + done,
	} {
		t.Run(name, func(t *testing.T) {
			raw := "你好"
			if name == "mixed_BAC" {
				raw = "BAC"
			}
			if name == "split_think" {
				raw = "<think>"
			}
			resp, err := runReply(t, raw, body, true)
			wantRejected(t, resp, err)
			if name != "split_think" && resp.Status != StatusFailed {
				t.Fatal("invalid stream reached guard")
			}
		})
	}
}

func TestTruncation(t *testing.T) {
	for name, text := range map[string]string{"empty": "", "partial": "partial", "reasoning_only": ""} {
		t.Run(name, func(t *testing.T) {
			fields := `"role":"assistant","content":"` + text + `"`
			if name == "reasoning_only" {
				fields = `"role":"assistant","reasoning_content":"private"`
			}
			body := `{"model":"fixed","choices":[{"index":0,"message":{` + fields + `},"finish_reason":"length"}]}`
			for _, stream := range []bool{false, true} {
				if stream {
					body = event(0, fields, "null") + event(0, "", `"length"`) + done
				}
				resp, err := runReply(t, "partial", body, stream)
				wantRejected(t, resp, err)
				if resp.Status != StatusFailed || (resp.FinishReason != "length" && !(stream && name == "reasoning_only")) {
					t.Fatal(resp, err)
				}
			}
		})
	}
}

func TestInvalidResponse(t *testing.T) {
	good := reply("原文")
	replace := func(old, new string) string { return strings.Replace(good, old, new, 1) }
	for name, body := range map[string]string{
		"empty":             reply(""),
		"whitespace":        reply(" \t"),
		"reasoning_only":    replace("content", "reasoning_content"),
		"reasoning":         replace(`"content":`, `"reasoning_content":"private","content":`),
		"tools":             replace(`"content":`, `"tool_calls":[],"content":`),
		"function":          replace(`"content":`, `"function_call":{},"content":`),
		"refusal":           replace(`"content":`, `"refusal":"no","content":`),
		"filtered":          replace("stop", "content_filter"),
		"unknown_finish":    replace("stop", "sensitive diagnostic"),
		"no_finish":         replace(`,"finish_reason":"stop"`, ""),
		"wrong_model":       replace("fixed", "other"),
		"missing_index":     replace(`"index":0,`, ""),
		"null_index":        replace(`"index":0`, `"index":null`),
		"nonzero_index":     replace(`"index":0`, `"index":1`),
		"two_choices":       replace(`"choices":[`, `"choices":[{},`),
		"duplicate_key":     replace(`"index":0`, `"index":1,"index":0`),
		"escaped_duplicate": replace(`"index":0`, `"ind\u0065x":1,"index":0`),
		"role":              replace("assistant", "system"),
		"null_body":         replace(`"原文"`, "null"),
		"non_string":        replace(`"原文"`, "[]"),
		"invalid_utf8":      replace("原文", "\xff"),
		"trailing":          good + "{}",
		"oversize":          good + strings.Repeat(" ", maxResponseBytes),
	} {
		t.Run(name, func(t *testing.T) {
			resp, err := runReply(t, "原文", body, false)
			wantRejected(t, resp, err)
			if resp.Status != StatusFailed || strings.Contains(fmt.Sprint(resp, err), "sensitive diagnostic") {
				t.Fatal(resp, err)
			}
		})
	}
	for _, media := range []string{"text/event-stream", "text/plain", "application/json; charset=gbk"} {
		c, _ := fixture(t, false, func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", media)
			io.WriteString(w, good)
		})
		resp, err := c.Polish(t.Context(), authorized("原文"))
		wantRejected(t, resp, err)
	}
}
