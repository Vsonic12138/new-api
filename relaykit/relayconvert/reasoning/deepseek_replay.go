package reasoning

import (
	"encoding/json"
	"fmt"
	"strings"

	"github.com/MoeForge/moego/ojson"
	"github.com/QuantumNous/new-api/relaykit/relayconvert/kitutil"
)

// NormalizeDeepSeekReplay fills protocol placeholders in a thinking tool history.
// Callers opt in by channel; real reasoning and unrelated JSON are preserved.
func NormalizeDeepSeekReplay(body []byte, claudeMessages bool) ([]byte, error) {
	if !ojson.ValidBytes(body) {
		return nil, fmt.Errorf("invalid JSON in DeepSeek compatibility request")
	}
	root := ojson.ParseBytes(body)
	// The channel switch is an explicit opt-in, so any vendor naming that
	// carries the model family matches: deepseek-ai/DeepSeek-V3.2,
	// deepseek/deepseek-v3.2 and Pro/deepseek-ai/... included.
	if !strings.Contains(strings.ToLower(root.Get("model").String()), "deepseek") ||
		root.Get("thinking.type").String() == "disabled" || root.Get("reasoning.effort").String() == "none" ||
		root.Get("reasoning_effort").String() == "none" ||
		(root.Get("enable_thinking").Exists() && root.Get("enable_thinking").Type == ojson.False) {
		return body, nil
	}
	if input := root.Get("input"); input.IsArray() {
		normalized, err := NormalizeDeepSeekResponsesInput(json.RawMessage(input.Raw))
		if err != nil {
			return nil, err
		}
		if string(normalized) == input.Raw {
			return body, nil
		}
		return ojson.SetRawBytes(body, "input", normalized)
	}
	afterTool := false
	for i, message := range root.Get("messages").Array() {
		role := message.Get("role").String()
		if role != "assistant" {
			afterTool = role == "tool" || role == "function"
			if role == "user" {
				for _, block := range message.Get("content").Array() {
					afterTool = afterTool || block.Get("type").String() == "tool_result"
				}
			}
			continue
		}
		hasCall := len(message.Get("tool_calls").Array()) > 0 || message.Get("function_call").IsObject()
		claude, thinking := claudeMessages, false
		for _, block := range message.Get("content").Array() {
			kind := block.Get("type").String()
			claude = claude || kind == "tool_use" || kind == "thinking"
			hasCall = hasCall || kind == "tool_use"
			thinking = thinking || kind == "thinking" || kind == "redacted_thinking"
		}
		if !hasCall && !afterTool {
			continue
		}
		var err error
		if claude {
			if !thinking {
				parts := []json.RawMessage{json.RawMessage(`{"type":"thinking","thinking":" "}`)}
				content := message.Get("content")
				if content.Type == ojson.String {
					text, encodeErr := kitutil.Marshal(map[string]string{"type": "text", "text": content.String()})
					if encodeErr != nil {
						return nil, encodeErr
					}
					parts = append(parts, text)
				} else {
					for _, block := range content.Array() {
						parts = append(parts, json.RawMessage(block.Raw))
					}
				}
				encoded, encodeErr := kitutil.Marshal(parts)
				if encodeErr != nil {
					return nil, encodeErr
				}
				body, err = ojson.SetRawBytes(body, fmt.Sprintf("messages.%d.content", i), encoded)
			}
		} else if value := message.Get("reasoning_content"); value.Type == ojson.Null || (value.Type == ojson.String && value.String() == "") {
			body, err = ojson.SetBytes(body, fmt.Sprintf("messages.%d.reasoning_content", i), " ")
		}
		if err != nil {
			return nil, err
		}
		afterTool = false
	}
	return body, nil
}

func NormalizeDeepSeekResponsesInput(input json.RawMessage) (json.RawMessage, error) {
	root := ojson.ParseBytes(input)
	if !root.IsArray() {
		return input, nil
	}
	// Keep raw slices into one string instead of copying every history item.
	// The path parser is permissive; retain strict JSON validation before raw splicing.
	if !ojson.ValidBytes(input) {
		var invalid []json.RawMessage
		return nil, kitutil.Unmarshal(input, &invalid)
	}
	values := root.Array()
	items := make([]string, len(values))
	for i, value := range values {
		items[i] = value.Raw
	}
	placeholder := `{"type":"reasoning","summary":[],"content":[{"type":"reasoning_text","text":" "}]}`
	out := make([]string, 0, len(items))
	changed, afterTool := false, false
	for i := 0; i < len(items); {
		start, firstReasoning := i, -1
		hasCall, hasMessage := false, false
		for i < len(items) {
			item := ojson.Parse(items[i])
			kind, role := item.Get("type").String(), item.Get("role").String()
			if kind == "function_call" || kind == "custom_tool_call" {
				hasCall = true
			} else if (kind == "message" || kind == "") && role == "assistant" {
				hasMessage = true
			} else if kind == "reasoning" {
				if firstReasoning < 0 {
					firstReasoning = i
				}
				content := item.Get("content")
				// Leave invalid non-array content to normal upstream validation.
				if content.IsArray() || content.Type == ojson.Null {
					parts := content.Array()
					hasText := false
					for j, part := range parts {
						if part.Get("type").String() != "reasoning_text" {
							continue
						}
						hasText = true
						text := part.Get("text")
						if text.Type != ojson.Null && (text.Type != ojson.String || text.String() != "") {
							continue
						}
						updated, err := ojson.Set(items[i], fmt.Sprintf("content.%d.text", j), " ")
						if err != nil {
							return nil, err
						}
						items[i], changed = updated, true
					}
					if !hasText {
						rawParts := make([]json.RawMessage, 0, len(parts)+1)
						for _, part := range parts {
							rawParts = append(rawParts, json.RawMessage(part.Raw))
						}
						rawParts = append(rawParts, json.RawMessage(`{"type":"reasoning_text","text":" "}`))
						encoded, err := kitutil.Marshal(rawParts)
						if err != nil {
							return nil, err
						}
						updated, err := ojson.SetRaw(items[i], "content", string(encoded))
						if err != nil {
							return nil, err
						}
						items[i], changed = updated, true
					}
				}
			} else {
				break
			}
			i++
		}
		if start == i {
			kind := ojson.Get(items[i], "type").String()
			afterTool = kind == "function_call_output" || kind == "custom_tool_call_output"
			out = append(out, items[i])
			i++
			continue
		}
		if hasCall || (afterTool && hasMessage) {
			if firstReasoning < 0 {
				out = append(out, placeholder)
				changed = true
			} else {
				out = append(out, items[firstReasoning])
				changed = changed || firstReasoning != start
			}
			for j := start; j < i; j++ {
				if j != firstReasoning {
					out = append(out, items[j])
				}
			}
		} else {
			out = append(out, items[start:i]...)
		}
		afterTool = false
	}
	if !changed {
		return input, nil
	}
	// All elements are validated raw JSON or generated by the JSON codec.
	// Splice them without decoding large tool outputs or changing number precision.
	size := 2
	for _, item := range out {
		size += len(item) + 1
	}
	result := make([]byte, 0, size)
	result = append(result, '[')
	for i, item := range out {
		if i > 0 {
			result = append(result, ',')
		}
		result = append(result, item...)
	}
	result = append(result, ']')
	return result, nil
}
