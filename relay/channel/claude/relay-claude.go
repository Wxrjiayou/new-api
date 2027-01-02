package claude

import (
	"cmp"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	"github.com/QuantumNous/new-api/logger"
	relaycommon "github.com/QuantumNous/new-api/relay/common"
	"github.com/QuantumNous/new-api/relay/helper"
	"github.com/QuantumNous/new-api/relaykit/dto"
	"github.com/QuantumNous/new-api/relaykit/relayconvert"
	"github.com/QuantumNous/new-api/relaykit/types"
	"github.com/QuantumNous/new-api/service"
	"github.com/QuantumNous/new-api/setting/model_setting"

	"github.com/gin-gonic/gin"
	"github.com/tidwall/gjson"
)

func stopReasonClaude2OpenAI(reason string) string {
	return relayconvert.StopReasonClaudeToOpenAI(reason)
}

func maybeMarkClaudeRefusal(c *gin.Context, info *relaycommon.RelayInfo, stopReason string) {
	if c == nil {
		return
	}
	if strings.EqualFold(stopReason, "refusal") {
		info.PerformanceBusinessRejection = true
		common.SetContextKey(c, constant.ContextKeyAdminRejectReason, "claude_stop_reason=refusal")
	}
}

func StreamResponseClaude2OpenAI(claudeResponse *dto.ClaudeResponse) *dto.ChatCompletionsStreamResponse {
	return relayconvert.StreamResponseClaude2OpenAI(claudeResponse)
}

func ResponseClaude2OpenAI(claudeResponse *dto.ClaudeResponse) *dto.OpenAITextResponse {
	return relayconvert.ResponseClaude2OpenAI(claudeResponse)
}

type ClaudeResponseInfo = relayconvert.ClaudeResponseInfo

func cacheCreationTokensForOpenAIUsage(usage *dto.Usage) int {
	if usage == nil {
		return 0
	}
	openAIUsage := relayconvert.UsageFromClaudeUsage(usage)
	if openAIUsage == nil {
		return 0
	}
	return openAIUsage.PromptTokens - usage.PromptTokens - usage.PromptTokensDetails.CachedTokens
}

func buildOpenAIStyleUsageFromClaudeUsage(usage *dto.Usage) dto.Usage {
	mapped := relayconvert.UsageFromClaudeUsage(usage)
	if mapped == nil {
		return dto.Usage{}
	}
	return *mapped
}

func buildMessageDeltaPatchUsage(claudeResponse *dto.ClaudeResponse, claudeInfo *ClaudeResponseInfo) *dto.ClaudeUsage {
	return relayconvert.BuildMessageDeltaPatchUsage(claudeResponse, claudeInfo)
}

func shouldSkipClaudeMessageDeltaUsagePatch(info *relaycommon.RelayInfo) bool {
	if model_setting.GetGlobalSettings().PassThroughRequestEnabled {
		return true
	}
	if info == nil {
		return false
	}
	return info.ChannelSetting.PassThroughBodyEnabled
}

func patchClaudeMessageDeltaUsageData(data string, usage *dto.ClaudeUsage) string {
	return relayconvert.PatchClaudeMessageDeltaUsageData(data, usage)
}

func FormatClaudeResponseInfo(claudeResponse *dto.ClaudeResponse, oaiResponse *dto.ChatCompletionsStreamResponse, claudeInfo *ClaudeResponseInfo) bool {
	return relayconvert.FormatClaudeResponseInfo(claudeResponse, oaiResponse, claudeInfo)
}

// Embedded Claude errors can arrive inside a successful HTTP response. Map
// the error before normalizing it, just like a non-2xx upstream response.
func claudeResponseError(info *relaycommon.RelayInfo, detail types.ClaudeError) *types.NewAPIError {
	status := http.StatusInternalServerError
	if shouldBedrockFormat(info) {
		switch detail.Type {
		case "invalid_request_error", "request_too_large":
			status = http.StatusBadRequest
		case "rate_limit_error":
			status = http.StatusTooManyRequests
		case "overloaded_error":
			status = http.StatusServiceUnavailable
		case "timeout_error":
			status = http.StatusRequestTimeout
		case "permission_error":
			status = http.StatusForbidden
		case "not_found_error":
			status = http.StatusNotFound
		}
	}
	return types.WithClaudeError(detail, status)
}

