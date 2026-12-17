package claude

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/QuantumNous/new-api/common"
	relaycommon "github.com/QuantumNous/new-api/relay/common"
	"github.com/QuantumNous/new-api/relaykit/dto"
	"github.com/QuantumNous/new-api/relaykit/types"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func TestNormalizeClaudeBody_Full(t *testing.T) {
	input := `{"model":"claude-sonnet-4-6","id":"msg_abc","type":"message","role":"assistant","content":[{"type":"text","text":"Hi"}],"stop_reason":"end_turn","stop_sequence":null,"stop_details":null,"usage":{"input_tokens":8,"cache_creation_input_tokens":0,"cache_read_input_tokens":0,"cache_creation":{"ephemeral_5m_input_tokens":0,"ephemeral_1h_input_tokens":0},"output_tokens":16,"service_tier":"standard","inference_geo":"not_available","iterations":[{"input_tokens":8,"output_tokens":16}]},"input_transformations":[],"diagnostics":null,"context_management":{"applied_edits":[]}}`

	result := normalizeClaudeBody([]byte(input), false)

	require.False(t, gjson.GetBytes(result, "usage.iterations").Exists(), "iterations removed")
	require.False(t, gjson.GetBytes(result, "usage.cache_creation").Exists(), "usage.cache_creation removed")
	require.False(t, gjson.GetBytes(result, "context_management").Exists(), "context_management removed")
	require.False(t, gjson.GetBytes(result, "input_transformations").Exists(), "input_transformations removed")
	require.False(t, gjson.GetBytes(result, "diagnostics").Exists(), "diagnostics removed")
	require.False(t, gjson.GetBytes(result, "stop_details").Exists(), "stop_details removed")
	assert.Equal(t, "global", gjson.GetBytes(result, "usage.inference_geo").String())
	assert.True(t, gjson.GetBytes(result, "container").Exists(), "container added")
	assert.Equal(t, gjson.Null, gjson.GetBytes(result, "container").Type, "container is null")
	assert.Equal(t, 8, int(gjson.GetBytes(result, "usage.input_tokens").Int()))
	assert.Equal(t, 0, int(gjson.GetBytes(result, "usage.cache_creation_input_tokens").Int()), "flat cache field preserved")
	assert.Equal(t, 16, int(gjson.GetBytes(result, "usage.output_tokens").Int()))
	assert.Equal(t, "standard", gjson.GetBytes(result, "usage.service_tier").String())
}

func TestNormalizeClaudeBody_AlreadyOfficial(t *testing.T) {
	input := `{"model":"claude-sonnet-4-6","id":"msg_abc","type":"message","container":null,"usage":{"input_tokens":8,"output_tokens":16,"service_tier":"standard","inference_geo":"global"}}`

	result := normalizeClaudeBody([]byte(input), false)

	assert.Equal(t, "global", gjson.GetBytes(result, "usage.inference_geo").String())
	assert.True(t, gjson.GetBytes(result, "container").Exists())
	assert.Equal(t, gjson.Null, gjson.GetBytes(result, "container").Type)
	require.False(t, gjson.GetBytes(result, "context_management").Exists())
}

func TestNormalizeClaudeBody_NoIterationsNoContextMgmt(t *testing.T) {
	input := `{"usage":{"input_tokens":8,"output_tokens":16,"service_tier":"standard","inference_geo":"not_available"}}`

	result := normalizeClaudeBody([]byte(input), false)

	assert.Equal(t, "global", gjson.GetBytes(result, "usage.inference_geo").String())
	assert.True(t, gjson.GetBytes(result, "container").Exists())
}

