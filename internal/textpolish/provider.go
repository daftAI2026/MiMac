// [INPUT]: 固定 HTTPS 端点协议、模型、授权后的文本请求和完整响应。
// [OUTPUT]: 端点专属窄载荷与可安全进入现有语义门的纯文本候选。
// [POS]: 预设云端语言模型适配器；不改变外部 Config/API。
// [PROTOCOL]: 变更时更新此头部，然后检查 CLAUDE.md

package textpolish

import (
	"encoding/json/jsontext"
	"encoding/json/v2"
	"strings"
)

type endpointProtocol uint8

const (
	protocolChat endpointProtocol = iota
	protocolResponses
	protocolAnthropic
	protocolGeminiChat
	protocolDeepSeekChat
	protocolOpenRouterChat
)

const (
	openAIResponsesEndpoint   = "https://api.openai.com/v1/responses"
	anthropicMessagesEndpoint = "https://api.anthropic.com/v1/messages"
	geminiChatEndpoint        = "https://generativelanguage.googleapis.com/v1beta/openai/chat/completions"
	deepSeekChatEndpoint      = "https://api.deepseek.com/chat/completions"
	openRouterChatEndpoint    = "https://openrouter.ai/api/v1/chat/completions"
)

func protocolForEndpoint(endpoint string) endpointProtocol {
	switch endpoint {
	case openAIResponsesEndpoint:
		return protocolResponses
	case anthropicMessagesEndpoint:
		return protocolAnthropic
	case geminiChatEndpoint:
		return protocolGeminiChat
	case deepSeekChatEndpoint:
		return protocolDeepSeekChat
	case openRouterChatEndpoint:
		return protocolOpenRouterChat
	default:
		return protocolChat
	}
}

func knownProviderEndpoint(endpoint string) bool {
	return protocolForEndpoint(endpoint) != protocolChat
}

func providerRequestBody(protocol endpointProtocol, req Request, model string, stream bool, history []chatMessage, limit int, compactLocal bool) ([]byte, error) {
	switch protocol {
	case protocolResponses, protocolAnthropic:
		prompt, messages, err := conversationInputs(req, history, compactLocal)
		if err != nil {
			return nil, err
		}
		if protocol == protocolResponses {
			body, err := json.Marshal(map[string]any{
				"model": model, "instructions": prompt, "input": messages[1:],
				"max_output_tokens": 1536, "stream": false, "store": false,
			})
			if err != nil || len(body) > limit {
				return nil, errInput
			}
			return body, nil
		}
		body, err := json.Marshal(map[string]any{
			"model": model, "system": prompt, "messages": messages[1:],
			"max_tokens": 1536, "stream": false,
		})
		if err != nil || len(body) > limit {
			return nil, errInput
		}
		return body, nil
	case protocolGeminiChat, protocolOpenRouterChat:
		return conversationBodyWithThinking(req, model, stream, history, limit, compactLocal, false)
	default:
		return conversationBodyWithPrompt(req, model, stream, history, limit, compactLocal)
	}
}

func parseProviderCompletion(data []byte, model string, protocol endpointProtocol, stream bool) (string, string, error) {
	switch protocol {
	case protocolResponses:
		return parseResponses(data, model)
	case protocolAnthropic:
		return parseAnthropic(data, model)
	default:
		return parseCompletion(data, model, stream)
	}
}

type responseOutput struct {
	Type    string `json:"type"`
	ID      string `json:"id"`
	Status  string `json:"status"`
	Role    string `json:"role"`
	Content []struct {
		Type        string           `json:"type"`
		Text        string           `json:"text"`
		Annotations []jsontext.Value `json:"annotations"`
	} `json:"content"`
}