func HandleStreamResponseData(c *gin.Context, info *relaycommon.RelayInfo, claudeInfo *ClaudeResponseInfo, data string) *types.NewAPIError {
	var claudeResponse dto.ClaudeResponse
	err := common.UnmarshalJsonStr(data, &claudeResponse)
	if err != nil {
		if shouldBedrockFormat(info) {
			return types.WithClaudeError(types.ClaudeError{Type: "api_error", Message: "Invalid model stream event"}, http.StatusFailedDependency)
		}
		common.SysLog(common.LogText("error unmarshalling stream response: %s", err.Error()))
		return types.NewError(err, types.ErrorCodeBadResponseBody)
	}
	if claudeError := claudeResponse.GetClaudeError(); claudeError != nil && claudeError.Type != "" {
		return claudeResponseError(info, *claudeError)
	}
	if claudeResponse.Type == "message_start" && claudeResponse.Message != nil {
		info.ObserveResponseModel(claudeResponse.Message.Model)
	}
	if claudeResponse.StopReason != "" {
		maybeMarkClaudeRefusal(c, info, claudeResponse.StopReason)
	}
	if claudeResponse.Delta != nil && claudeResponse.Delta.StopReason != nil {
		maybeMarkClaudeRefusal(c, info, *claudeResponse.Delta.StopReason)
	}
	if claudeResponse.Type == "message_stop" {
		info.StreamStatus.MarkCompleted()
	}
	if info.RelayFormat == types.RelayFormatClaude {
		if shouldBedrockFormat(info) && claudeResponse.Type == "ping" {
			// Real Bedrock SSE never emits ping events; forwarding the
			// upstream's keepalive pings is a first-party fingerprint
			// (1117/1118 dual-reference captures show ping=0).
			return nil
		}
		FormatClaudeResponseInfo(&claudeResponse, nil, claudeInfo)

		if claudeResponse.Type == "message_start" {
			if claudeResponse.Message != nil {
				info.UpstreamModelName = claudeResponse.Message.Model
			}
		} else if claudeResponse.Type == "message_delta" {
			if !shouldSkipClaudeMessageDeltaUsagePatch(info) {
				data = patchClaudeMessageDeltaUsageData(data, buildMessageDeltaPatchUsage(&claudeResponse, claudeInfo))
			}
		}
		if shouldNormalizeBody(info) {
			data = normalizeClaudeStreamEvent(data, claudeResponse.Type, info.ChannelSetting.AWSBClaudeSignature || info.ChannelSetting.OfficialClaudeSignature, shouldBedrockFormat(info))
		}
		data = stripClaudeStreamUpstreamReqID(data)
		if info.ChannelMeta != nil && info.ChannelSetting.OfficialClaudeMessageID && claudeResponse.Type == "message_start" {
			data = setStr(data, "message.id", generateClaudeMessageId(time.Now()))
		}
		if profile := signatureProfile(info); profile != sigProfileNone {
			data = issueClaudeStreamSignature(data, info.UpstreamModelName, time.Now(), profile, sigBindDigest(c))
		}
		if shouldBedrockFormat(info) {
			// Commit SSE headers only once we have a downstream event.
			helper.SetEventStreamHeaders(c)
			if !c.Writer.Written() {
				c.Writer.Header().Del("X-Accel-Buffering")
			}
			if claudeResponse.Type == "message_stop" {
				data = buildBedrockMessageStopFromInfo(claudeInfo)
			} else {
				data = bedrockOverlayStreamEvent(data, claudeResponse.Type, info.UpstreamModelName)
			}
		}
		countClaudeStreamBillableTools(info, &claudeResponse)
		helper.ClaudeChunkData(c, claudeResponse, data)
	} else if info.RelayFormat == types.RelayFormatOpenAI {
		state, err := claudeToChatStreamState(info)
		if err != nil {
			return types.NewError(err, types.ErrorCodeBadResponseBody)
		}
		response, err := state.ConvertChunk(&claudeResponse)
		if err != nil {
			return types.NewError(err, types.ErrorCodeBadResponseBody)
		}

		if !FormatClaudeResponseInfo(&claudeResponse, response, claudeInfo) {
			return nil
		}

		countClaudeStreamBillableTools(info, &claudeResponse)

		if response == nil {
			return nil
		}
		err = helper.ObjectData(c, response)
		if err != nil {
			logger.LogError(c, common.LogText("send_stream_response_failed: %s", err.Error()))
		}
	} else if info.RelayFormat == types.RelayFormatGemini {
		state, err := claudeToGeminiStreamState(info)
		if err != nil {
			return types.NewError(err, types.ErrorCodeBadResponseBody)
		}
		results, err := service.ConvertStreamResponseChunk(c, info, state, &claudeResponse)
		if err != nil {
			return types.NewError(err, types.ErrorCodeBadResponseBody)
		}
		if !FormatClaudeResponseInfo(&claudeResponse, nil, claudeInfo) {
			return nil
		}
		countClaudeStreamBillableTools(info, &claudeResponse)
		if sendErr := sendGeminiStreamResults(c, results); sendErr != nil {
			return sendErr
		}
	}
	return nil
}

