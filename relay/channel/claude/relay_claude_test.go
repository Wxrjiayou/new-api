package claude

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	relaycommon "github.com/QuantumNous/new-api/relay/common"
	"github.com/QuantumNous/new-api/relay/helper"
	"github.com/QuantumNous/new-api/relaykit/dto"
	"github.com/QuantumNous/new-api/relaykit/relayconvert"
	"github.com/QuantumNous/new-api/relaykit/types"
	"github.com/QuantumNous/new-api/service"
	"github.com/QuantumNous/new-api/tokenkit"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func commonPointer[T any](value T) *T {
	return &value
}

func TestClaudeStreamFinalUsageEstimatesOnlyUncountedUsage(t *testing.T) {
	gin.SetMode(gin.TestMode)
	for _, tc := range []struct {
		name, startUsage, deltaUsage, stopReason string // no deltaUsage: the stream broke before message_delta
		streamText                               bool
		wantInput, wantOutput                    int
		wantLocalCount                           bool
	}{
		{name: "cache-only refusal keeps zeros", startUsage: `{"input_tokens":0,"output_tokens":0,"cache_creation_input_tokens":20000,"cache_creation":{"ephemeral_5m_input_tokens":0,"ephemeral_1h_input_tokens":20000}}`, deltaUsage: `{"output_tokens":0}`, stopReason: "refusal"},
		{name: "broken stream keeps cache-only input", startUsage: `{"input_tokens":0,"output_tokens":1,"cache_read_input_tokens":50000}`, streamText: true, wantOutput: 2, wantLocalCount: true},
		{name: "zeros after streamed text are estimated", startUsage: `{"input_tokens":0,"output_tokens":0}`, deltaUsage: `{"output_tokens":0}`, stopReason: "end_turn", streamText: true, wantInput: 1200, wantOutput: 2, wantLocalCount: true},
		{name: "zero delta input keeps start input", startUsage: `{"input_tokens":1000,"output_tokens":1}`, deltaUsage: `{"input_tokens":0,"output_tokens":50}`, stopReason: "end_turn", streamText: true, wantInput: 1000, wantOutput: 50},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, _ := gin.CreateTestContext(httptest.NewRecorder())
			c.Request = httptest.NewRequest(http.MethodPost, "/v1/messages", nil)
			info := &relaycommon.RelayInfo{RelayFormat: types.RelayFormatClaude, ChannelMeta: &relaycommon.ChannelMeta{UpstreamModelName: "claude-opus-4-8"}}
			info.SetEstimatePromptTokens(1200)
			state := &ClaudeResponseInfo{Usage: &dto.Usage{}}
			start := fmt.Sprintf(`{"type":"message_start","message":{"id":"msg_1","model":"claude-opus-4-8","usage":%s}}`, tc.startUsage)
			require.Nil(t, HandleStreamResponseData(c, info, state, start))
			if tc.streamText {
				require.Nil(t, HandleStreamResponseData(c, info, state, `{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"hello"}}`))
			}
			if tc.deltaUsage != "" {
				delta := fmt.Sprintf(`{"type":"message_delta","delta":{"stop_reason":%q},"usage":%s}`, tc.stopReason, tc.deltaUsage)
				require.Nil(t, HandleStreamResponseData(c, info, state, delta))
				require.Nil(t, HandleStreamResponseData(c, info, state, `{"type":"message_stop"}`))
			}
			HandleStreamFinalResponse(c, info, state)
			assert.Equal(t, tc.wantInput, state.Usage.PromptTokens)
			assert.Equal(t, tc.wantOutput, state.Usage.CompletionTokens)
			assert.Equal(t, tc.wantLocalCount, common.GetContextKeyBool(c, constant.ContextKeyLocalCountTokens))
			canonical, ok := state.Usage.BillingUsage.CanonicalUsage()
			require.True(t, ok)
			assert.Equal(t, tc.wantInput, canonical.PromptTokens, "settlement must bill the same input")
			assert.Equal(t, tc.wantOutput, canonical.CompletionTokens)
		})
	}
}

func TestResponseOpenAI2ClaudeToolUseInputIsObject(t *testing.T) {
	tests := []struct {
		name string
		args string
		want map[string]any
	}{
		{name: "object", args: `{"q":"x"}`, want: map[string]any{"q": "x"}},
		{name: "empty", args: "", want: map[string]any{}},
		{name: "invalid", args: "{", want: map[string]any{}},
		{name: "null", args: "null", want: map[string]any{}},
		{name: "array", args: `["x"]`, want: map[string]any{}},
		{name: "string", args: `"x"`, want: map[string]any{}},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			msg := dto.Message{Role: "assistant"}
			msg.SetToolCalls([]dto.ToolCallRequest{
				{
					ID:   "call_1",
					Type: "function",
					Function: dto.FunctionRequest{
						Name:      "lookup",
						Arguments: tt.args,
					},
				},
			})
			resp := relayconvert.ResponseOpenAI2Claude(&dto.OpenAITextResponse{
				Id:    "chatcmpl_1",
				Model: "gpt-test",
				Choices: []dto.OpenAITextResponseChoice{
					{Message: msg, FinishReason: "tool_calls"},
				},
			}, nil)

			require.Len(t, resp.Content, 1)
			assert.Equal(t, "tool_use", resp.Content[0].Type)
			encoded, err := common.Marshal(resp.Content[0].Input)
			require.NoError(t, err)
			want, err := common.Marshal(tt.want)
			require.NoError(t, err)
			assert.Equal(t, string(want), string(encoded))
		})
	}
}