func TestNormalizeClaudeStreamEvent_MessageStart(t *testing.T) {
	input := `{"type":"message_start","message":{"model":"claude-sonnet-4-6","id":"msg_abc","type":"message","role":"assistant","content":[],"stop_reason":null,"stop_details":null,"usage":{"input_tokens":8,"cache_creation_input_tokens":0,"cache_read_input_tokens":0,"cache_creation":{"ephemeral_5m_input_tokens":0,"ephemeral_1h_input_tokens":0},"output_tokens":1,"service_tier":"standard","inference_geo":"not_available"},"input_transformations":[],"diagnostics":null}}`

	result := normalizeClaudeStreamEvent(input, "message_start", false)

	assert.Equal(t, "global", gjson.Get(result, "message.usage.inference_geo").String())
	require.False(t, gjson.Get(result, "message.context_management").Exists())
	require.False(t, gjson.Get(result, "message.usage.cache_creation").Exists(), "cache_creation removed")
	require.False(t, gjson.Get(result, "message.input_transformations").Exists(), "input_transformations removed")
	require.False(t, gjson.Get(result, "message.diagnostics").Exists(), "diagnostics removed")
	require.False(t, gjson.Get(result, "message.stop_details").Exists(), "message.stop_details removed")
	assert.Equal(t, 0, int(gjson.Get(result, "message.usage.cache_creation_input_tokens").Int()), "flat cache field preserved")
	assert.True(t, gjson.Get(result, "message.container").Exists())
	assert.Equal(t, gjson.Null, gjson.Get(result, "message.container").Type)
	assert.Equal(t, "message_start", gjson.Get(result, "type").String())
}

func TestNormalizeClaudeStreamEvent_MessageStartWithContextMgmt(t *testing.T) {
	input := `{"type":"message_start","message":{"model":"claude-sonnet-4-6","context_management":{"applied_edits":[]},"usage":{"input_tokens":8,"output_tokens":1,"inference_geo":"not_available"}}}`

	result := normalizeClaudeStreamEvent(input, "message_start", false)

	require.False(t, gjson.Get(result, "message.context_management").Exists())
	assert.Equal(t, "global", gjson.Get(result, "message.usage.inference_geo").String())
	assert.True(t, gjson.Get(result, "message.container").Exists())
}

func TestNormalizeClaudeStreamEvent_MessageDelta(t *testing.T) {
	input := `{"type":"message_delta","delta":{"stop_reason":"max_tokens","stop_sequence":null,"stop_details":null},"usage":{"input_tokens":8,"cache_creation_input_tokens":0,"cache_read_input_tokens":0,"cache_creation":{"ephemeral_5m_input_tokens":0,"ephemeral_1h_input_tokens":0},"output_tokens":16,"iterations":[{"input_tokens":8,"output_tokens":16}]},"context_management":{"applied_edits":[]}}`

	result := normalizeClaudeStreamEvent(input, "message_delta", false)

	require.False(t, gjson.Get(result, "context_management").Exists(), "context_management removed")
	require.False(t, gjson.Get(result, "usage.iterations").Exists(), "iterations removed")
	require.False(t, gjson.Get(result, "usage.cache_creation").Exists(), "cache_creation removed from delta")
	require.False(t, gjson.Get(result, "delta.stop_details").Exists(), "delta.stop_details removed")
	assert.True(t, gjson.Get(result, "delta.container").Exists(), "container added to delta")
	assert.Equal(t, gjson.Null, gjson.Get(result, "delta.container").Type)
	assert.Equal(t, "max_tokens", gjson.Get(result, "delta.stop_reason").String())
	assert.Equal(t, 16, int(gjson.Get(result, "usage.output_tokens").Int()))
	assert.Equal(t, 0, int(gjson.Get(result, "usage.cache_creation_input_tokens").Int()))
}

func TestNormalizeClaudeStreamEvent_MessageDeltaClean(t *testing.T) {
	input := `{"type":"message_delta","delta":{"stop_reason":"end_turn","container":null},"usage":{"input_tokens":8,"output_tokens":16}}`

	result := normalizeClaudeStreamEvent(input, "message_delta", false)

	assert.True(t, gjson.Get(result, "delta.container").Exists())
	assert.Equal(t, gjson.Null, gjson.Get(result, "delta.container").Type)
	assert.Equal(t, "end_turn", gjson.Get(result, "delta.stop_reason").String())
}