func claudeToChatStreamState(info *relaycommon.RelayInfo) (*relayconvert.ClaudeToChatStreamState, error) {
	if info != nil && info.ClaudeToChatStreamState != nil {
		state, ok := info.ClaudeToChatStreamState.(*relayconvert.ClaudeToChatStreamState)
		if !ok || state == nil {
			return nil, fmt.Errorf("invalid Claude-to-Chat stream state %T", info.ClaudeToChatStreamState)
		}
		return state, nil
	}

	state := relayconvert.NewClaudeToChatStreamState()
	if info != nil {
		info.ClaudeToChatStreamState = state
	}
	return state, nil
}

func claudeToGeminiStreamState(info *relaycommon.RelayInfo) (*relayconvert.ResponseStreamState, error) {
	if info != nil && info.ChatToGeminiStreamState != nil {
		state, ok := info.ChatToGeminiStreamState.(*relayconvert.ResponseStreamState)
		if !ok || state == nil {
			return nil, fmt.Errorf("invalid Claude-to-Gemini stream state %T", info.ChatToGeminiStreamState)
		}
		return state, nil
	}

	state, err := relayconvert.NewResponseStreamState(types.RelayFormatClaude, types.RelayFormatGemini, relayconvert.ResponseStreamOptions{})
	if err != nil {
		return nil, err
	}
	if info != nil {
		info.ChatToGeminiStreamState = state
	}
	return state, nil
}

func sendGeminiStreamResults(c *gin.Context, results []relayconvert.ResponseResult) *types.NewAPIError {
	for _, result := range results {
		geminiResponse, ok := result.Value.(*dto.GeminiChatResponse)
		if !ok {
			return types.NewError(fmt.Errorf("expected Gemini stream response, got %T", result.Value), types.ErrorCodeBadResponseBody)
		}
		if geminiResponse == nil {
			continue
		}
		data, err := common.Marshal(geminiResponse)
		if err != nil {
			return types.NewError(err, types.ErrorCodeBadResponseBody)
		}
		c.Render(-1, common.CustomEvent{Data: "data: " + string(data)})
		_ = helper.FlushWriter(c)
	}
	return nil
}

func countClaudeStreamBillableTools(info *relaycommon.RelayInfo, claudeResponse *dto.ClaudeResponse) {
	if claudeResponse == nil {
		return
	}
	if claudeResponse.Type == "content_block_start" && claudeResponse.ContentBlock != nil {
		countClaudeContentBlockTools(info, claudeResponse.ContentBlock)
	}
	if claudeResponse.Type == "message_delta" && claudeResponse.Usage != nil {
		// message_delta usage is cumulative, so the last report wins.
		recordClaudeServerToolUse(info, claudeResponse.Usage.ServerToolUse)
	}
}

// countClaudeContentBlockTools counts the billable tool calls of one content
// block. On a channel whose upstream prices search itself
// (WebSearchBillingKey), every web_search_tool_result that carries results
// bills one search: usage.server_tool_use replaces that count when reported,
// and it stands when a stream ends before message_delta.
func countClaudeContentBlockTools(info *relaycommon.RelayInfo, block *dto.ClaudeMediaMessage) {
	switch block.Type {
	case "tool_use":
		info.CountBillableToolCall(dto.BuildInCallToolUse, block.Name)
	case "web_search_tool_result":
		if _, delivered := block.Content.([]any); delivered && info.WebSearchBillingKey != "" {
			info.CountBillableToolCall(dto.BuildInCallWebSearchCall, "")
		}
	}
}