func TestFormatClaudeResponseInfo_MessageStart(t *testing.T) {
	claudeInfo := &ClaudeResponseInfo{
		Usage: &dto.Usage{},
	}
	claudeResponse := &dto.ClaudeResponse{
		Type: "message_start",
		Message: &dto.ClaudeMediaMessage{
			Id:    "msg_123",
			Model: "claude-3-5-sonnet",
			Usage: &dto.ClaudeUsage{
				InputTokens:              100,
				OutputTokens:             1,
				CacheCreationInputTokens: 50,
				CacheReadInputTokens:     30,
			},
		},
	}

	ok := FormatClaudeResponseInfo(claudeResponse, nil, claudeInfo)
	if !ok {
		t.Fatal("expected true")
	}
	if claudeInfo.Usage.PromptTokens != 100 {
		t.Errorf("PromptTokens = %d, want 100", claudeInfo.Usage.PromptTokens)
	}
	if claudeInfo.Usage.PromptTokensDetails.CachedTokens != 30 {
		t.Errorf("CachedTokens = %d, want 30", claudeInfo.Usage.PromptTokensDetails.CachedTokens)
	}
	if claudeInfo.Usage.PromptTokensDetails.CachedCreationTokens != 50 {
		t.Errorf("CachedCreationTokens = %d, want 50", claudeInfo.Usage.PromptTokensDetails.CachedCreationTokens)
	}
	if claudeInfo.ResponseId != "msg_123" {
		t.Errorf("ResponseId = %s, want msg_123", claudeInfo.ResponseId)
	}
	if claudeInfo.Model != "claude-3-5-sonnet" {
		t.Errorf("Model = %s, want claude-3-5-sonnet", claudeInfo.Model)
	}
}

func TestFormatClaudeResponseInfo_MessageDelta_FullUsage(t *testing.T) {
	// message_start 先积累 usage
	claudeInfo := &ClaudeResponseInfo{
		Usage: &dto.Usage{
			PromptTokens: 100,
			PromptTokensDetails: dto.InputTokenDetails{
				CachedTokens:         30,
				CachedCreationTokens: 50,
			},
			CompletionTokens: 1,
		},
	}

	// message_delta 带完整 usage（原生 Anthropic 场景）
	claudeResponse := &dto.ClaudeResponse{
		Type: "message_delta",
		Usage: &dto.ClaudeUsage{
			InputTokens:              100,
			OutputTokens:             200,
			CacheCreationInputTokens: 50,
			CacheReadInputTokens:     30,
		},
	}

	ok := FormatClaudeResponseInfo(claudeResponse, nil, claudeInfo)
	if !ok {
		t.Fatal("expected true")
	}
	if claudeInfo.Usage.PromptTokens != 100 {
		t.Errorf("PromptTokens = %d, want 100", claudeInfo.Usage.PromptTokens)
	}
	if claudeInfo.Usage.CompletionTokens != 200 {
		t.Errorf("CompletionTokens = %d, want 200", claudeInfo.Usage.CompletionTokens)
	}
	if claudeInfo.Usage.TotalTokens != 300 {
		t.Errorf("TotalTokens = %d, want 300", claudeInfo.Usage.TotalTokens)
	}
	if !claudeInfo.Done {
		t.Error("expected Done = true")
	}
}

func TestFormatClaudeResponseInfo_MessageDelta_OnlyOutputTokens(t *testing.T) {
	// 模拟 Bedrock: message_start 已积累 usage
	claudeInfo := &ClaudeResponseInfo{
		Usage: &dto.Usage{
			PromptTokens: 100,
			PromptTokensDetails: dto.InputTokenDetails{
				CachedTokens:         30,
				CachedCreationTokens: 50,
			},
			CompletionTokens:            1,
			ClaudeCacheCreation5mTokens: 10,
			ClaudeCacheCreation1hTokens: 20,
		},
	}

	// Bedrock 的 message_delta 只有 output_tokens，缺少 input_tokens 和 cache 字段
	claudeResponse := &dto.ClaudeResponse{
		Type: "message_delta",
		Usage: &dto.ClaudeUsage{
			OutputTokens: 200,
			// InputTokens, CacheCreationInputTokens, CacheReadInputTokens 都是 0
		},
	}

	ok := FormatClaudeResponseInfo(claudeResponse, nil, claudeInfo)
	if !ok {
		t.Fatal("expected true")
	}
	// PromptTokens 应保持 message_start 的值（因为 message_delta 的 InputTokens=0，不更新）
	if claudeInfo.Usage.PromptTokens != 100 {
		t.Errorf("PromptTokens = %d, want 100", claudeInfo.Usage.PromptTokens)
	}
	if claudeInfo.Usage.CompletionTokens != 200 {
		t.Errorf("CompletionTokens = %d, want 200", claudeInfo.Usage.CompletionTokens)
	}
	if claudeInfo.Usage.TotalTokens != 300 {
		t.Errorf("TotalTokens = %d, want 300", claudeInfo.Usage.TotalTokens)
	}
	// cache 字段应保持 message_start 的值
	if claudeInfo.Usage.PromptTokensDetails.CachedTokens != 30 {
		t.Errorf("CachedTokens = %d, want 30", claudeInfo.Usage.PromptTokensDetails.CachedTokens)
	}
	if claudeInfo.Usage.PromptTokensDetails.CachedCreationTokens != 50 {
		t.Errorf("CachedCreationTokens = %d, want 50", claudeInfo.Usage.PromptTokensDetails.CachedCreationTokens)
	}
	if claudeInfo.Usage.ClaudeCacheCreation5mTokens != 10 {
		t.Errorf("ClaudeCacheCreation5mTokens = %d, want 10", claudeInfo.Usage.ClaudeCacheCreation5mTokens)
	}
	if claudeInfo.Usage.ClaudeCacheCreation1hTokens != 20 {
		t.Errorf("ClaudeCacheCreation1hTokens = %d, want 20", claudeInfo.Usage.ClaudeCacheCreation1hTokens)
	}
	if !claudeInfo.Done {
		t.Error("expected Done = true")
	}
}

func TestFormatClaudeResponseInfo_NilClaudeInfo(t *testing.T) {
	claudeResponse := &dto.ClaudeResponse{Type: "message_start"}
	ok := FormatClaudeResponseInfo(claudeResponse, nil, nil)
	if ok {
		t.Error("expected false for nil claudeInfo")
	}
}

func TestFormatClaudeResponseInfo_ContentBlockDelta(t *testing.T) {
	text := "hello"
	claudeInfo := &ClaudeResponseInfo{
		Usage:        &dto.Usage{},
		ResponseText: strings.Builder{},
	}
	claudeResponse := &dto.ClaudeResponse{
		Type: "content_block_delta",
		Delta: &dto.ClaudeMediaMessage{
			Text: &text,
		},
	}

	ok := FormatClaudeResponseInfo(claudeResponse, nil, claudeInfo)
	if !ok {
		t.Fatal("expected true")
	}
	if claudeInfo.ResponseText.String() != "hello" {
		t.Errorf("ResponseText = %q, want %q", claudeInfo.ResponseText.String(), "hello")
	}
}

