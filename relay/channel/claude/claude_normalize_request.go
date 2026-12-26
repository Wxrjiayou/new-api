package claude

import (
	"fmt"
	"net/http"
	"strings"

	"github.com/tidwall/gjson"

	"github.com/QuantumNous/new-api/relaykit/dto"
	"github.com/QuantumNous/new-api/relaykit/types"
)

// web_fetch stays rejected: AWS docs list neither web tool on Bedrock and
// LYQ (verified real Bedrock via signature platform bits) returns 400 for
// both. XDM accepting them was a conversion-layer artifact, not Bedrock
// behavior (1118 cross-check).
var unsupportedServerTools = map[string]bool{
	"web_search_20250305":     true,
	"web_search_20260318":     true,
	"web_fetch_20250910":      true,
	"web_fetch_20260209":      true,
	"code_execution_20250522": true,
	"code_execution_20250825": true,
	"code_execution_20260120": true,
}

// rejectInvalidThinkingBudget mimics Bedrock validation: enabled thinking
// requires budget_tokens strictly below max_tokens. MAX upstream accepts the
// illegal relation, so the gateway enforces it in Bedrock format.
func rejectInvalidThinkingBudget(request *dto.ClaudeRequest) *types.NewAPIError {
	if request.Thinking == nil || request.Thinking.Type != "enabled" ||
		request.Thinking.BudgetTokens == nil || request.MaxTokens == nil {
		return nil
	}
	if *request.Thinking.BudgetTokens >= int(*request.MaxTokens) {
		return types.WithClaudeError(types.ClaudeError{
			Type:    "invalid_request_error",
			Message: "thinking: budget_tokens must be less than max_tokens",
		}, http.StatusBadRequest)
	}
	return nil
}

// Validate Messages fields before defaults and channel filters can drop or
// change them. Explicit zeroes in sampling parameters count as supplied.
// https://docs.aws.amazon.com/bedrock/latest/userguide/model-parameters-anthropic-claude-messages-request-response.html
func rejectBedrockIncompatibleParams(request *dto.ClaudeRequest, rawBody []byte) *types.NewAPIError {
	if len(request.Messages) > 2000 {
		return bedrockParamRejected("messages: List should have at most 2000 items")
	}
	for i, message := range request.Messages {
		if message.Role != "user" && message.Role != "assistant" {
			return bedrockParamRejected(fmt.Sprintf("messages.%d.role: Input should be 'user' or 'assistant'", i))
		}
		if message.Content == nil {
			return bedrockParamRejected(fmt.Sprintf("messages.%d.content: Field required", i))
		}
	}
	if t := request.Temperature; t != nil && (*t < 0 || *t > 1) {
		return bedrockParamRejected("temperature: range: 0..1")
	}
	if p := request.TopP; p != nil && (*p < 0 || *p > 1) {
		return bedrockParamRejected("top_p: range: 0..1")
	}
	if k := request.TopK; k != nil && (*k < 0 || *k > 500) {
		return bedrockParamRejected("top_k: range: 0..500")
	}
	// The conflict takes precedence over the per-model sampling restrictions.
	model := strings.ToLower(request.Model)
	samplingDeprecated := false
	switch model {
	case "claude-haiku-5-5", "claude-opus-4-7", "claude-opus-4-8", "claude-opus-5", "claude-opus-5-5", "claude-opus-5-6", "claude-sonnet-5", "claude-sonnet-5-5", "claude-sonnet-5-6":
		samplingDeprecated = true
	}
	if request.Temperature != nil && request.TopP != nil && (samplingDeprecated || strings.HasPrefix(model, "claude-sonnet-4-5") || model == "claude-sonnet-4-6" || strings.HasPrefix(model, "claude-haiku-4-5") || strings.HasPrefix(model, "claude-opus-4-5") || model == "claude-opus-4-6") {
		return bedrockParamRejected("`temperature` and `top_p` cannot both be specified for this model. Please use only one.")
	}
	if samplingDeprecated {
		switch {
		case request.Temperature != nil && *request.Temperature != 1:
			return bedrockParamRejected("`temperature` is deprecated for this model.")
		case request.TopP != nil:
			return bedrockParamRejected("`top_p` is deprecated for this model.")
		case request.TopK != nil:
			return bedrockParamRejected("`top_k` is deprecated for this model.")
		}
	}
	switch model {
	case "claude-opus-5-5", "claude-sonnet-5-5", "claude-opus-5-6", "claude-sonnet-5-6":
		if choice := gjson.GetBytes(rawBody, "tool_choice.type").String(); choice == "tool" || choice == "any" {
			return bedrockParamRejected(`tool_choice: type "tool" and "any" are not supported for this model.`)
		}
	}
	if len(request.ChatTemplateKwargs) > 0 {
		return bedrockParamRejected("chat_template_kwargs: Extra inputs are not permitted")
	}
	if request.MaxTokensToSample != nil {
		return bedrockParamRejected("max_tokens_to_sample: Extra inputs are not permitted")
	}
	if request.InferenceGeo != "" {
		return bedrockParamRejected("inference_geo: Extra inputs are not permitted")
	}
	if len(request.Speed) > 0 {
		return bedrockParamRejected("speed: Extra inputs are not permitted")
	}
	if request.ServiceTier == "priority" {
		return bedrockParamRejected("The provided service tier is not supported for this model.")
	}
	if gjson.GetBytes(rawBody, "fallbacks").Exists() {
		return bedrockParamRejected("fallbacks: Extra inputs are not permitted")
	}
	if request.MaxTokens != nil && *request.MaxTokens == 0 &&
		request.Stream != nil && *request.Stream {
		return bedrockParamRejected("stream cannot be true when max_tokens is 0")
	}
	return nil
}