// recordClaudeServerToolUse bills the server tool requests Anthropic reports
// in usage.server_tool_use. Searches and fetches use the channel's own keys
// when its adaptor sets them; otherwise web_fetch, code_execution, and
// tool_search have no built-in price and bill only once an operator prices
// them.
func recordClaudeServerToolUse(info *relaycommon.RelayInfo, serverToolUse *dto.ClaudeServerToolUse) {
	if info == nil || serverToolUse == nil {
		return
	}
	for name, count := range map[string]int{
		cmp.Or(info.WebSearchBillingKey, dto.BuildInToolWebSearch): serverToolUse.WebSearchRequests,
		cmp.Or(info.WebFetchBillingKey, "web_fetch"):               serverToolUse.WebFetchRequests,
		"code_execution": serverToolUse.CodeExecutionRequests,
		"tool_search":    serverToolUse.ToolSearchRequests,
	} {
		if count > 0 {
			info.SetBillableToolCount(name, count)
		}
	}
}

// finalizeClaudeStreamUsage fills usage the upstream never reported with local
// estimates and prepares it for settlement.
func finalizeClaudeStreamUsage(c *gin.Context, info *relaycommon.RelayInfo, claudeInfo *ClaudeResponseInfo) {
	// Claude input_tokens excludes cache reads and writes, so a fully cached
	// prompt reports zero input; the prompt is uncounted only when the total
	// with cache is zero as well. Zero output is uncounted only when content
	// was streamed, so a refusal before any output keeps its zeros.
	missingInputUsage := buildOpenAIStyleUsageFromClaudeUsage(claudeInfo.Usage).PromptTokens == 0
	missingOutputUsage := claudeInfo.Usage.CompletionTokens == 0 && claudeInfo.ResponseText.Len() > 0
	if missingInputUsage || missingOutputUsage || !claudeInfo.Done {
		if common.DebugEnabled {
			common.SysLog(common.LogText("claude response usage is not complete, maybe upstream error"))
		}
		// 只补缺失字段，不整份覆盖——保留 message_start 已拿到的 cache 字段
		fallback := service.ResponseText2Usage(c, claudeInfo.ResponseText.String(), info.UpstreamModelName, info.GetEstimatePromptTokens())
		// Each tool_use block costs about 40 output tokens beyond its name and JSON
		// input (measured on Claude Haiku 4.5 and Sonnet 5 agent turns).
		fallback.CompletionTokens += claudeInfo.ToolUseCount * 40
		if missingOutputUsage ||
			(!claudeInfo.Done && fallback.CompletionTokens > claudeInfo.Usage.CompletionTokens) {
			claudeInfo.Usage.CompletionTokens = fallback.CompletionTokens
		}
		if missingInputUsage {
			claudeInfo.Usage.PromptTokens = fallback.PromptTokens
		}
		claudeInfo.Usage.TotalTokens = claudeInfo.Usage.PromptTokens + claudeInfo.Usage.CompletionTokens
	}
	if claudeInfo.Usage != nil {
		claudeInfo.Usage.UsageSemantic = "anthropic"
	}
	relayconvert.FinalizeClaudeStreamBillingUsage(claudeInfo)

	if shouldApplyClaudeNormalize(info) && claudeInfo.Usage != nil {
		recordClaudeUsage(info.TokenId, claudeInfo.Usage.PromptTokens, claudeInfo.Usage.CompletionTokens)
	}
}

func HandleStreamFinalResponse(c *gin.Context, info *relaycommon.RelayInfo, claudeInfo *ClaudeResponseInfo) {
	finalizeClaudeStreamUsage(c, info, claudeInfo)

	if info.RelayFormat == types.RelayFormatClaude {
		//
	} else if info.RelayFormat == types.RelayFormatOpenAI {
		if info.ShouldIncludeUsage {
			openAIUsage := buildOpenAIStyleUsageFromClaudeUsage(claudeInfo.Usage)
			response := helper.GenerateFinalUsageResponse(claudeInfo.ResponseId, claudeInfo.Created, info.UpstreamModelName, openAIUsage)
			err := helper.ObjectData(c, response)
			if err != nil {
				common.SysLog(common.LogText("send final response failed: %s", err.Error()))
			}
		}
		helper.Done(c)
	} else if info.RelayFormat == types.RelayFormatGemini {
		state, err := claudeToGeminiStreamState(info)
		if err != nil {
			common.SysLog(common.LogText("error creating Gemini stream state: %s", err.Error()))
			return
		}
		results, err := service.FinalizeStreamResponse(c, info, state)
		if err != nil {
			common.SysLog(common.LogText("error finalizing Gemini stream response: %s", err.Error()))
			return
		}
		if sendErr := sendGeminiStreamResults(c, results); sendErr != nil {
			common.SysLog(common.LogText("send final Gemini stream response failed: %s", sendErr.Error()))
		}
	}
}