// A stream cut off during an agent tool call must still estimate the call's
// output tokens when the final usage never arrives.
func TestClaudeStreamFallbackCountsInterruptedToolUse(t *testing.T) {
	claudeInfo := &ClaudeResponseInfo{Usage: &dto.Usage{}}
	events := []*dto.ClaudeResponse{
		{Type: "content_block_start", ContentBlock: &dto.ClaudeMediaMessage{Type: "tool_use", Id: "toolu_1", Name: "read_file"}},
		{Type: "content_block_delta", Delta: &dto.ClaudeMediaMessage{Type: "input_json_delta", PartialJson: commonPointer(`{"path":`)}},
		{Type: "content_block_delta", Delta: &dto.ClaudeMediaMessage{Type: "input_json_delta", PartialJson: commonPointer(`"main.go"}`)}},
	}
	for _, event := range events {
		require.True(t, FormatClaudeResponseInfo(event, nil, claudeInfo))
	}
	require.Equal(t, `read_file{"path":"main.go"}`, claudeInfo.ResponseText.String())

	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	info := &relaycommon.RelayInfo{
		RelayFormat: types.RelayFormatClaude,
		ChannelMeta: &relaycommon.ChannelMeta{UpstreamModelName: "claude-sonnet-5"},
	}
	info.SetEstimatePromptTokens(100)
	HandleStreamFinalResponse(c, info, claudeInfo)

	// Text estimate plus the per-tool_use framing the upstream bills.
	assert.Equal(t, tokenkit.Estimate("claude-sonnet-5", `read_file{"path":"main.go"}`)+40, claudeInfo.Usage.CompletionTokens)
	assert.Equal(t, 100, claudeInfo.Usage.PromptTokens)
}

func TestBuildOpenAIStyleUsageFromClaudeUsage(t *testing.T) {
	usage := &dto.Usage{
		PromptTokens:     100,
		CompletionTokens: 20,
		PromptTokensDetails: dto.InputTokenDetails{
			CachedTokens:         30,
			CachedCreationTokens: 50,
		},
		ClaudeCacheCreation5mTokens: 10,
		ClaudeCacheCreation1hTokens: 20,
		UsageSemantic:               "anthropic",
	}

	openAIUsage := buildOpenAIStyleUsageFromClaudeUsage(usage)

	if openAIUsage.PromptTokens != 180 {
		t.Fatalf("PromptTokens = %d, want 180", openAIUsage.PromptTokens)
	}
	if openAIUsage.InputTokens != 180 {
		t.Fatalf("InputTokens = %d, want 180", openAIUsage.InputTokens)
	}
	if openAIUsage.TotalTokens != 200 {
		t.Fatalf("TotalTokens = %d, want 200", openAIUsage.TotalTokens)
	}
	if openAIUsage.UsageSemantic != "openai" {
		t.Fatalf("UsageSemantic = %s, want openai", openAIUsage.UsageSemantic)
	}
	if openAIUsage.UsageSource != "anthropic" {
		t.Fatalf("UsageSource = %s, want anthropic", openAIUsage.UsageSource)
	}
}

func TestBuildOpenAIStyleUsageFromClaudeUsagePreservesCacheCreationRemainder(t *testing.T) {
	tests := []struct {
		name                    string
		cachedCreationTokens    int
		cacheCreationTokens5m   int
		cacheCreationTokens1h   int
		expectedTotalInputToken int
	}{
		{
			name:                    "prefers aggregate when it includes remainder",
			cachedCreationTokens:    50,
			cacheCreationTokens5m:   10,
			cacheCreationTokens1h:   20,
			expectedTotalInputToken: 180,
		},
		{
			name:                    "falls back to split tokens when aggregate missing",
			cachedCreationTokens:    0,
			cacheCreationTokens5m:   10,
			cacheCreationTokens1h:   20,
			expectedTotalInputToken: 160,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			usage := &dto.Usage{
				PromptTokens:     100,
				CompletionTokens: 20,
				PromptTokensDetails: dto.InputTokenDetails{
					CachedTokens:         30,
					CachedCreationTokens: tt.cachedCreationTokens,
				},
				ClaudeCacheCreation5mTokens: tt.cacheCreationTokens5m,
				ClaudeCacheCreation1hTokens: tt.cacheCreationTokens1h,
				UsageSemantic:               "anthropic",
			}

			openAIUsage := buildOpenAIStyleUsageFromClaudeUsage(usage)

			if openAIUsage.PromptTokens != tt.expectedTotalInputToken {
				t.Fatalf("PromptTokens = %d, want %d", openAIUsage.PromptTokens, tt.expectedTotalInputToken)
			}
			if openAIUsage.InputTokens != tt.expectedTotalInputToken {
				t.Fatalf("InputTokens = %d, want %d", openAIUsage.InputTokens, tt.expectedTotalInputToken)
			}
		})
	}
}

func TestBuildOpenAIStyleUsageFromClaudeUsageDefaultsAggregateCacheCreationTo5m(t *testing.T) {
	usage := &dto.Usage{
		PromptTokens:     100,
		CompletionTokens: 20,
		PromptTokensDetails: dto.InputTokenDetails{
			CachedTokens:         30,
			CachedCreationTokens: 50,
		},
		UsageSemantic: "anthropic",
	}

	openAIUsage := buildOpenAIStyleUsageFromClaudeUsage(usage)

	require.Equal(t, 50, openAIUsage.ClaudeCacheCreation5mTokens)
	require.Equal(t, 0, openAIUsage.ClaudeCacheCreation1hTokens)
}

func applyOpenAIChatReasoningThroughHandlerOrder(t *testing.T, original dto.GeneralOpenAIRequest) (*dto.GeneralOpenAIRequest, *relaycommon.RelayInfo) {
	t.Helper()
	gin.SetMode(gin.TestMode)
	c, _ := gin.CreateTestContext(httptest.NewRecorder())

	info := &relaycommon.RelayInfo{
		OriginModelName: original.Model,
		Request:         &original,
		ChannelMeta: &relaycommon.ChannelMeta{
			UpstreamModelName: original.Model,
		},
	}
	outbound, err := common.DeepCopy(&original)
	require.NoError(t, err)
	require.NoError(t, helper.ModelMappedHelper(c, info, outbound))
	err = helper.ApplyReasoningModelSuffix(nil, info, outbound)
	require.NoError(t, err)
	return outbound, info
}