func TestNormalizeClaudeStreamEvent_ContentBlockDelta(t *testing.T) {
	input := `{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"Hello"}}`

	result := normalizeClaudeStreamEvent(input, "content_block_delta", false)

	assert.JSONEq(t, input, result, "content_block_delta should not be modified")
}

func TestNormalizeClaudeStreamEvent_Ping(t *testing.T) {
	input := `{"type":"ping"}`
	result := normalizeClaudeStreamEvent(input, "ping", false)
	assert.JSONEq(t, input, result)
}

func TestGenRequestID(t *testing.T) {
	id := genRequestID()
	require.True(t, strings.HasPrefix(id, "req_01"), "should start with req_01")
	assert.Len(t, id, 28, "req_01 (6) + 7 timestamp + 15 random = 28")

	for _, c := range id[4:] {
		assert.True(t, strings.ContainsRune(base62Chars, c), "char %c should be in base62 alphabet", c)
	}

	id2 := genRequestID()
	assert.NotEqual(t, id, id2, "two IDs should differ")
}

func TestDeriveOrgID_Stable(t *testing.T) {
	id1 := deriveOrgID("sk-test-key-123")
	id2 := deriveOrgID("sk-test-key-123")
	assert.Equal(t, id1, id2, "same key should produce same org ID")

	id3 := deriveOrgID("sk-different-key")
	assert.NotEqual(t, id1, id3, "different keys should produce different org IDs")
}

func TestDeriveOrgID_UUIDv4Format(t *testing.T) {
	id := deriveOrgID("sk-test-key-123")
	parts := strings.Split(id, "-")
	require.Len(t, parts, 5, "UUID has 5 parts")
	assert.Len(t, parts[0], 8)
	assert.Len(t, parts[1], 4)
	assert.Len(t, parts[2], 4)
	assert.Len(t, parts[3], 4)
	assert.Len(t, parts[4], 12)
	assert.True(t, strings.HasPrefix(parts[2], "4"), "version nibble should be 4, got %s", parts[2])
	firstVariantChar := parts[3][0]
	assert.True(t, firstVariantChar == '8' || firstVariantChar == '9' || firstVariantChar == 'a' || firstVariantChar == 'b',
		"variant nibble should be 8/9/a/b, got %c", firstVariantChar)
}

func TestDeriveWorkspaceID_Format(t *testing.T) {
	wsID := deriveWorkspaceID("sk-test-key-123")
	require.True(t, strings.HasPrefix(wsID, "wrkspc_01"), "should start with wrkspc_01")
	assert.Len(t, wsID, 31, "wrkspc_01 (9) + 22 chars = 31")

	for _, c := range wsID[9:] {
		assert.True(t, strings.ContainsRune(base62Chars, c), "char %c should be in base62 alphabet", c)
	}

	ws1 := deriveWorkspaceID("sk-test-key-123")
	ws2 := deriveWorkspaceID("sk-test-key-123")
	assert.Equal(t, ws1, ws2, "same key should produce same workspace ID")

	ws3 := deriveWorkspaceID("sk-different-key")
	assert.NotEqual(t, ws1, ws3, "different keys should produce different workspace IDs")
}

func TestDeriveWorkspaceID_DiffersFromOrgID(t *testing.T) {
	orgID := deriveOrgID("sk-test-key-123")
	wsID := deriveWorkspaceID("sk-test-key-123")
	assert.NotEqual(t, orgID, wsID, "workspace ID should differ from org ID")
}

func makeInfoWithToggles(force, body, headers bool) *relaycommon.RelayInfo {
	info := &relaycommon.RelayInfo{}
	info.ChannelMeta = &relaycommon.ChannelMeta{
		ChannelSetting: dto.ChannelSettings{
			ForceClaudeFormat:      force,
			NormalizeClaudeBody:    body,
			NormalizeClaudeHeaders: headers,
		},
	}
	return info
}