func ClaudeStreamHandler(c *gin.Context, resp *http.Response, info *relaycommon.RelayInfo) (*dto.Usage, *types.NewAPIError) {
	claudeInfo := &ClaudeResponseInfo{
		ResponseId:   helper.GetResponseID(c),
		Created:      common.GetTimestamp(),
		Model:        info.UpstreamModelName,
		ResponseText: strings.Builder{},
		Usage:        &dto.Usage{},
	}
	var err *types.NewAPIError
	openBlock := -1
	bedrock := shouldBedrockFormat(info) && info.RelayFormat == types.RelayFormatClaude
	if bedrock && resp != nil && resp.StatusCode == http.StatusOK {
		info.IsStream = true
		// Some Messages relays send an HTTP 200 JSON error instead of opening
		// an event stream. Never publish a JSON success as a stream event.
		mediaType, _, _ := strings.Cut(resp.Header.Get("Content-Type"), ";")
		if strings.EqualFold(strings.TrimSpace(mediaType), "application/json") {
			defer resp.Body.Close()
			var envelope dto.ClaudeResponse
			if common.DecodeJson(io.LimitReader(resp.Body, 1<<20), &envelope) == nil {
				if detail := envelope.GetClaudeError(); detail != nil && detail.Type != "" {
					return nil, claudeResponseError(info, *detail)
				}
			}
			return nil, types.WithClaudeError(types.ClaudeError{Type: "api_error", Message: "Expected a model event stream"}, http.StatusFailedDependency)
		}
	}
	// A signature may span several SSE deltas. Replay needs a single mapping
	// for the complete string, never one mapping per transport fragment.
	collectSignature := bedrock && signatureProfile(info) == sigProfileAWSB
	var pending string
	var signature strings.Builder
	var thinkingBlock bool
	helper.StreamScannerHandler(c, resp, info, func(data string, sr *helper.StreamResult) {
		event := gjson.Get(data, "type").String()
		if collectSignature && event != "error" {
			if event == "ping" {
				return
			}
			isSignature := event == "content_block_delta" && gjson.Get(data, "delta.type").String() == "signature_delta"
			if pending != "" || isSignature {
				index := gjson.Get(data, "index")
				valid := thinkingBlock && openBlock >= 0 && index.Type == gjson.Number && index.Float() == float64(openBlock) && gjson.Valid(data)
				switch {
				case valid && isSignature:
					part := gjson.Get(data, "delta.signature")
					// Bound the aggregate even when every fragment fits the scanner.
					if part.Type != gjson.String || signature.Len()+len(part.Str) > 1<<20 {
						err = types.WithClaudeError(types.ClaudeError{Type: "api_error", Message: "Invalid signature stream"}, http.StatusFailedDependency)
						sr.Stop(err)
						return
					}
					if pending == "" {
						pending = data
					}
					signature.WriteString(part.Str)
					return
				case valid && event == "content_block_stop" && c.Request.Context().Err() == nil:
					err = HandleStreamResponseData(c, info, claudeInfo, setStr(pending, "delta.signature", signature.String()))
					pending = ""
					signature.Reset()
				default:
					err = types.WithClaudeError(types.ClaudeError{Type: "api_error", Message: "Incomplete signature block"}, http.StatusFailedDependency)
				}
				if err != nil {
					sr.Stop(err)
					return
				}
			}
		}
		err = HandleStreamResponseData(c, info, claudeInfo, data)
		if err != nil {
			sr.Stop(err)
			return
		}
		switch event {
		case "content_block_start":
			index := gjson.Get(data, "index")
			openBlock = int(index.Int())
			thinkingBlock = collectSignature && index.Type == gjson.Number && index.Float() == float64(openBlock) && gjson.Get(data, "content_block.type").String() == "thinking"
		case "content_block_stop":
			openBlock = -1
		case "message_stop":
			if bedrock {
				sr.Done()
			}
		}
	})
	info.StreamStatus.RequireTerminal()
	// A truncated invocation is not a successful assistant turn. Before the
	// first byte we can retry; after it, settle partial usage and emit one error.
	if bedrock && err == nil && info.StreamStatus.ResponseOutcome() != string(relaycommon.ResponseOutcomeCompleted) {
		switch info.StreamStatus.EndReason {
		case relaycommon.StreamEndReasonTimeout:
			err = types.WithClaudeError(types.ClaudeError{Type: "timeout_error", Message: "Model timed out"}, http.StatusRequestTimeout)
		case relaycommon.StreamEndReasonEOF, relaycommon.StreamEndReasonScannerErr, relaycommon.StreamEndReasonDone, relaycommon.StreamEndReasonPanic:
			err = types.WithClaudeError(types.ClaudeError{Type: "api_error", Message: "Model stream ended before message_stop"}, http.StatusFailedDependency)
		}
		if err != nil {
			info.StreamStatus.MarkFailed(string(err.GetErrorCode()), err.ToClaudeError().Type, err.StatusCode)
		}
	}
	if err == nil {
		if info.StreamStatus.ResponseOutcome() != string(relaycommon.ResponseOutcomeCompleted) {
			c.Set("claude_response_incomplete", true)
		}
		HandleStreamFinalResponse(c, info, claudeInfo)
		if info.RelayFormat == types.RelayFormatClaude && !bedrock {
			closeTruncatedClaudeStream(c, info, claudeInfo, openBlock)
		}
		return claudeInfo.Usage, nil
	}
	// Before any output reached the client the request can still move to
	// another channel, so the error goes to the retry loop.
	if !common.ResponseBodyStarted(c) {
		if bedrock {
			c.Writer.Header().Del("X-Amzn-Requestid")
		}
		return nil, err
	}
	c.Set("claude_response_incomplete", true)
	// The upstream bills the partial output, so settle on the usage received
	// so far plus estimates and end the stream with the error event.
	if shouldApplyClaudeNormalize(info) {
		err = service.NormalizeUpstreamError(c, info, err)
	}
	if !bedrock {
		err.SetMessage(common.MessageWithRequestId(err.Error(), c.GetString(common.RequestIdKey)))
	}
	finalizeClaudeStreamUsage(c, info, claudeInfo)
	if info.RelayFormat == types.RelayFormatClaude {
		_ = helper.ClaudeData(c, dto.ClaudeResponse{Type: "error", Error: err.ToClaudeError(common.UpstreamAddresses(c)...)})
	} else {
		_ = helper.ObjectData(c, gin.H{"error": err.ToOpenAIError()})
		if info.RelayFormat == types.RelayFormatOpenAI {
			helper.Done(c)
		}
	}
	return claudeInfo.Usage, nil
}