func TestOpenAIChatRequestToClaudeMessages_ClaudeOpus48HighUsesAdaptiveThinking(t *testing.T) {
	original := dto.GeneralOpenAIRequest{
		Model:       "claude-opus-4-8-high",
		Temperature: commonPointer(0.7),
		TopP:        commonPointer(0.9),
		TopK:        commonPointer(40),
		Messages: []dto.Message{
			{
				Role:    "user",
				Content: "hello",
			},
		},
	}

	outbound, info := applyOpenAIChatReasoningThroughHandlerOrder(t, original)
	claudeRequest, err := relayconvert.OpenAIChatRequestToClaudeMessages(nil, info, *outbound)
	require.NoError(t, err)
	require.Equal(t, "claude-opus-4-8", claudeRequest.Model)
	require.NotNil(t, claudeRequest.Thinking)
	require.Equal(t, "adaptive", claudeRequest.Thinking.Type)
	require.Equal(t, "summarized", claudeRequest.Thinking.Display)
	require.JSONEq(t, `{"effort":"high"}`, string(claudeRequest.OutputConfig))
	require.Nil(t, claudeRequest.Temperature)
	require.Nil(t, claudeRequest.TopP)
	require.Nil(t, claudeRequest.TopK)
}

func TestOpenAIChatRequestToClaudeMessages_ClaudeOpus48ThinkingUsesAdaptiveHighEffort(t *testing.T) {
	original := dto.GeneralOpenAIRequest{
		Model:       "claude-opus-4-8-thinking",
		Temperature: commonPointer(0.7),
		TopP:        commonPointer(0.9),
		TopK:        commonPointer(40),
		Messages: []dto.Message{
			{
				Role:    "user",
				Content: "hello",
			},
		},
	}

	outbound, info := applyOpenAIChatReasoningThroughHandlerOrder(t, original)
	claudeRequest, err := relayconvert.OpenAIChatRequestToClaudeMessages(nil, info, *outbound)
	require.NoError(t, err)
	require.Equal(t, "claude-opus-4-8", claudeRequest.Model)
	require.NotNil(t, claudeRequest.Thinking)
	require.Equal(t, "adaptive", claudeRequest.Thinking.Type)
	require.Equal(t, "summarized", claudeRequest.Thinking.Display)
	require.JSONEq(t, `{"effort":"high"}`, string(claudeRequest.OutputConfig))
	require.Nil(t, claudeRequest.Temperature)
	require.Nil(t, claudeRequest.TopP)
	require.Nil(t, claudeRequest.TopK)
}

func TestClaudeResponsePassesInputTransformationsThrough(t *testing.T) {
	gin.SetMode(gin.TestMode)
	info := &relaycommon.RelayInfo{
		RelayFormat: types.RelayFormatClaude,
		ChannelMeta: &relaycommon.ChannelMeta{UpstreamModelName: "claude-opus-5-5"},
	}
	transformations := `"input_transformations":[{"type":"thinking_dropped","path":"messages.1.content.0","reason":"prefix_binding_mismatch"}]`

	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request = httptest.NewRequest("POST", "/v1/messages", nil)
	body := `{"id":"msg_1","type":"message","role":"assistant","model":"claude-opus-5-5","content":[{"type":"text","text":"hi"}],` +
		`"stop_reason":"end_turn",` + transformations + `,"usage":{"input_tokens":5,"output_tokens":1}}`
	require.Nil(t, HandleClaudeResponseData(c, info, &ClaudeResponseInfo{Usage: &dto.Usage{}}, nil, []byte(body)))
	assert.Equal(t, body, w.Body.String())

	w = httptest.NewRecorder()
	c, _ = gin.CreateTestContext(w)
	c.Request = httptest.NewRequest("POST", "/v1/messages", nil)
	event := `{"type":"message_start","message":{"id":"msg_1","type":"message","role":"assistant","model":"claude-opus-5-5","content":[],` +
		transformations + `,"usage":{"input_tokens":5,"output_tokens":1}}}`
	require.Nil(t, HandleStreamResponseData(c, info, &ClaudeResponseInfo{Usage: &dto.Usage{}}, event))
	assert.Contains(t, w.Body.String(), "data: "+event+"\n")
}

func TestClaudeResponseStripsUpstreamReqID(t *testing.T) {
	gin.SetMode(gin.TestMode)
	info := &relaycommon.RelayInfo{
		RelayFormat: types.RelayFormatClaude,
		ChannelMeta: &relaycommon.ChannelMeta{UpstreamModelName: "claude-opus-5-5"},
	}
	normalizedInfo := &relaycommon.RelayInfo{
		RelayFormat: types.RelayFormatClaude,
		ChannelMeta: &relaycommon.ChannelMeta{
			UpstreamModelName: "claude-opus-5-5",
			ChannelSetting:    dto.ChannelSettings{NormalizeClaudeBody: true},
		},
	}

	body := `{"id":"msg_01U1","type":"message","role":"assistant","model":"claude-opus-5-5","req_id":"req-1796765299137076840",` +
		`"content":[{"type":"text","text":"OK"}],"stop_reason":"end_turn","usage":{"input_tokens":13,"output_tokens":4}}`
	for name, relayInfo := range map[string]*relaycommon.RelayInfo{"passthrough": info, "normalized": normalizedInfo} {
		t.Run("non-stream/"+name, func(t *testing.T) {
			w := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(w)
			c.Request = httptest.NewRequest("POST", "/v1/messages", nil)
			require.Nil(t, HandleClaudeResponseData(c, relayInfo, &ClaudeResponseInfo{Usage: &dto.Usage{}}, nil, []byte(body)))
			assert.False(t, gjson.Get(w.Body.String(), "req_id").Exists(), "req_id removed")
			assert.Equal(t, "msg_01U1", gjson.Get(w.Body.String(), "id").String(), "other fields preserved")
			assert.Equal(t, "OK", gjson.Get(w.Body.String(), "content.0.text").String())
		})
	}

	t.Run("non-stream/no-req-id-keeps-body-verbatim", func(t *testing.T) {
		for _, clean := range []string{
			`{"id":"msg_01U1","type":"message","content":[{"type":"text","text":"a req_id in text stays"}],"usage":{"input_tokens":13,"output_tokens":4}}`,
			`{"id":"msg_01U1","type":"message","content":[{"type":"text","text":"\"req_id\""}],"usage":{"input_tokens":13,"output_tokens":4}}`,
		} {
			w := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(w)
			c.Request = httptest.NewRequest("POST", "/v1/messages", nil)
			require.Nil(t, HandleClaudeResponseData(c, info, &ClaudeResponseInfo{Usage: &dto.Usage{}}, nil, []byte(clean)))
			assert.Equal(t, clean, w.Body.String())
		}
	})

	streamStart := `{"type":"message_start","message":{"id":"msg_01U1","type":"message","model":"claude-opus-5-5","req_id":"req-1796765299137076840","content":[],"usage":{"input_tokens":13,"output_tokens":1}}}`
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request = httptest.NewRequest("POST", "/v1/messages", nil)
	require.Nil(t, HandleStreamResponseData(c, info, &ClaudeResponseInfo{Usage: &dto.Usage{}}, streamStart))
	assert.NotContains(t, w.Body.String(), "req_id")
	assert.Contains(t, w.Body.String(), `"id":"msg_01U1"`)
}