type responsesReply struct {
	ID     string           `json:"id"`
	Object string           `json:"object"`
	Status string           `json:"status"`
	Model  string           `json:"model"`
	Output []responseOutput `json:"output"`
	// These are documented response envelope fields that do not affect the
	// accepted text. Keep them typed as opaque JSON and validate the output.
	CreatedAt          jsontext.Value `json:"created_at"`
	Error              jsontext.Value `json:"error"`
	IncompleteDetails  jsontext.Value `json:"incomplete_details"`
	Instructions       jsontext.Value `json:"instructions"`
	MaxOutputTokens    jsontext.Value `json:"max_output_tokens"`
	MaxToolCalls       jsontext.Value `json:"max_tool_calls"`
	Metadata           jsontext.Value `json:"metadata"`
	ParallelToolCalls  jsontext.Value `json:"parallel_tool_calls"`
	PreviousResponseID jsontext.Value `json:"previous_response_id"`
	Reasoning          jsontext.Value `json:"reasoning"`
	Store              jsontext.Value `json:"store"`
	Temperature        jsontext.Value `json:"temperature"`
	Text               jsontext.Value `json:"text"`
	ToolChoice         jsontext.Value `json:"tool_choice"`
	Tools              jsontext.Value `json:"tools"`
	TopP               jsontext.Value `json:"top_p"`
	Truncation         jsontext.Value `json:"truncation"`
	Usage              jsontext.Value `json:"usage"`
	User               jsontext.Value `json:"user"`
	ServiceTier        jsontext.Value `json:"service_tier"`
	AccessPrograms     jsontext.Value `json:"access_programs"`
}

func parseResponses(data []byte, model string) (string, string, error) {
	var reply responsesReply
	if json.Unmarshal(data, &reply, json.RejectUnknownMembers(true)) != nil || reply.ID == "" || reply.Object != "response" || !responseModelMatches(model, reply.Model) {
		return "", "", errResponse
	}
	if reply.Status != "completed" {
		if reply.Status == "incomplete" || reply.Status == "failed" || reply.Status == "cancelled" || reply.Status == "queued" || reply.Status == "in_progress" {
			return "", reply.Status, errIncomplete
		}
		return "", "", errResponse
	}
	if len(reply.Output) != 1 {
		return "", "", errResponse
	}
	item := reply.Output[0]
	if item.Type != "message" || item.Role != "assistant" || item.Status != "completed" || len(item.Content) == 0 {
		return "", "", errResponse
	}
	var text strings.Builder
	for _, content := range item.Content {
		if content.Type != "output_text" || content.Text == "" || len(content.Annotations) != 0 {
			return "", "", errResponse
		}
		text.WriteString(content.Text)
	}
	if strings.TrimSpace(text.String()) == "" {
		return "", "", errIncomplete
	}
	return text.String(), "stop", nil
}

func responseModelMatches(configured, returned string) bool {
	if configured == returned {
		return true
	}
	// OpenAI documents the dated GPT-5.4 mini snapshot behind this alias.
	// Keep the allowance exact; other aliases and dates remain strict.
	return configured == "gpt-5.4-mini" && returned == "gpt-5.4-mini-2026-03-17"
}

type anthropicContentBlock struct {
	Type string `json:"type"`
	Text string `json:"text"`
}

type anthropicReply struct {
	ID         string                  `json:"id"`
	Type       string                  `json:"type"`
	Role       string                  `json:"role"`
	Content    []anthropicContentBlock `json:"content"`
	Model      string                  `json:"model"`
	StopReason string                  `json:"stop_reason"`
	StopSeq    jsontext.Value          `json:"stop_sequence"`
	Usage      jsontext.Value          `json:"usage"`
}

func parseAnthropic(data []byte, model string) (string, string, error) {
	var reply anthropicReply
	if json.Unmarshal(data, &reply, json.RejectUnknownMembers(true)) != nil || reply.ID == "" || reply.Type != "message" || reply.Role != "assistant" || reply.Model != model {
		return "", "", errResponse
	}
	if reply.StopReason != "end_turn" {
		if reply.StopReason == "" {
			return "", "", errResponse
		}
		return "", reply.StopReason, errIncomplete
	}
	if len(reply.Content) == 0 {
		return "", "", errIncomplete
	}
	var text strings.Builder
	for _, block := range reply.Content {
		if block.Type != "text" || block.Text == "" {
			return "", "", errResponse
		}
		text.WriteString(block.Text)
	}
	if strings.TrimSpace(text.String()) == "" {
		return "", "", errIncomplete
	}
	return text.String(), "stop", nil
}