func buildBedrockMessageStopFromInfo(claudeInfo *ClaudeResponseInfo) string {
	var inputTokens, outputTokens, cacheRead, cacheWrite int
	if claudeInfo != nil && claudeInfo.Usage != nil {
		inputTokens = claudeInfo.Usage.PromptTokens
		outputTokens = claudeInfo.Usage.CompletionTokens
		cacheRead = claudeInfo.Usage.PromptTokensDetails.CachedTokens
		cacheWrite = claudeInfo.Usage.PromptTokensDetails.CachedCreationTokens
	}
	return bedrockMessageStop(inputTokens, outputTokens, cacheRead, cacheWrite)
}

// closeTruncatedClaudeStream ends a Claude stream that the upstream cut off
// after output started: without message_stop, clients such as Claude Code
// treat the reply as failed. Idle timeouts and client disconnects are left alone.
func closeTruncatedClaudeStream(c *gin.Context, info *relaycommon.RelayInfo, claudeInfo *ClaudeResponseInfo, openBlock int) {
	if info.StreamStatus.ResponseOutcome() == string(relaycommon.ResponseOutcomeCompleted) {
		return
	}
	endReason := info.StreamStatus.EndReason
	if endReason != relaycommon.StreamEndReasonEOF && endReason != relaycommon.StreamEndReasonScannerErr {
		return
	}
	if !common.ResponseBodyStarted(c) {
		return
	}
	logger.LogWarn(c, common.LogText("claude stream ended without message_stop (%s), sending terminal events", endReason))
	if openBlock >= 0 {
		helper.ClaudeChunkData(c, dto.ClaudeResponse{Type: "content_block_stop"}, fmt.Sprintf(`{"type":"content_block_stop","index":%d}`, openBlock))
	}
	if !claudeInfo.Done {
		delta := fmt.Sprintf(`{"type":"message_delta","delta":{"stop_reason":"end_turn","stop_sequence":null},"usage":{"output_tokens":%d}}`, claudeInfo.Usage.CompletionTokens)
		if shouldNormalizeBody(info) {
			delta = normalizeClaudeStreamEvent(delta, "message_delta", info.ChannelSetting.AWSBClaudeSignature || info.ChannelSetting.OfficialClaudeSignature, shouldBedrockFormat(info))
		}
		helper.ClaudeChunkData(c, dto.ClaudeResponse{Type: "message_delta"}, delta)
	}
	helper.ClaudeChunkData(c, dto.ClaudeResponse{Type: "message_stop"}, `{"type":"message_stop"}`)
}