func TestGateFunctions(t *testing.T) {
	tests := []struct {
		name       string
		force      bool
		body       bool
		headers    bool
		wantBody   bool
		wantHeader bool
		wantAny    bool
	}{
		{"all off", false, false, false, false, false, false},
		{"body only", false, true, false, true, false, true},
		{"headers only", false, false, true, false, true, true},
		{"body+headers", false, true, true, true, true, true},
		{"force only", true, false, false, true, true, true},
		{"force+both", true, true, true, true, true, true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			info := makeInfoWithToggles(tc.force, tc.body, tc.headers)
			assert.Equal(t, tc.wantBody, shouldNormalizeBody(info))
			assert.Equal(t, tc.wantHeader, shouldNormalizeHeaders(info))
			assert.Equal(t, tc.wantAny, shouldApplyClaudeNormalize(info))
		})
	}
}

func TestGateFunctions_NilInfo(t *testing.T) {
	assert.False(t, shouldNormalizeBody(nil))
	assert.False(t, shouldNormalizeHeaders(nil))
	assert.False(t, shouldApplyClaudeNormalize(nil))
}

func TestGateFunctions_NilChannelMeta(t *testing.T) {
	info := &relaycommon.RelayInfo{}
	assert.False(t, shouldNormalizeBody(info))
	assert.False(t, shouldNormalizeHeaders(info))
	assert.False(t, shouldApplyClaudeNormalize(info))
}

func TestNormalizeClaudeStreamEvent_ContentBlockDeltaThinking(t *testing.T) {
	input := `{"type":"content_block_delta","index":0,"delta":{"type":"thinking_delta","thinking":"hello","estimated_tokens":null}}`

	result := normalizeClaudeStreamEvent(input, "content_block_delta", false)

	require.False(t, gjson.Get(result, "delta.estimated_tokens").Exists(), "estimated_tokens removed")
	assert.Equal(t, "thinking_delta", gjson.Get(result, "delta.type").String())
	assert.Equal(t, "hello", gjson.Get(result, "delta.thinking").String())
}

func TestNormalizeClaudeStreamEvent_SignatureDeltaStripped(t *testing.T) {
	maxSig := thinkingSignature
	input := `{"type":"content_block_delta","index":0,"delta":{"type":"signature_delta","signature":"` + maxSig + `"}}`

	result := normalizeClaudeStreamEvent(input, "content_block_delta", false)

	resultSig := gjson.Get(result, "delta.signature").String()
	assert.True(t, len(resultSig) < len(maxSig), "signature should be shorter after stripping Max fields")
	assert.NotEqual(t, maxSig, resultSig)
}

func TestNormalizeClaudeBody_ThinkingSignatureStripped(t *testing.T) {
	maxSig := thinkingSignature
	input := `{"model":"claude-opus-4-6","content":[{"type":"thinking","thinking":"5","signature":"` + maxSig + `"},{"type":"text","text":"hello"}],"usage":{"input_tokens":8,"output_tokens":16}}`

	result := normalizeClaudeBody([]byte(input), false)

	resultSig := gjson.GetBytes(result, "content.0.signature").String()
	assert.True(t, len(resultSig) < len(maxSig), "signature should be shorter after stripping")
	assert.Equal(t, "text", gjson.GetBytes(result, "content.1.type").String(), "text block preserved")
}

