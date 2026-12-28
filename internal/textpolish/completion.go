// [INPUT]: 有界 JSON 响应或显式启用的完整 SSE 字节流。
// [OUTPUT]: 唯一完整正文和白名单结束原因，异常不返回部分正文。
// [POS]: 两种响应共用的严格协议检查与私有累加器。
// [PROTOCOL]: 变更时更新此头部，然后检查 CLAUDE.md

package textpolish

import (
	"bytes"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"strings"
	"unicode/utf8"
)

// Allow only text and known metadata. In particular no tool/function calls,
// error envelopes or extra choices can be silently ignored.
type completion struct {
	ID      string `json:"id"`
	Model   string `json:"model"`
	Choices []struct {
		Index        *int           `json:"index"`
		Message      *message       `json:"message"`
		Delta        *message       `json:"delta"`
		Finish       *string        `json:"finish_reason"`
		NativeFinish jsontext.Value `json:"native_finish_reason"`
		Error        jsontext.Value `json:"error"`
		Logprobs     jsontext.Value `json:"logprobs"`
	} `json:"choices"`
	Object      string         `json:"object"`
	Created     int64          `json:"created"`
	Provider    string         `json:"provider"`
	Usage       jsontext.Value `json:"usage"`
	ServiceTier string         `json:"service_tier"`
	Fingerprint jsontext.Value `json:"system_fingerprint"`
}

type message struct {
	Role        string           `json:"role"`
	Content     *string          `json:"content"`
	Reasoning   string           `json:"reasoning_content"`
	Refusal     *string          `json:"refusal"`
	Annotations []jsontext.Value `json:"annotations"`
}

type accumulator struct {
	id     string
	text   strings.Builder
	finish string
}

func (a *accumulator) add(data []byte, model string, stream bool) error {
	var frame completion
	// v2 rejects duplicate names, invalid UTF-8 and trailing JSON.
	if a.finish != "" || json.Unmarshal(data, &frame, json.RejectUnknownMembers(true)) != nil ||
		frame.Model != model || len(frame.Choices) != 1 {
		return errResponse
	}
	ch := frame.Choices[0]
	if ch.Index == nil || *ch.Index != 0 {
		return errResponse
	}
	if len(ch.Error) != 0 {
		return errResponse
	}
	msg := ch.Message
	if stream {
		if ch.Message != nil || strings.TrimSpace(frame.ID) == "" || (a.id != "" && a.id != frame.ID) {
			return errResponse
		}
		msg = ch.Delta
	} else if ch.Delta != nil {
		return errResponse
	}
	// The first frame must establish the assistant role. Later deltas may omit it.
	if msg == nil || ((a.id == "" || msg.Role != "") && msg.Role != "assistant") {
		return errResponse
	}
	a.id = frame.ID
	if ch.Finish != nil {
		switch *ch.Finish {
		case "stop":
			a.finish = "stop"
		case "length":
			a.finish = "length"
			return errIncomplete
		default:
			return errIncomplete
		}
	}
	if msg.Reasoning != "" || msg.Refusal != nil || len(msg.Annotations) != 0 {
		return errResponse
	}
	if msg.Content != nil {
		a.text.WriteString(*msg.Content)
	} else if msg.Role == "" && a.finish == "" {
		return errResponse
	}
	return nil
}

func parseCompletion(data []byte, model string, stream bool) (string, string, error) {
	var a accumulator
	var err error
	if stream {
		err = a.readEvents(data, model)
	} else {
		err = a.add(data, model, false)
	}
	if err != nil {
		return "", a.finish, err
	}
	text := a.text.String()
	if a.finish != "stop" || strings.TrimSpace(text) == "" {
		return "", a.finish, errIncomplete
	}
	return text, a.finish, nil
}

// Each event must be explicitly terminated by a blank line. Join data lines
// within an event, never across events. Require EOF after the final marker.
func (a *accumulator) readEvents(data []byte, model string) error {
	if !utf8.Valid(data) {
		return errResponse
	}
	data = bytes.ReplaceAll(data, []byte("\r\n"), []byte("\n"))
	if bytes.ContainsRune(data, '\r') {
		return errResponse
	}
	var event []byte
	for len(data) > 0 {
		line, rest, ok := bytes.Cut(data, []byte("\n"))
		if !ok {
			return errIncomplete
		}
		data = rest
		if len(line) == 0 {
			if len(event) == 0 {
				continue
			}
			if string(event) == "[DONE]" {
				if a.finish != "stop" || len(bytes.Trim(data, "\n")) != 0 {
					return errIncomplete
				}
				return nil
			}
			if err := a.add(event, model, true); err != nil {
				return err
			}
			event = nil
			continue
		}
		if line[0] == ':' {
			continue
		}
		value, ok := bytes.CutPrefix(line, []byte("data:"))
		if !ok {
			return errResponse
		}
		if len(event) > 0 {
			event = append(event, '\n')
		}
		event = append(event, bytes.TrimPrefix(value, []byte(" "))...)
	}
	return errIncomplete
}