func HandleClaudeResponseData(c *gin.Context, info *relaycommon.RelayInfo, claudeInfo *ClaudeResponseInfo, httpResp *http.Response, data []byte) *types.NewAPIError {
	var claudeResponse dto.ClaudeResponse
	err := common.Unmarshal(data, &claudeResponse)
	if err != nil {
		if shouldBedrockFormat(info) {
			return types.WithClaudeError(types.ClaudeError{Type: "api_error", Message: "Invalid model response"}, http.StatusFailedDependency)
		}
		return types.NewError(err, types.ErrorCodeBadResponseBody)
	}
	if claudeError := claudeResponse.GetClaudeError(); claudeError != nil && claudeError.Type != "" {
		return claudeResponseError(info, *claudeError)
	}
	info.ObserveResponseModel(claudeResponse.Model)
	maybeMarkClaudeRefusal(c, info, claudeResponse.StopReason)
	// An empty 200 with no output is an upstream fault: retry on another channel.
	// A refusal has the same shape but is a real answer and is billed normally.
	if len(claudeResponse.Content) == 0 && claudeResponse.StopReason != "refusal" &&
		(claudeResponse.Usage == nil || claudeResponse.Usage.OutputTokens == 0) {
		logger.LogWarn(c, common.LogText("claude upstream returned an empty response (stop_reason=%s), retrying", claudeResponse.StopReason))
		return types.WithClaudeError(types.ClaudeError{Type: "overloaded_error", Message: "Overloaded"}, 529)
	}
	if claudeInfo.Usage == nil {
		claudeInfo.Usage = &dto.Usage{}
	}
	if claudeResponse.Usage != nil {
		claudeInfo.Usage.PromptTokens = claudeResponse.Usage.InputTokens
		claudeInfo.Usage.CompletionTokens = claudeResponse.Usage.OutputTokens
		claudeInfo.Usage.TotalTokens = claudeResponse.Usage.InputTokens + claudeResponse.Usage.OutputTokens
		claudeInfo.Usage.UsageSemantic = "anthropic"
		claudeInfo.Usage.BillingUsage = dto.CloneBillingUsage(claudeResponse.Usage.BillingUsage)
		if claudeInfo.Usage.BillingUsage == nil {
			claudeInfo.Usage.BillingUsage = dto.NewClaudeMessagesBillingUsage(claudeResponse.Usage)
		}
		claudeInfo.Usage.PromptTokensDetails.CachedTokens = claudeResponse.Usage.CacheReadInputTokens
		claudeInfo.Usage.PromptTokensDetails.CachedCreationTokens = claudeResponse.Usage.CacheCreationInputTokens
		claudeInfo.Usage.ClaudeCacheCreation5mTokens = claudeResponse.Usage.GetCacheCreation5mTokens()
		claudeInfo.Usage.ClaudeCacheCreation1hTokens = claudeResponse.Usage.GetCacheCreation1hTokens()
	}
	var responseData []byte
	switch info.RelayFormat {
	case types.RelayFormatOpenAI:
		openaiResponse := ResponseClaude2OpenAI(&claudeResponse)
		openaiResponse.Usage = buildOpenAIStyleUsageFromClaudeUsage(claudeInfo.Usage)
		responseData, err = common.Marshal(openaiResponse)
		if err != nil {
			return types.NewError(err, types.ErrorCodeBadResponseBody)
		}
	case types.RelayFormatOpenAIResponses:
		convertResult, err := service.ConvertResponse(c, info, types.RelayFormatOpenAIResponses, &claudeResponse)
		if err != nil {
			return types.NewError(err, types.ErrorCodeBadResponseBody)
		}
		responsesResponse, ok := convertResult.Value.(*dto.OpenAIResponsesResponse)
		if !ok {
			return types.NewError(fmt.Errorf("expected OpenAI Responses response, got %T", convertResult.Value), types.ErrorCodeBadResponseBody)
		}
		if responseID := helper.GetResponseID(c); responseID != "" {
			responsesResponse.ID = responseID
		}
		responseData, err = common.Marshal(responsesResponse)
		if err != nil {
			return types.NewError(err, types.ErrorCodeBadResponseBody)
		}
	case types.RelayFormatClaude:
		if shouldNormalizeBody(info) {
			responseData = normalizeClaudeBody(data, info.ChannelSetting.AWSBClaudeSignature || info.ChannelSetting.OfficialClaudeSignature, shouldBedrockFormat(info))
		} else {
			responseData = data
		}
		responseData = stripClaudeUpstreamReqID(responseData)
		if info.ChannelMeta != nil && info.ChannelSetting.OfficialClaudeMessageID {
			responseData = setBytes(responseData, "id", generateClaudeMessageId(time.Now()))
		}
		if profile := signatureProfile(info); profile != sigProfileNone {
			responseData = issueClaudeBodySignatures(responseData, info.UpstreamModelName, time.Now(), profile, sigBindDigest(c))
		}
		if shouldBedrockFormat(info) {
			responseData = bedrockOverlayBody(responseData)
		}
	case types.RelayFormatGemini:
		{
			convertResult, convertErr := service.ConvertResponse(c, info, types.RelayFormatGemini, &claudeResponse)
			if convertErr != nil {
				return types.NewError(convertErr, types.ErrorCodeBadResponseBody)
			}
			geminiResponse, ok := convertResult.Value.(*dto.GeminiChatResponse)
			if !ok {
				return types.NewError(fmt.Errorf("expected Gemini generateContent response, got %T", convertResult.Value), types.ErrorCodeBadResponseBody)
			}
			responseData, err = common.Marshal(geminiResponse)
			if err != nil {
				return types.NewError(err, types.ErrorCodeBadResponseBody)
			}
		}
	}

	for i := range claudeResponse.Content {
		countClaudeContentBlockTools(info, &claudeResponse.Content[i])
	}
	if claudeResponse.Usage != nil {
		recordClaudeServerToolUse(info, claudeResponse.Usage.ServerToolUse)
	}

	if shouldNormalizeHeaders(info) && info.RelayFormat == types.RelayFormatClaude {
		writeClaudeNormalizedResponse(c, httpResp, responseData, info)
	} else {
		service.IOCopyBytesGracefully(c, httpResp, responseData)
	}
	if info.RelayFormat == types.RelayFormatClaude && c.Writer != nil && c.Writer.Status() == http.StatusOK && c.Writer.Size() == len(responseData) {
		service.RecordClaudeConversation(c, responseData)
	} else if info.RelayFormat == types.RelayFormatClaude {
		c.Set("claude_response_incomplete", true)
	}
	return nil
}

func ClaudeHandler(c *gin.Context, resp *http.Response, info *relaycommon.RelayInfo) (*dto.Usage, *types.NewAPIError) {
	defer service.CloseResponseBodyGracefully(resp)

	claudeInfo := &ClaudeResponseInfo{
		ResponseId:   helper.GetResponseID(c),
		Created:      common.GetTimestamp(),
		Model:        info.UpstreamModelName,
		ResponseText: strings.Builder{},
		Usage:        &dto.Usage{},
	}
	responseBody, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, types.NewError(err, types.ErrorCodeBadResponseBody)
	}
	logger.LogDebug(c, "responseBody: %s", responseBody)
	handleErr := HandleClaudeResponseData(c, info, claudeInfo, resp, responseBody)
	if handleErr != nil {
		return nil, handleErr
	}
	if shouldApplyClaudeNormalize(info) && claudeInfo.Usage != nil {
		recordClaudeUsage(info.TokenId, claudeInfo.Usage.PromptTokens, claudeInfo.Usage.CompletionTokens)
	}
	return claudeInfo.Usage, nil
}