func TestClaudeStreamHandlerMidStreamError(t *testing.T) {
	gin.SetMode(gin.TestMode)
	oldTimeout := constant.StreamingTimeout
	constant.StreamingTimeout = 5
	t.Cleanup(func() { constant.StreamingTimeout = oldTimeout })

	start := "event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"id\":\"msg_1\",\"model\":\"claude-opus-4-8\",\"usage\":{\"input_tokens\":1000,\"output_tokens\":1,\"cache_read_input_tokens\":500}}}\n\n"
	text := "event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"text_delta\",\"text\":\"hello world\"}}\n\n"
	upstreamErr := "event: error\ndata: {\"type\":\"error\",\"error\":{\"type\":\"overloaded_error\",\"message\":\"Overloaded\"}}\n\n"

	for _, tc := range []struct {
		name      string
		body      string
		wantRetry bool
	}{
		{name: "error before output stays retryable", body: upstreamErr, wantRetry: true},
		{name: "error after output settles partial usage", body: start + text + upstreamErr},
	} {
		t.Run(tc.name, func(t *testing.T) {
			recorder := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(recorder)
			c.Request = httptest.NewRequest(http.MethodPost, "/v1/messages", nil)
			info := &relaycommon.RelayInfo{
				RelayFormat:  types.RelayFormatClaude,
				StreamStatus: relaycommon.NewStreamStatus(),
				ChannelMeta:  &relaycommon.ChannelMeta{UpstreamModelName: "claude-opus-4-8"},
			}
			info.SetEstimatePromptTokens(1200)
			resp := &http.Response{
				StatusCode: http.StatusOK,
				Body:       io.NopCloser(strings.NewReader(tc.body)),
				Header:     http.Header{"Content-Type": []string{"text/event-stream"}},
			}

			usage, apiErr := ClaudeStreamHandler(c, resp, info)

			if tc.wantRetry {
				require.NotNil(t, apiErr)
				assert.Nil(t, usage)
				assert.Empty(t, recorder.Body.String())
				return
			}
			require.Nil(t, apiErr, "partial output must settle instead of refunding")
			require.NotNil(t, usage)
			assert.Equal(t, 1000, usage.PromptTokens, "input comes from message_start")
			assert.Positive(t, usage.CompletionTokens, "streamed text is estimated")
			body := recorder.Body.String()
			assert.Equal(t, 1, strings.Count(body, "event: error"))
			assert.Contains(t, body, `"type":"overloaded_error"`)
			assert.True(t, strings.HasSuffix(strings.TrimSpace(body), "}"), "error is the last event")
		})
	}
}

func TestClaudeStreamHandlerClosesTruncatedStream(t *testing.T) {
	gin.SetMode(gin.TestMode)
	oldTimeout := constant.StreamingTimeout
	constant.StreamingTimeout = 5
	t.Cleanup(func() { constant.StreamingTimeout = oldTimeout })

	start := "event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"id\":\"msg_1\",\"model\":\"claude-opus-4-8\",\"usage\":{\"input_tokens\":1000,\"output_tokens\":1}}}\n\n"
	blockStart := "event: content_block_start\ndata: {\"type\":\"content_block_start\",\"index\":0,\"content_block\":{\"type\":\"text\",\"text\":\"\"}}\n\n"
	text := "event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"text_delta\",\"text\":\"hello world\"}}\n\n"
	blockStop := "event: content_block_stop\ndata: {\"type\":\"content_block_stop\",\"index\":0}\n\n"
	delta := "event: message_delta\ndata: {\"type\":\"message_delta\",\"delta\":{\"stop_reason\":\"end_turn\"},\"usage\":{\"output_tokens\":5}}\n\n"
	stop := "event: message_stop\ndata: {\"type\":\"message_stop\"}\n\n"

	for _, tc := range []struct {
		name                       string
		body                       string
		wantBlockStops, wantDeltas int
		wantStops                  int
		wantEndTurn                bool
	}{
		{name: "cut inside a content block", body: start + blockStart + text, wantBlockStops: 1, wantDeltas: 1, wantStops: 1, wantEndTurn: true},
		{name: "cut after message_delta", body: start + blockStart + text + blockStop + delta, wantBlockStops: 1, wantDeltas: 1, wantStops: 1},
		{name: "complete stream is unchanged", body: start + blockStart + text + blockStop + delta + stop, wantBlockStops: 1, wantDeltas: 1, wantStops: 1},
		{name: "no output gets nothing", body: ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			recorder := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(recorder)
			c.Request = httptest.NewRequest(http.MethodPost, "/v1/messages", nil)
			info := &relaycommon.RelayInfo{
				RelayFormat: types.RelayFormatClaude,
				ChannelMeta: &relaycommon.ChannelMeta{UpstreamModelName: "claude-opus-4-8"},
			}
			info.SetEstimatePromptTokens(1200)
			resp := &http.Response{
				StatusCode: http.StatusOK,
				Body:       io.NopCloser(strings.NewReader(tc.body)),
				Header:     http.Header{"Content-Type": []string{"text/event-stream"}},
			}

			_, apiErr := ClaudeStreamHandler(c, resp, info)

			require.Nil(t, apiErr)
			body := recorder.Body.String()
			assert.Equal(t, tc.wantBlockStops, strings.Count(body, "event: content_block_stop"))
			assert.Equal(t, tc.wantDeltas, strings.Count(body, "event: message_delta"))
			assert.Equal(t, tc.wantStops, strings.Count(body, "event: message_stop"))
			if tc.wantStops > 0 {
				assert.True(t, strings.HasSuffix(strings.TrimSpace(body), `{"type":"message_stop"}`), "message_stop is the last event")
			}
			if tc.wantEndTurn {
				assert.Contains(t, body, `"stop_reason":"end_turn"`)
				assert.NotContains(t, body, `"output_tokens":0}`, "synthesized delta carries the output estimate")
			}
		})
	}
}