func TestStripMaxSignatureFields(t *testing.T) {
	maxSig := thinkingSignature
	cleanSig := "EvQBCpABCBIYAipAc3duPkzTaEMW0m7JPMbEOEl6zlsI41lphmevbb3tiLZ1C6CywRun1StpGA8ZJIhKFY0Lg9h8qcZdLa6dczh+QzIPY2xhdWRlLW9wdXMtNC02OABCCHRoaW5raW5nWiQ0MmRlNzljNy01ZmJiLTRlYTYtYmRjNC00MTM4MTYyYjQ1ZmKoAdrn5tUGEgyaDNNIiL5PnAcPDNYaDOUWFUe/AmGno5GCsyIw7RyX5yOqm9/CZov4c18VVYznpjgiLtXGbRXi4E509I4na1lsSmi+Weq2vVVMfwMBKhGkgdfq3DY9FwSQWWGKpa/YXBgB"

	t.Run("strips Max fields from real signature", func(t *testing.T) {
		result := stripMaxSignatureFields(maxSig)
		assert.NotEqual(t, maxSig, result, "should be modified")
		assert.True(t, len(result) < len(maxSig), "should be shorter (was %d, got %d)", len(maxSig), len(result))
	})

	t.Run("clean signature unchanged", func(t *testing.T) {
		result := stripMaxSignatureFields(cleanSig)
		assert.Equal(t, cleanSig, result, "already-clean signature should not change")
	})

	t.Run("empty string", func(t *testing.T) {
		assert.Equal(t, "", stripMaxSignatureFields(""))
	})

	t.Run("invalid base64", func(t *testing.T) {
		assert.Equal(t, "not-base64!!!", stripMaxSignatureFields("not-base64!!!"))
	})

	t.Run("valid base64 non-protobuf", func(t *testing.T) {
		sig := "AQIDBA=="
		assert.Equal(t, sig, stripMaxSignatureFields(sig))
	})
}

// The legacy normalizer trims this signature when preservation is disabled.
const thinkingSignature = "EowCCqgBCBIYAipAc3duPkzTaEMW0m7JPMbEOEl6zlsI41lphmevbb3tiLZ1C6CywRun1StpGA8ZJIhKFY0Lg9h8qcZdLa6dczh+QzIPY2xhdWRlLW9wdXMtNC02OABCCHRoaW5raW5nWiQ1MDgyMDQ1ZS1kM2ExLTQwYjctOWVkNi05ZDc3ZTQ1MzZlNGZyECoIT/gREtyJulZW+Otv/w+IAQGoAdjn5tUGsAECEgxPNYRGn4nCPdt85VkaDCO0ySHwRXcgRNUrryIwSaUw8dVd+sZg2Cm/QY3NX0rNklBnJ2DytxNqmWh9gKVmOnqIuxIh7hFoiJtmUTr5KhGNz2GMRRrGah8EIe8GxWchexgB"

func TestClaudeThinkingSignatureReplay(t *testing.T) {
	const model = "claude-opus-4-6"
	const content = `[{"type":"thinking","thinking":"","signature":"` + thinkingSignature + `"},` +
		`{"type":"redacted_thinking","data":"AQIDBA=="},` +
		`{"type":"thinking","thinking":"5","signature":"opaque+/=="},` +
		`{"type":"text","text":"hello"}]`
	body := `{"type":"message","role":"assistant","model":"` + model + `","content":` + content + `}`
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/messages", nil)
	info := makeInfoWithToggles(false, true, false)
	info.RelayFormat = types.RelayFormatClaude
	info.ChannelSetting.PreserveClaudeSignature = true
	info.UpstreamModelName = model
	require.Nil(t, HandleClaudeResponseData(c, info, &ClaudeResponseInfo{}, nil, []byte(body)))
	blocks := gjson.GetBytes(w.Body.Bytes(), "content")
	require.JSONEq(t, content, blocks.Raw)

	replay := `{"model":"` + model + `","messages":[{"role":"user","content":"start"},` +
		`{"role":"assistant","content":` + blocks.Raw + `},{"role":"user","content":"continue"}]}`
	var request dto.ClaudeRequest
	require.NoError(t, common.UnmarshalJsonStr(replay, &request))
	next, _ := gin.CreateTestContext(httptest.NewRecorder())
	next.Request = httptest.NewRequest(http.MethodPost, "/v1/messages", strings.NewReader(replay))
	nextInfo := &relaycommon.RelayInfo{
		RelayFormat:     types.RelayFormatClaude,
		OriginModelName: model,
		Request:         &request,
		ChannelMeta:     &relaycommon.ChannelMeta{UpstreamModelName: model},
	}
	out, err := (&Adaptor{}).ConvertClaudeRequest(next, nextInfo, &request)
	require.NoError(t, err)
	encoded, err := common.Marshal(out)
	require.NoError(t, err)
	assert.JSONEq(t, content, gjson.GetBytes(encoded, "messages.1.content").Raw)
}