func bedrockParamRejected(msg string) *types.NewAPIError {
	return types.WithClaudeError(types.ClaudeError{
		Type:    "invalid_request_error",
		Message: msg,
	}, http.StatusBadRequest)
}

// rejectUnsupportedServerTools checks the request tools for server-side tool
// types that Bedrock does not support. If any are found, it returns a 400
// error mimicking the Bedrock rejection message.
func rejectUnsupportedServerTools(request *dto.ClaudeRequest) *types.NewAPIError {
	tools := request.GetTools()
	if len(tools) == 0 {
		return nil
	}
	for _, tool := range tools {
		toolType := extractToolType(tool)
		if toolType != "" && unsupportedServerTools[toolType] {
			return types.WithClaudeError(types.ClaudeError{
				Type:    "invalid_request_error",
				Message: fmt.Sprintf("tool type '%s' is not supported for this model", toolType),
			}, http.StatusBadRequest)
		}
	}
	return nil
}

func extractToolType(tool any) string {
	switch t := tool.(type) {
	case *dto.ClaudeWebSearchTool:
		return t.Type
	case dto.ClaudeWebSearchTool:
		return t.Type
	case map[string]any:
		if typ, ok := t["type"].(string); ok {
			return typ
		}
	}
	return ""
}

var bedrockImageMediaTypes = map[string]bool{
	"image/jpeg": true,
	"image/png":  true,
	"image/gif":  true,
	"image/webp": true,
}

// rejectUnsupportedImageMediaTypes mimics Bedrock's image validation: MAX
// accepts media types (e.g. image/bmp) that Bedrock rejects with this message.
func rejectUnsupportedImageMediaTypes(request *dto.ClaudeRequest) *types.NewAPIError {
	for i := range request.Messages {
		blocks, ok := request.Messages[i].Content.([]any)
		if !ok {
			continue
		}
		for _, block := range blocks {
			m, ok := block.(map[string]any)
			if !ok || m["type"] != "image" {
				continue
			}
			source, ok := m["source"].(map[string]any)
			if !ok {
				continue
			}
			mediaType, _ := source["media_type"].(string)
			if !bedrockImageMediaTypes[mediaType] {
				return types.WithClaudeError(types.ClaudeError{
					Type:    "invalid_request_error",
					Message: "Image media_type must be JPEG, PNG, GIF, or WebP",
				}, http.StatusBadRequest)
			}
		}
	}
	return nil
}

func normalizeBedrockHistory(request *dto.ClaudeRequest) {
	for i := range request.Messages {
		blocks, ok := request.Messages[i].Content.([]any)
		if !ok {
			continue
		}
		for _, block := range blocks {
			m, ok := block.(map[string]any)
			if !ok {
				continue
			}
			if request.Messages[i].Role == "assistant" {
				kind, _ := m["type"].(string)
				for _, key := range bedrockBlockDefaults(kind) {
					value, exists := m[key]
					if exists && (value == nil || value == "" || value == float64(0)) {
						delete(m, key)
					}
				}
			}
			if tid, ok := m["tool_use_id"].(string); ok {
				m["tool_use_id"] = rewriteIDFromBedrock(tid, bedrockToolPrefix, "toolu_01")
			}
			if id, ok := m["id"].(string); ok {
				m["id"] = rewriteIDFromBedrock(id, bedrockToolPrefix, "toolu_01")
			}
		}
	}
}