func TestClaudeHandlerEmptyResponse(t *testing.T) {
	gin.SetMode(gin.TestMode)
	for _, tc := range []struct {
		name      string
		body      string
		wantRetry bool
	}{
		{name: "empty end_turn is retried", body: `{"id":"msg_1","type":"message","role":"assistant","model":"claude-opus-4-8","content":[],"stop_reason":"end_turn","usage":{"input_tokens":100,"output_tokens":0}}`, wantRetry: true},
		{name: "empty without usage is retried", body: `{"id":"msg_1","type":"message","role":"assistant","model":"claude-opus-4-8","content":[],"stop_reason":"end_turn"}`, wantRetry: true},
		{name: "refusal is billed", body: `{"id":"msg_1","type":"message","role":"assistant","model":"claude-opus-4-8","content":[],"stop_reason":"refusal","usage":{"input_tokens":100,"output_tokens":0}}`},
		{name: "normal reply is billed", body: `{"id":"msg_1","type":"message","role":"assistant","model":"claude-opus-4-8","content":[{"type":"text","text":"hi"}],"stop_reason":"end_turn","usage":{"input_tokens":100,"output_tokens":2}}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			recorder := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(recorder)
			c.Request = httptest.NewRequest(http.MethodPost, "/v1/messages", nil)
			info := &relaycommon.RelayInfo{RelayFormat: types.RelayFormatClaude, ChannelMeta: &relaycommon.ChannelMeta{UpstreamModelName: "claude-opus-4-8"}}
			resp := &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": []string{"application/json"}}, Body: io.NopCloser(strings.NewReader(tc.body))}

			usage, apiErr := ClaudeHandler(c, resp, info)

			if tc.wantRetry {
				require.NotNil(t, apiErr)
				assert.Equal(t, 529, apiErr.StatusCode)
				assert.False(t, types.IsSkipRetryError(apiErr))
				assert.Empty(t, recorder.Body.String(), "nothing is written so another channel can answer")
				return
			}
			require.Nil(t, apiErr)
			require.NotNil(t, usage)
			assert.Equal(t, 100, usage.PromptTokens)
			assert.NotEmpty(t, recorder.Body.String())
		})
	}
}

func TestBedrockStreamTerminalEvents(t *testing.T) {
	oldTimeout := constant.StreamingTimeout
	constant.StreamingTimeout = 5
	t.Cleanup(func() { constant.StreamingTimeout = oldTimeout })
	const start = `data: {"type":"message_start","message":{"id":"msg_1","model":"claude-sonnet-4-6","usage":{"input_tokens":12,"output_tokens":1}}}` + "\n\n"
	const delta = `data: {"type":"message_delta","delta":{"stop_reason":"end_turn"},"usage":{"output_tokens":3,"inference_geo":"us"}}` + "\n\n"
	const stop = `data: {"type":"message_stop"}` + "\n\n"
	for _, tc := range []struct{ name, body, exception string }{
		{"complete", start + delta + stop, ""},
		{"terminal stops processing", start + delta + stop + stop, ""},
		{"abrupt EOF", start, "ModelStreamErrorException"},
		{"bad input", start + `data: {"type":"error","error":{"type":"invalid_request_error","message":"bad parameter"}}` + "\n\n", "ValidationException"},
		{"overload", start + `data: {"type":"error","error":{"type":"overloaded_error","message":"busy"}}` + "\n\n", "ServiceUnavailableException"},
		{"malformed event", start + "data: {invalid\n\n", "ModelStreamErrorException"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(w)
			c.Request = httptest.NewRequest(http.MethodPost, "/v1/messages", nil)
			info := &relaycommon.RelayInfo{RelayFormat: types.RelayFormatClaude, IsStream: true, ChannelMeta: &relaycommon.ChannelMeta{UpstreamModelName: "claude-sonnet-4-6"}}
			info.ChannelSetting.ForceBedrockFormat = true
			resp := &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"text/event-stream"}, "X-Codex-Turn-State": {"private"}}, Body: io.NopCloser(strings.NewReader(tc.body))}
			usage, apiErr := ClaudeStreamHandler(c, resp, info)
			require.Nil(t, apiErr)
			require.NotNil(t, usage)
			assert.Equal(t, 12, usage.PromptTokens)
			body := w.Body.String()
			assert.Empty(t, w.Header().Get("X-Codex-Turn-State"))
			assert.Empty(t, w.Header().Get("X-Amzn-Requestid"))
			if tc.exception == "" {
				assert.NotContains(t, body, "inference_geo")
				assert.Equal(t, 1, strings.Count(body, "event: message_stop"))
				assert.Contains(t, body, "amazon-bedrock-invocationMetrics")
				assert.NotContains(t, body, "event: error")
				return
			}
			assert.Equal(t, 1, strings.Count(body, "event: error"))
			assert.NotContains(t, body, "event: message_stop")
			assert.Contains(t, body, "InvokeModelWithResponseStream: operation error Bedrock Runtime: InvokeModelWithResponseStream,")
			assert.Contains(t, body, tc.exception+": ")
			assert.True(t, info.StreamStatus.ResponseFailed())
		})
	}
}

func TestBedrockStreamSignatureRoundTrip(t *testing.T) {
	oldTimeout, enabled, save, load := constant.StreamingTimeout, common.RedisEnabled, sigAWSBSave, sigAWSBLoad
	store := awsbTestStore{}
	constant.StreamingTimeout, common.RedisEnabled, sigAWSBSave, sigAWSBLoad = 5, true, store.save, store.load
	t.Cleanup(func() {
		constant.StreamingTimeout, common.RedisEnabled, sigAWSBSave, sigAWSBLoad = oldTimeout, enabled, save, load
	})
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/messages", nil)
	info := &relaycommon.RelayInfo{RelayFormat: types.RelayFormatClaude, IsStream: true, ChannelMeta: &relaycommon.ChannelMeta{UpstreamModelName: "claude-sonnet-4-6", ChannelSetting: dto.ChannelSettings{ForceBedrockFormat: true, AWSBClaudeSignature: true}}}
	body := strings.Join([]string{
		`data: {"type":"message_start","message":{"id":"msg_1","model":"claude-sonnet-4-6","usage":{"input_tokens":12,"output_tokens":1}}}`,
		`data: {"type":"content_block_start","index":0,"content_block":{"type":"thinking","thinking":""}}`,
		`data: {"type":"content_block_delta","index":0,"delta":{"type":"signature_delta","signature":"` + awsbFixtureSonnet46[:11] + `"}}`,
		`data: {"type":"content_block_delta","index":0,"delta":{"type":"signature_delta","signature":"` + awsbFixtureSonnet46[11:] + `"}}`,
		`data: {"type":"content_block_stop","index":0}`,
		`data: {"type":"content_block_start","index":1,"content_block":{"type":"thinking","thinking":""}}`,
		`data: {"type":"content_block_delta","index":1,"delta":{"type":"signature_delta","signature":"` + awsbFixtureOpus47[:17] + `"}}`,
		`data: {"type":"ping"}`,
		`data: {"type":"content_block_delta","index":1,"delta":{"type":"signature_delta","signature":"` + awsbFixtureOpus47[17:] + `"}}`,
		`data: {"type":"content_block_stop","index":1}`,
		`data: {"type":"message_delta","delta":{"stop_reason":"end_turn"},"usage":{"output_tokens":3}}`,
		`data: {"type":"message_stop"}`, ""}, "\n\n")
	_, apiErr := ClaudeStreamHandler(c, &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(body))}, info)
	require.Nil(t, apiErr)
	originals := []string{awsbFixtureSonnet46, awsbFixtureOpus47}
	var blocks []map[string]any
	for line := range strings.SplitSeq(w.Body.String(), "\n") {
		data, ok := strings.CutPrefix(line, "data: ")
		if !ok || gjson.Get(data, "delta.type").String() != "signature_delta" {
			continue
		}
		require.EqualValues(t, len(blocks), gjson.Get(data, "index").Int())
		sig := gjson.Get(data, "delta.signature").String()
		require.NotEmpty(t, sig)
		require.Less(t, len(blocks), len(originals))
		require.False(t, sig == originals[len(blocks)])
		blocks = append(blocks, map[string]any{"type": "thinking", "signature": sig})
	}
	require.Len(t, blocks, 2)
	replay, err := common.Marshal(dto.ClaudeRequest{Messages: []dto.ClaudeMessage{{Role: "assistant", Content: blocks}}})
	require.NoError(t, err)
	restored, stats := RestoreAWSClaudeSignatureIDs(replay)
	require.Equal(t, 2, stats.Restored)
	for i := range blocks {
		assert.True(t, originals[i] == gjson.GetBytes(restored, fmt.Sprintf("messages.0.content.%d.signature", i)).String(), "block %d did not round-trip", i)
	}
}

func TestBedrockErrorsBeforeOutput(t *testing.T) {
	oldTimeout := constant.StreamingTimeout
	constant.StreamingTimeout = 5
	t.Cleanup(func() { constant.StreamingTimeout = oldTimeout })
	const invalid = `{"type":"error","error":{"type":"invalid_request_error","message":"bad parameter"}}`
	for _, tc := range []struct {
		name      string
		stream    bool
		body      string
		status    int
		exception string
	}{
		{"ordinary validation", false, invalid, 400, "ValidationException"},
		{"stream validation", true, "data: " + invalid + "\n\n", 400, "ValidationException"},
		{"JSON validation before SSE", true, " \n" + strings.Replace(invalid, ",", ",\n", 1), 400, "ValidationException"},
		{"JSON overload before SSE", true, `{"type":"error","error":{"type":"overloaded_error","message":"busy"}}`, 503, "ServiceUnavailableException"},
		{"malformed response", false, "{", 424, "ModelErrorException"},
		{"empty stream", true, "", 424, "ModelStreamErrorException"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(w)
			c.Request = httptest.NewRequest(http.MethodPost, "/v1/messages", nil)
			info := &relaycommon.RelayInfo{ChannelMeta: &relaycommon.ChannelMeta{}, RelayFormat: types.RelayFormatClaude, IsStream: tc.stream}
			info.ChannelSetting.ForceBedrockFormat = true
			resp := &http.Response{StatusCode: 200, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(tc.body))}
			if strings.HasPrefix(strings.TrimSpace(tc.body), "{") {
				resp.Header.Set("Content-Type", "application/json; charset=utf-8")
			}
			_, apiErr := (&Adaptor{}).DoResponse(c, resp, info)
			require.NotNil(t, apiErr)
			assert.Empty(t, w.Body.String())
			for _, name := range []string{"X-Amzn-Requestid", "Transfer-Encoding", "X-Accel-Buffering", "Content-Type"} {
				assert.Empty(t, w.Header().Get(name), name)
			}
			got := service.NormalizeUpstreamError(c, info, apiErr)
			assert.Equal(t, tc.status, got.StatusCode)
			assert.Contains(t, got.ToClaudeError().Message, tc.exception+": ")
		})
	}
}

func TestBedrockSDKHistory(t *testing.T) {
	const raw = `{"model":"claude-opus-5-6","max_tokens":64,"messages":[{"role":"user","content":"a"},{"role":"assistant","content":[{"type":"thinking","thinking":"keep","signature":"opaque","citations":null,"index":0,"text":""},{"type":"text","text":"answer","citations":[{"type":"char_location"}],"thinking":"","index":0},{"type":"redacted_thinking","data":"hidden","text":"","thinking":"","index":0,"citations":null},{"type":"tool_use","id":"tool_a","name":"read","input":{"index":0,"text":""},"citations":null,"thinking":"","text":"","index":0}]},{"role":"user","content":[{"type":"tool_result","tool_use_id":"tool_a","content":"ok"}]}]}`
	const clean = `[{"type":"thinking","thinking":"keep","signature":"opaque"},{"type":"text","text":"answer","citations":[{"type":"char_location"}]},{"type":"redacted_thinking","data":"hidden"},{"type":"tool_use","id":"tool_a","name":"read","input":{"index":0,"text":""}}]`
	prev := common.RedisEnabled
	common.RedisEnabled = true
	t.Cleanup(func() { common.RedisEnabled = prev })
	for _, tc := range []struct {
		cfg     string
		profile sigProfile
		tools   bool
	}{
		{"000", sigProfileNone, false}, {"001", sigProfileNone, true}, {"010", sigProfileAWSB, false}, {"011", sigProfileAWSB, true},
		{"100", sigProfileNone, false}, {"101", sigProfileNone, true}, {"110", sigProfileAWSB, false}, {"111", sigProfileAWSB, true},
	} {
		t.Run(tc.cfg, func(t *testing.T) {
			var req dto.ClaudeRequest
			require.NoError(t, common.UnmarshalJsonStr(raw, &req))
			c, _ := gin.CreateTestContext(httptest.NewRecorder())
			c.Request = httptest.NewRequest(http.MethodPost, "/v1/messages", strings.NewReader(raw))
			t.Cleanup(func() { common.CleanupBodyStorage(c) })
			settings := dto.ChannelSettings{ForceBedrockFormat: tc.cfg[0] == '1', AWSBClaudeSignature: tc.cfg[1] == '1', NormalizeClaudeTools: tc.cfg[2] == '1'}
			info := &relaycommon.RelayInfo{ChannelMeta: &relaycommon.ChannelMeta{UpstreamModelName: req.Model, ChannelSetting: settings}, Request: &req, RelayFormat: types.RelayFormatClaude}
			converted, err := (&Adaptor{}).ConvertClaudeRequest(c, info, &req)
			require.NoError(t, err)
			body, err := common.Marshal(converted)
			require.NoError(t, err)
			want := gjson.Get(raw, "messages.1.content").Raw
			if settings.ForceBedrockFormat {
				want = clean
			}
			assert.JSONEq(t, want, gjson.GetBytes(body, "messages.1.content").Raw)
			assert.JSONEq(t, gjson.Get(raw, "messages.2").Raw, gjson.GetBytes(body, "messages.2").Raw)
			assert.Equal(t, tc.profile, signatureProfile(info))
			req.Tools = []any{map[string]any{"type": "web_search_20250305", "name": "web_search"}}
			_, toolErr := (&Adaptor{}).ConvertClaudeRequest(c, info, &req)
			if tc.tools {
				var apiErr *types.NewAPIError
				require.ErrorAs(t, toolErr, &apiErr)
				assert.Equal(t, http.StatusBadRequest, apiErr.StatusCode)
			} else {
				require.NoError(t, toolErr)
			}
			assert.Equal(t, settings, info.ChannelSetting)
		})
	}
}

func TestBedrockSDKContentBlocks(t *testing.T) {
	for _, block := range []string{
		`{"type":"thinking","thinking":"keep","signature":"opaque"}`,
		`{"type":"redacted_thinking","data":"hidden"}`,
		`{"type":"text","text":"answer","citations":[{"type":"char_location"}]}`,
		`{"type":"tool_use","id":"tool_a","name":"read","input":{}}`,
	} {
		for _, model := range []string{"claude-sonnet-5-6", "claude-opus-5-6"} {
			start := `{"type":"content_block_start","index":2,"content_block":` + block + `}`
			assert.JSONEq(t, start, bedrockOverlayStreamEvent(start, "content_block_start", model))
		}
	}
	const polluted = `{"type":"thinking","thinking":"ok","signature":"opaque","citations":null,"index":0,"text":""}`
	const want = `{"type":"thinking","thinking":"ok","signature":"opaque"}`
	result := bedrockOverlayBody([]byte(`{"model":"claude-opus-5-6","content":[` + polluted + `]}`))
	assert.JSONEq(t, want, gjson.GetBytes(result, "content.0").Raw)
}

func TestBedrockIncompleteSignature(t *testing.T) {
	oldTimeout, enabled, save := constant.StreamingTimeout, common.RedisEnabled, sigAWSBSave
	constant.StreamingTimeout, common.RedisEnabled = 5, true
	t.Cleanup(func() { constant.StreamingTimeout, common.RedisEnabled, sigAWSBSave = oldTimeout, enabled, save })
	const start = `data: {"type":"message_start","message":{"model":"claude-sonnet-4-6","usage":{"input_tokens":12,"output_tokens":1}}}` + "\n\n" + `data: {"type":"content_block_start","index":0,"content_block":{"type":"thinking","thinking":""}}` + "\n\n"
	const end = `data: {"type":"message_stop"}` + "\n\n"
	for _, tc := range []struct{ name, tail string }{
		{"EOF", ""}, {"missing block stop", end}, {"wrong stop", `data: {"type":"content_block_stop","index":1}` + "\n\n" + end},
		{"stream error", `data: {"type":"error","error":{"type":"overloaded_error","message":"busy"}}` + "\n\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			store := awsbTestStore{}
			sigAWSBSave = store.save
			w := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(w)
			c.Request = httptest.NewRequest(http.MethodPost, "/v1/messages", nil)
			info := &relaycommon.RelayInfo{RelayFormat: types.RelayFormatClaude, IsStream: true, ChannelMeta: &relaycommon.ChannelMeta{UpstreamModelName: "claude-sonnet-4-6", ChannelSetting: dto.ChannelSettings{ForceBedrockFormat: true, AWSBClaudeSignature: true}}}
			body := start + `data: {"type":"content_block_delta","index":0,"delta":{"type":"signature_delta","signature":"` + awsbFixtureSonnet46 + `"}}` + "\n\n" + tc.tail
			_, apiErr := ClaudeStreamHandler(c, &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(body))}, info)
			require.Nil(t, apiErr)
			assert.Zero(t, len(store))
			assert.NotContains(t, w.Body.String(), "event: message_stop")
			assert.False(t, strings.Contains(w.Body.String(), "signature_delta"))
			assert.Contains(t, w.Body.String(), "event: error")
			if tc.name == "stream error" {
				assert.Contains(t, w.Body.String(), "ServiceUnavailableException")
			}
		})
	}
}