func TestClaudeThinkingSignatureStream(t *testing.T) {
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/messages", nil)
	info := makeInfoWithToggles(true, false, false)
	info.RelayFormat = types.RelayFormatClaude
	info.ChannelSetting.PreserveClaudeSignature = true
	state := &ClaudeResponseInfo{Usage: &dto.Usage{}}
	events := []string{
		`{"type":"content_block_delta","index":0,"delta":{"type":"signature_delta","signature":"` + thinkingSignature + `"}}`,
		`{"type":"content_block_delta","index":2,"delta":{"type":"signature_delta","signature":"AQI"}}`,
		`{"type":"content_block_delta","index":2,"delta":{"type":"signature_delta","signature":"DBA=="}}`,
	}
	for _, event := range events {
		require.Nil(t, HandleStreamResponseData(c, info, state, event))
	}
	var received []string
	for line := range strings.SplitSeq(w.Body.String(), "\n") {
		if data, ok := strings.CutPrefix(line, "data: "); ok {
			received = append(received, data)
		}
	}
	require.Len(t, received, len(events))
	for i, event := range events {
		assert.JSONEq(t, event, received[i])
	}
}

func TestNormalizeClaudeBodyUnknownSignatures(t *testing.T) {
	const content = `[{"type":"thinking","thinking":""},{"type":"thinking","thinking":"","signature":""},` +
		`{"type":"thinking","thinking":"","signature":"not-base64!!!"},{"type":"thinking","thinking":"","signature":"AQIDBA=="}]`
	body := normalizeClaudeBody([]byte(`{"model":"unknown","content":`+content+`}`), true)
	assert.JSONEq(t, content, gjson.GetBytes(body, "content").Raw)
}

func TestClaudeSignatureChannelSettings(t *testing.T) {
	const content = `{"type":"thinking","thinking":"","signature":"` + thinkingSignature + `"}`
	body := []byte(`{"type":"message","role":"assistant","content":[` + content + `],"context_management":{}}`)
	for _, tc := range []struct {
		name, setting         string
		normalized, preserved bool
	}{
		{"legacy channel", `{"normalize_claude_body":true}`, true, false},
		{"force format with preservation off", `{"force_claude_format":true,"preserve_claude_signature":false}`, true, false},
		{"only preserve", `{"preserve_claude_signature":true}`, false, true},
		{"force format with preservation", `{"force_claude_format":true,"preserve_claude_signature":true}`, true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(w)
			c.Request = httptest.NewRequest(http.MethodPost, "/v1/messages", nil)
			info := &relaycommon.RelayInfo{RelayFormat: types.RelayFormatClaude, ChannelMeta: &relaycommon.ChannelMeta{}}
			require.NoError(t, common.UnmarshalJsonStr(tc.setting, &info.ChannelSetting))
			require.Nil(t, HandleClaudeResponseData(c, info, &ClaudeResponseInfo{}, nil, body))
			assert.Equal(t, !tc.normalized, gjson.GetBytes(w.Body.Bytes(), "context_management").Exists())
			sig := gjson.GetBytes(w.Body.Bytes(), "content.0.signature").String()
			require.NotEmpty(t, sig)
			assert.Equal(t, tc.preserved, sig == thinkingSignature)
		})
	}
}
