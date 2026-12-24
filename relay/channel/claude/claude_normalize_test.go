package claude

import (
	"bytes"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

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

	result := normalizeClaudeBody([]byte(input), false, false)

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

// TestNormalizeClaudeCacheCreationShape pins the official usage shape: a
// positive flat cache_creation_input_tokens always ships with the nested
// cache_creation breakdown carrying exactly the two official keys, across
// the non-streaming body and the two streaming events that report usage.
func TestNormalizeClaudeCacheCreationShape(t *testing.T) {
	tests := []struct {
		name     string
		event    string
		input    string
		wantJSON string
	}{
		{
			name:     "body synthesizes breakdown from flat total",
			event:    "body",
			input:    `{"usage":{"input_tokens":10,"cache_creation_input_tokens":4243,"output_tokens":4}}`,
			wantJSON: `{"ephemeral_5m_input_tokens":4243,"ephemeral_1h_input_tokens":0}`,
		},
		{
			name:     "body keeps a full upstream split",
			event:    "body",
			input:    `{"usage":{"cache_creation_input_tokens":4243,"cache_creation":{"ephemeral_5m_input_tokens":4000,"ephemeral_1h_input_tokens":243}}}`,
			wantJSON: `{"ephemeral_5m_input_tokens":4000,"ephemeral_1h_input_tokens":243}`,
		},
		{
			name:     "body drops non-official keys and derives the missing half",
			event:    "body",
			input:    `{"usage":{"cache_creation_input_tokens":4243,"cache_creation":{"ephemeral_1h_input_tokens":243,"ephemeral_12h_input_tokens":99}}}`,
			wantJSON: `{"ephemeral_5m_input_tokens":4000,"ephemeral_1h_input_tokens":243}`,
		},
		{
			name:  "body with a zero flat counter drops the nested object",
			event: "body",
			input: `{"usage":{"cache_creation_input_tokens":0,"cache_creation":{"ephemeral_5m_input_tokens":0,"ephemeral_1h_input_tokens":0}}}`,
		},
		{
			name:     "message_start synthesizes under message.usage",
			event:    "message_start",
			input:    `{"type":"message_start","message":{"usage":{"cache_creation_input_tokens":1024,"output_tokens":0}}}`,
			wantJSON: `{"ephemeral_5m_input_tokens":1024,"ephemeral_1h_input_tokens":0}`,
		},
		{
			name:     "message_delta synthesizes under usage",
			event:    "message_delta",
			input:    `{"type":"message_delta","usage":{"cache_creation_input_tokens":2000,"output_tokens":9}}`,
			wantJSON: `{"ephemeral_5m_input_tokens":2000,"ephemeral_1h_input_tokens":0}`,
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			var out string
			usagePath := "usage"
			if tc.event == "body" {
				out = string(normalizeClaudeBody([]byte(tc.input), true, false))
			} else {
				out = normalizeClaudeStreamEvent(tc.input, tc.event, true, false)
				if tc.event == "message_start" {
					usagePath = "message.usage"
				}
			}
			got := gjson.Get(out, usagePath+".cache_creation")
			if tc.wantJSON == "" {
				require.False(t, got.Exists(), "nested cache_creation must be absent")
				return
			}
			require.True(t, got.Exists(), "nested cache_creation must exist")
			assert.JSONEq(t, tc.wantJSON, got.Raw)
			assert.Equal(t, 2, len(got.Map()), "exactly the two official keys")
		})
	}
}

func TestNormalizeClaudeBody_AlreadyOfficial(t *testing.T) {
	input := `{"model":"claude-sonnet-4-6","id":"msg_abc","type":"message","container":null,"usage":{"input_tokens":8,"output_tokens":16,"service_tier":"standard","inference_geo":"global"}}`

	result := normalizeClaudeBody([]byte(input), false, false)

	assert.Equal(t, "global", gjson.GetBytes(result, "usage.inference_geo").String())
	assert.True(t, gjson.GetBytes(result, "container").Exists())
	assert.Equal(t, gjson.Null, gjson.GetBytes(result, "container").Type)
	require.False(t, gjson.GetBytes(result, "context_management").Exists())
}

func TestNormalizeClaudeBody_NoIterationsNoContextMgmt(t *testing.T) {
	input := `{"usage":{"input_tokens":8,"output_tokens":16,"service_tier":"standard","inference_geo":"not_available"}}`

	result := normalizeClaudeBody([]byte(input), false, false)

	assert.Equal(t, "global", gjson.GetBytes(result, "usage.inference_geo").String())
	assert.True(t, gjson.GetBytes(result, "container").Exists())
}

func TestNormalizeClaudeStreamEvent_MessageStart(t *testing.T) {
	input := `{"type":"message_start","message":{"model":"claude-sonnet-4-6","id":"msg_abc","type":"message","role":"assistant","content":[],"stop_reason":null,"stop_details":null,"usage":{"input_tokens":8,"cache_creation_input_tokens":0,"cache_read_input_tokens":0,"cache_creation":{"ephemeral_5m_input_tokens":0,"ephemeral_1h_input_tokens":0},"output_tokens":1,"service_tier":"standard","inference_geo":"not_available"},"input_transformations":[],"diagnostics":null}}`

	result := normalizeClaudeStreamEvent(input, "message_start", false, false)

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

	result := normalizeClaudeStreamEvent(input, "message_start", false, false)

	require.False(t, gjson.Get(result, "message.context_management").Exists())
	assert.Equal(t, "global", gjson.Get(result, "message.usage.inference_geo").String())
	assert.True(t, gjson.Get(result, "message.container").Exists())
}

func TestNormalizeClaudeStreamEvent_MessageDelta(t *testing.T) {
	input := `{"type":"message_delta","delta":{"stop_reason":"max_tokens","stop_sequence":null,"stop_details":null},"usage":{"input_tokens":8,"cache_creation_input_tokens":0,"cache_read_input_tokens":0,"cache_creation":{"ephemeral_5m_input_tokens":0,"ephemeral_1h_input_tokens":0},"output_tokens":16,"iterations":[{"input_tokens":8,"output_tokens":16}]},"context_management":{"applied_edits":[]}}`

	result := normalizeClaudeStreamEvent(input, "message_delta", false, false)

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

	result := normalizeClaudeStreamEvent(input, "message_delta", false, false)

	assert.True(t, gjson.Get(result, "delta.container").Exists())
	assert.Equal(t, gjson.Null, gjson.Get(result, "delta.container").Type)
	assert.Equal(t, "end_turn", gjson.Get(result, "delta.stop_reason").String())
}

func TestNormalizeClaudeStreamEvent_ContentBlockDelta(t *testing.T) {
	input := `{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"Hello"}}`

	result := normalizeClaudeStreamEvent(input, "content_block_delta", false, false)

	assert.JSONEq(t, input, result, "content_block_delta should not be modified")
}

func TestNormalizeClaudeStreamEvent_Ping(t *testing.T) {
	input := `{"type":"ping"}`
	result := normalizeClaudeStreamEvent(input, "ping", false, false)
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

	result := normalizeClaudeStreamEvent(input, "content_block_delta", false, false)

	require.False(t, gjson.Get(result, "delta.estimated_tokens").Exists(), "estimated_tokens removed")
	assert.Equal(t, "thinking_delta", gjson.Get(result, "delta.type").String())
	assert.Equal(t, "hello", gjson.Get(result, "delta.thinking").String())
}

func TestNormalizeClaudeStreamEvent_SignatureDeltaStripped(t *testing.T) {
	maxSig := thinkingSignature
	input := `{"type":"content_block_delta","index":0,"delta":{"type":"signature_delta","signature":"` + maxSig + `"}}`

	result := normalizeClaudeStreamEvent(input, "content_block_delta", false, false)

	resultSig := gjson.Get(result, "delta.signature").String()
	assert.True(t, len(resultSig) < len(maxSig), "signature should be shorter after stripping Max fields")
	assert.NotEqual(t, maxSig, resultSig)
}

func TestNormalizeClaudeBody_ThinkingSignatureStripped(t *testing.T) {
	maxSig := thinkingSignature
	input := `{"model":"claude-opus-4-6","content":[{"type":"thinking","thinking":"5","signature":"` + maxSig + `"},{"type":"text","text":"hello"}],"usage":{"input_tokens":8,"output_tokens":16}}`

	result := normalizeClaudeBody([]byte(input), false, false)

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

func TestBedrockOverlaySpeed(t *testing.T) {
	// MAX returns speed:"standard"; real Bedrock usage has no speed key at
	// all in either mode (1117/1118 dual-reference captures).
	body := `{"id":"msg_bdrk_01x","usage":{"input_tokens":8,"output_tokens":16,"speed":"standard"}}`
	result := bedrockOverlayBody([]byte(body), "")
	assert.False(t, gjson.GetBytes(result, "usage.speed").Exists())

	start := `{"type":"message_start","message":{"id":"msg_bdrk_01x","usage":{"input_tokens":8,"speed":"standard"}}}`
	assert.False(t, gjson.Get(bedrockOverlayStreamEvent(start, "message_start", ""), "message.usage.speed").Exists())

	delta := `{"type":"message_delta","delta":{"stop_reason":"end_turn"},"usage":{"output_tokens":16,"speed":"standard"}}`
	assert.False(t, gjson.Get(bedrockOverlayStreamEvent(delta, "message_delta", ""), "usage.speed").Exists())
}

func TestBedrockOverlayTopLevelKeyOrder(t *testing.T) {
	body := `{"model":"claude-sonnet-4-6","id":"msg_01ABC","type":"message","role":"assistant",` +
		`"content":[{"type":"text","text":"hi"}],"stop_reason":"end_turn","stop_sequence":null,` +
		`"usage":{"input_tokens":8,"output_tokens":10}}`
	result := bedrockOverlayBody([]byte(body), "")
	var keys []string
	gjson.GetBytes(result, "@this").ForEach(func(k, _ gjson.Result) bool {
		keys = append(keys, k.String())
		return true
	})
	assert.Equal(t, []string{
		"id", "type", "role", "container", "content", "model",
		"stop_reason", "stop_details", "stop_sequence", "usage",
	}, keys, "5-5 generation messages-format order; container and stop_details added as nulls")
	assert.Equal(t, gjson.Null, gjson.GetBytes(result, "container").Type, "container present as null")
	assert.True(t, strings.HasPrefix(gjson.GetBytes(result, "id").String(), "msg_bdrk_"))
}

func TestBedrockOverlayStripsReqID(t *testing.T) {
	body := `{"model":"claude-sonnet-4-6","id":"msg_01ABC","content":[{"type":"text","text":"hi"}],` +
		`"stop_reason":"end_turn","usage":{"input_tokens":8,"output_tokens":10},` +
		`"req_id":"req-1795676423213656529"}`
	result := bedrockOverlayBody([]byte(body), "")
	assert.False(t, gjson.GetBytes(result, "req_id").Exists(), "number-pool req_id must be stripped from the body")

	start := `{"type":"message_start","message":{"id":"msg_01ABC","content":[],` +
		`"stop_reason":null,"usage":{"input_tokens":8},"req_id":"req-1795676423213656529"}}`
	got := bedrockOverlayStreamEvent(start, "message_start", "")
	assert.False(t, gjson.Get(got, "message.req_id").Exists(), "stream message_start must drop message.req_id")
}

func TestBedrockOverlayMessageIDNewFormat(t *testing.T) {
	body := `{"id":"msg_01ABC","content":[{"type":"text","text":"hi"}],"usage":{"input_tokens":8,"output_tokens":10}}`
	result := bedrockOverlayBody([]byte(body), "")
	id := gjson.GetBytes(result, "id").String()
	assert.Regexp(t, `^msg_bdrk_[a-z0-9]{52}$`, id, "XJB-class new-generation message id")

	// Idempotent: an id already in the new format survives unchanged.
	again := bedrockOverlayBody(result, "")
	assert.Equal(t, id, gjson.GetBytes(again, "id").String())

	start := `{"type":"message_start","message":{"id":"msg_01ABC","usage":{"input_tokens":8}}}`
	got := bedrockOverlayStreamEvent(start, "message_start", "")
	assert.Regexp(t, `^msg_bdrk_[a-z0-9]{52}$`, gjson.Get(got, "message.id").String())

	// Old-format Bedrock ids from a Bedrock-upstream pool regenerate too;
	// tool ids keep the prefix-swap behaviour.
	old := `{"id":"msg_bdrk_01XyZ","content":[{"type":"tool_use","id":"toolu_01ABC","name":"f","input":{}}]}`
	swapped := bedrockOverlayBody([]byte(old), "")
	assert.Regexp(t, `^msg_bdrk_[a-z0-9]{52}$`, gjson.GetBytes(swapped, "id").String())
	assert.Equal(t, "toolu_bdrk_01ABC", gjson.GetBytes(swapped, "content.0.id").String())
}

func TestRejectBedrockIncompatibleParams(t *testing.T) {
	zero := uint(0)
	stream := true
	notStream := false
	for _, tc := range []struct {
		name    string
		req     *dto.ClaudeRequest
		rawBody string
		want    string
	}{
		{"inference_geo", &dto.ClaudeRequest{InferenceGeo: "us"}, "", "inference_geo: Extra inputs are not permitted"},
		{"speed", &dto.ClaudeRequest{Speed: json.RawMessage(`"fast"`)}, "", "speed: Extra inputs are not permitted"},
		{"service_tier", &dto.ClaudeRequest{ServiceTier: "priority"}, "", "The provided service tier is not supported for this model."},
		{"fallbacks raw-only", &dto.ClaudeRequest{}, `{"fallbacks":[{"model":"claude-haiku-4-5"}]}`, "fallbacks: Extra inputs are not permitted"},
		{"zero stream", &dto.ClaudeRequest{MaxTokens: &zero, Stream: &stream}, "", "stream cannot be true when max_tokens is 0"},
	} {
		apiErr := rejectBedrockIncompatibleParams(tc.req, []byte(tc.rawBody))
		require.NotNil(t, apiErr, tc.name)
		assert.Equal(t, http.StatusBadRequest, apiErr.StatusCode, tc.name)
		assert.Equal(t, tc.want, apiErr.Error(), tc.name)
	}
	// non-stream zero keeps the current one-token behaviour; clean passes.
	assert.Nil(t, rejectBedrockIncompatibleParams(&dto.ClaudeRequest{MaxTokens: &zero, Stream: &notStream}, nil))
	assert.Nil(t, rejectBedrockIncompatibleParams(&dto.ClaudeRequest{ServiceTier: "standard"}, nil))
	assert.Nil(t, rejectBedrockIncompatibleParams(&dto.ClaudeRequest{}, nil))
}

func TestWrapBedrockRequestErrorOperationName(t *testing.T) {
	inner := types.WithClaudeError(types.ClaudeError{
		Type: "invalid_request_error", Message: "stream cannot be true when max_tokens is 0",
	}, http.StatusBadRequest)
	streamed := wrapBedrockRequestError(inner, "InvokeModelWithResponseStream")
	assert.Contains(t, streamed.Error(),
		"operation error Bedrock Runtime: InvokeModelWithResponseStream, https response error StatusCode: 400")
	plain := wrapBedrockRequestError(inner, "InvokeModel")
	assert.Contains(t, plain.Error(),
		"operation error Bedrock Runtime: InvokeModel, https response error StatusCode: 400")
	streamOn := true
	assert.Equal(t, "InvokeModelWithResponseStream", bedrockRequestOperation(&dto.ClaudeRequest{Stream: &streamOn}))
	assert.Equal(t, "InvokeModel", bedrockRequestOperation(&dto.ClaudeRequest{}))
}

func TestWrapBedrockRequestErrorNoDoubleWrap(t *testing.T) {
	original := types.WithClaudeError(types.ClaudeError{Type: "invalid_request_error", Message: "temperature: range: 0..1"}, http.StatusBadRequest)
	wrapped := WrapBedrockRequestError(original)
	require.Contains(t, wrapped.Error(), "operation error Bedrock Runtime")
	require.Equal(t, 1, strings.Count(wrapped.Error(), "operation error Bedrock Runtime"))

	// Re-wrapping a ValidationException shell unwraps it to the clean
	// awsb-presented form instead of nesting a second shell.
	reWrapped := WrapBedrockRequestError(wrapped)
	assert.NotContains(t, reWrapped.Error(), "operation error Bedrock Runtime", "shell must not be nested")
	assert.Equal(t, "temperature: range: 0..1", reWrapped.Error())
	assert.Equal(t, "invalid_request_error", reWrapped.ToClaudeError().Type)
	assert.Equal(t, http.StatusBadRequest, reWrapped.StatusCode)

	// A shell whose exception is not ValidationException passes through
	// untouched: no live capture shows how the reference channel presents
	// the other classes, so they keep the shell.
	throttled := types.WithClaudeError(types.ClaudeError{
		Type:    "aws_invoke_error",
		Message: "InvokeModel: operation error Bedrock Runtime: InvokeModel, https response error StatusCode: 429, RequestID: *, ThrottlingException: Too many requests",
	}, http.StatusTooManyRequests)
	passed := WrapBedrockRequestError(throttled)
	assert.Equal(t, throttled.Error(), passed.Error())
	assert.Equal(t, 1, strings.Count(passed.Error(), "operation error Bedrock Runtime"))
}

func TestBedrockRequestValidation(t *testing.T) {
	imageRequest := func(mediaType string) *dto.ClaudeRequest {
		return &dto.ClaudeRequest{Messages: []dto.ClaudeMessage{{Role: "user", Content: []any{
			map[string]any{"type": "image", "source": map[string]any{"type": "base64", "media_type": mediaType, "data": "AQID"}},
		}}}}
	}
	for _, mt := range []string{"image/jpeg", "image/png", "image/gif", "image/webp"} {
		assert.Nil(t, rejectUnsupportedImageMediaTypes(imageRequest(mt)), mt)
	}
	apiErr := rejectUnsupportedImageMediaTypes(imageRequest("image/bmp"))
	require.NotNil(t, apiErr)
	assert.Equal(t, http.StatusBadRequest, apiErr.StatusCode)
	assert.Equal(t, "Image media_type must be JPEG, PNG, GIF, or WebP", apiErr.Error())

	toolRequest := func(toolType string) *dto.ClaudeRequest {
		return &dto.ClaudeRequest{Tools: []any{map[string]any{"type": toolType, "name": "t"}}}
	}
	assert.NotNil(t, rejectUnsupportedServerTools(toolRequest("web_search_20250305")))
	assert.NotNil(t, rejectUnsupportedServerTools(toolRequest("code_execution_20250825")))
	assert.NotNil(t, rejectUnsupportedServerTools(toolRequest("web_fetch_20250910")), "docs + LYQ reject web_fetch; XDM acceptance was a conversion-layer artifact")
	assert.NotNil(t, rejectUnsupportedServerTools(toolRequest("web_fetch_20260209")))
}

func TestRejectInvalidThinkingBudget(t *testing.T) {
	budget := 4096
	lowBudget := 1024
	max2048 := uint(2048)

	rejected := &dto.ClaudeRequest{
		Thinking:  &dto.Thinking{Type: "enabled", BudgetTokens: &budget},
		MaxTokens: &max2048,
	}
	apiErr := rejectInvalidThinkingBudget(rejected)
	require.NotNil(t, apiErr)
	assert.Equal(t, http.StatusBadRequest, apiErr.StatusCode)
	assert.Equal(t, "thinking: budget_tokens must be less than max_tokens", apiErr.Error())

	accepted := []*dto.ClaudeRequest{
		{Thinking: &dto.Thinking{Type: "enabled", BudgetTokens: &lowBudget}, MaxTokens: &max2048},
		{Thinking: &dto.Thinking{Type: "adaptive", BudgetTokens: &budget}, MaxTokens: &max2048},
		{Thinking: &dto.Thinking{Type: "enabled", BudgetTokens: &budget}},
		{MaxTokens: &max2048},
	}
	for _, req := range accepted {
		assert.Nil(t, rejectInvalidThinkingBudget(req))
	}
}

func TestBedrockOverlayUsageKeyRemoval(t *testing.T) {
	// Real Bedrock usage omits inference_geo / speed / iterations /
	// server_tool_use entirely, and carries output_tokens_details only when
	// thinking actually occurred.
	body := `{"id":"msg_bdrk_01x","usage":{"input_tokens":8,"output_tokens":16,` +
		`"inference_geo":"global","iterations":null,"server_tool_use":{"web_search_requests":0},` +
		`"speed":"standard","output_tokens_details":null,"service_tier":"standard"}}`
	result := bedrockOverlayBody([]byte(body), "")
	for _, key := range []string{"usage.inference_geo", "usage.iterations", "usage.server_tool_use", "usage.speed", "usage.output_tokens_details"} {
		assert.False(t, gjson.GetBytes(result, key).Exists(), key)
	}
	assert.Equal(t, "standard", gjson.GetBytes(result, "usage.service_tier").String(), "service_tier preserved")

	withThinking := `{"id":"msg_bdrk_01y","usage":{"input_tokens":8,"output_tokens":16,"output_tokens_details":{"thinking_tokens":42}}}`
	result = bedrockOverlayBody([]byte(withThinking), "")
	assert.EqualValues(t, 42, gjson.GetBytes(result, "usage.output_tokens_details.thinking_tokens").Int(), "real breakdown preserved")

	start := `{"type":"message_start","message":{"id":"msg_bdrk_01x","usage":{"input_tokens":8,` +
		`"inference_geo":"global","iterations":null,"server_tool_use":null,"output_tokens_details":null,"speed":"fast"}}}`
	streamed := bedrockOverlayStreamEvent(start, "message_start", "")
	for _, key := range []string{"message.usage.inference_geo", "message.usage.iterations", "message.usage.server_tool_use", "message.usage.output_tokens_details", "message.usage.speed"} {
		assert.False(t, gjson.Get(streamed, key).Exists(), key)
	}
	assert.True(t, gjson.Get(streamed, "message.usage.cache_creation").Exists(), "cache_creation nesting preserved")
}

func TestNormalizeContextManagementEchoForBedrock(t *testing.T) {
	// LYQ (verified real Bedrock) echoes context_management when the beta is
	// applied; the Bedrock path must pass it through instead of stripping.
	body := `{"content":[],"context_management":{"applied_edits":[{"type":"clear_tool_uses"}]},"usage":{"input_tokens":8,"output_tokens":16}}`
	result := normalizeClaudeBody([]byte(body), false, true)
	assert.True(t, gjson.GetBytes(result, "context_management.applied_edits").Exists())
	official := normalizeClaudeBody([]byte(body), false, false)
	assert.False(t, gjson.GetBytes(official, "context_management").Exists(), "still stripped in official format")

	start := `{"type":"message_start","message":{"model":"claude-sonnet-4-6","context_management":{"applied_edits":[{"type":"clear_thinking"}]},"usage":{"input_tokens":8,"output_tokens":1}}}`
	assert.True(t, gjson.Get(normalizeClaudeStreamEvent(start, "message_start", false, true), "message.context_management").Exists())
	delta := `{"type":"message_delta","context_management":{"applied_edits":[{"type":"clear_tool_uses"}]},"delta":{"stop_reason":"end_turn"},"usage":{"output_tokens":16}}`
	assert.True(t, gjson.Get(normalizeClaudeStreamEvent(delta, "message_delta", false, true), "context_management").Exists())

	// Empty envelopes (MAX emits them on every request, Bedrock references
	// do not) are stripped; only applied edits pass through.
	emptyBody := `{"content":[],"context_management":{"applied_edits":[]},"usage":{"input_tokens":8,"output_tokens":16}}`
	assert.False(t, gjson.GetBytes(normalizeClaudeBody([]byte(emptyBody), false, true), "context_management").Exists())
	emptyStart := `{"type":"message_start","message":{"context_management":{"applied_edits":[]},"usage":{"input_tokens":8}}}`
	assert.False(t, gjson.Get(normalizeClaudeStreamEvent(emptyStart, "message_start", false, true), "message.context_management").Exists())
	assert.True(t, gjson.Get(normalizeClaudeStreamEvent(`{"type":"message_start","message":{"context_management":{"applied_edits":[{"type":"clear_tool_uses"}]},"usage":{}}}`, "message_start", false, true), "message.context_management").Exists())
}

// The legacy normalizer trims this signature when no signature switch is on.
const thinkingSignature = "EowCCqgBCBIYAipAc3duPkzTaEMW0m7JPMbEOEl6zlsI41lphmevbb3tiLZ1C6CywRun1StpGA8ZJIhKFY0Lg9h8qcZdLa6dczh+QzIPY2xhdWRlLW9wdXMtNC02OABCCHRoaW5raW5nWiQ1MDgyMDQ1ZS1kM2ExLTQwYjctOWVkNi05ZDc3ZTQ1MzZlNGZyECoIT/gREtyJulZW+Otv/w+IAQGoAdjn5tUGsAECEgxPNYRGn4nCPdt85VkaDCO0ySHwRXcgRNUrryIwSaUw8dVd+sZg2Cm/QY3NX0rNklBnJ2DytxNqmWh9gKVmOnqIuxIh7hFoiJtmUTr5KhGNz2GMRRrGah8EIe8GxWchexgB"

func TestClaudeThinkingSignatureReplay(t *testing.T) {
	// The response path issues signatures when Redis is enabled; with no
	// client in unit tests that store write panics, so disable it here and
	// assert the pass-through behaviour instead.
	prev := common.RedisEnabled
	common.RedisEnabled = false
	defer func() { common.RedisEnabled = prev }()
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
	info.ChannelSetting.AWSBClaudeSignature = true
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
	prev := common.RedisEnabled
	common.RedisEnabled = false
	defer func() { common.RedisEnabled = prev }()
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/messages", nil)
	info := makeInfoWithToggles(true, false, false)
	info.RelayFormat = types.RelayFormatClaude
	info.ChannelSetting.AWSBClaudeSignature = true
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
	body := normalizeClaudeBody([]byte(`{"model":"unknown","content":`+content+`}`), true, false)
	assert.JSONEq(t, content, gjson.GetBytes(body, "content").Raw)
}

func TestClaudeSignatureChannelSettings(t *testing.T) {
	prev := common.RedisEnabled
	common.RedisEnabled = false
	defer func() { common.RedisEnabled = prev }()
	const content = `{"type":"thinking","thinking":"","signature":"` + thinkingSignature + `"}`
	body := []byte(`{"type":"message","role":"assistant","content":[` + content + `],"context_management":{}}`)
	for _, tc := range []struct {
		name, setting         string
		normalized, preserved bool
	}{
		{"legacy channel", `{"normalize_claude_body":true}`, true, false},
		{"force format alone", `{"force_claude_format":true}`, true, false},
		{"awsb alone", `{"awsb_claude_signature":true}`, false, true},
		{"force format with awsb alignment", `{"force_claude_format":true,"awsb_claude_signature":true}`, true, true},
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

// Fixture signatures captured from a MAX-shaped upstream, one per table
// tier: claude-sonnet-4-6 (field 14 profile), claude-opus-4-7 (field 15
// profile) and claude-opus-5 (field 15 plus the trailing field 24/27
// containers and a top-level field 1). Their inner bytes are opaque; only
// the parseable plaintext fields matter here.
const awsbFixtureSonnet46 = "ErYGCosBCBAYAipAnzuyVLW71jbHzGLs2QELA/7DmsKWdIkVQ4Xi8seYelBpEvz/HeIP54dMEj6HiESCRR6dC5+ia6g5jgFdOCSKlzIRY2xhdWRlLXNvbm5ldC00LTY4AEIIdGhpbmtpbmdaJDQ5ZWJmOWYwLWE3MmEtNDQ2MC04YWNjLWI2OGZlYmY1NzcwZBIMEH7Scq1O9V6ZFmvLGgwegyM4lQKxhF5pF6UiMDk4YHCcxJ2c+1ZYCzlxFNAHFMLAFWe7RDGxKxwjMkP93akHY9hINF9KmCk3sWm/CSrXBBT8OsCho3XcWF6xAK7kPcKdZh+vZYH2lg2sWVu9qkiIPrDpaAkGf25QFj7J2r/oF/y63FTG+MGbOBOlChghmh6qtlUhSjao3a+HGAB6iw4hHe+NRz7MH0p4fQcPO+30OBQ/ChhIQpG1gJ6HoUpdQOpT5Ux9VZ/zZdWv6Bkkp7IZKEsjGfKMfvm6LuTz3vly3PiOQII4OwY1XARG90VzEOQw+WTqpA5GZedNlKfMPg/gX+LteGvVpyXlKosVqM3bGDKKKekMfawODSWkQzwH4QoKyHxURbz6qeZbGhDRcteZqUjgQvpzjlfgCWGwJ0+I+vwRg42le/f/ZcOAsuUzmGnuXDRA95K8t76wP8mA6oXjEyrzPY/NWrDfA1/Mi3ho15rzfHLnHwEmq9Mp7Ez9njdOV6BhuKsRVJX0xyscOFUIf/e2m5UGVEwpK+ph3ugrZ6Xlyh7Ap+PHs2RZ9ZwhVseUfXJIlB4bFIqKoveSKhV5hjaxnJIW8Zx1MLmjn7lSEqYwpUInbpL8rQgb+NOcxaGFdsmxXQ3LmSBUsFSpV3FKfrNX4IWJt6Sj0Rxn8vvRuPqQi9yMLnNm6tKR/WPSzOxof5S7o6TzLdjWhQvfKOyODhKO+oQq/qtx5PEWrh32fH1VkfgKZqZRBWdQ6zPgfAjB676ux1iDkY2q6V3XU+7BgRSS0GT4zWoSiIMkAVrW3ZFVL01xBP57JohVGfbHgEvixXeaR1arxrbN0P7cbkd8RdbO8vyMFKGVdS2pLHmof05AAET32On8vh3fz0zIjWddRgNDrAO5GAE="

const awsbFixtureOpus47 = "EuYCCokBCBAYAipAFHkWczTfnKSK/O1EcaZ2SWVGFFr+i3BcNv9t0UOQuk5wSefVb10THS1mAY27BdHQHqHGWVv8AAWl1a1ZVcy7/DIPY2xhdWRlLW9wdXMtNC03OABCCHRoaW5raW5nWiRlZGZhMzA5YS0wMDk0LTQyYzctODhlMi02MGIwYzQ2ZmUyMTQSDPTIO/O2Uhn37PO11xoMrsmdDGFSFDhZfqF2IjAe0nw0AWz962NfZPG2JZpMrRh5VI4q0bXUeZv01cQQccPDrSPtHFivVmjvBOaO/BEqiQG4s6Z7u3G/9BtLESYiacqYNms76AqAVJ9zbN/0ebMVqXkC609XebFGzzjuP6YWDQ+BJupWm98LR8OanS/Q4vj4ViQfjfMPNflZFDBfo/giOMsYL3FDAsr+BzzfjLOGdL4YkXXrRkx+YfvCDMkjthUuu7qtkcUOZ4vs5ezFc4HQ070yTa97pUn6ZBgB"

const awsbFixtureOpus5 = "CAISjQIKhwEIEBgCKkCLKzJIQMJMQ3HbKP6cMhtUFwYi7tCOJ4QxZVhBI19UfpkW3Aq9gLobeQiB+8OhPookmH/pz/Y3QQTmJVLS9zqXMg1jbGF1ZGUtb3B1cy01OAFCCHRoaW5raW5nWiQxM2NjMTU1NS0zY2U4LTRiOWItYjgzZS1lM2I5NzFlOTgzNmESDHLzVoPyyGWta7m7NRoMC4NOXlarGYg04M9sIjCHg8IjSK1ihEqi4o4rEo28rKkB0Lf/SEAqV6I6erSDgZ9g4XKipu7X1Mgkq2zGofcqM1iL9B4Z+Tg1/Z1CY6fcNngdLC5GShKG2Dz2WpP+AyobgTyOxFrTsxVrrJ9uIZ7RJRXoKRgB"

// awsbTestStore is an in-memory replacement for the Redis seams.
type awsbTestStore map[string]string

func (s awsbTestStore) save(key, value string, _ time.Duration) error {
	s[key] = value
	return nil
}

func (s awsbTestStore) load(keys []string) ([]string, error) {
	out := make([]string, len(keys))
	for i, key := range keys {
		out[i] = s[key]
	}
	return out, nil
}

type awsbFailingStore struct{ writes int }

func (s *awsbFailingStore) save(string, string, time.Duration) error {
	s.writes++
	return assert.AnError
}

func (s *awsbFailingStore) load([]string) ([]string, error) {
	return nil, assert.AnError
}

// sigField is one parsed protobuf field at any level.
type sigField struct {
	varint uint64
	bytes  []byte
	text   string
}

// walkProtoFields decodes one protobuf message into a field-number-keyed map
// of the first occurrence of each field, ignoring others (repeated fields
// and unknown fields are simply not surfaced).
func walkProtoFields(t *testing.T, raw []byte) map[uint64]sigField {
	t.Helper()
	fields := make(map[uint64]sigField)
	pos := 0
	for pos < len(raw) {
		tag, n := binary.Uvarint(raw[pos:])
		require.Greater(t, n, 0)
		pos += n
		fieldNum, wireType := tag>>3, tag&0x7
		switch wireType {
		case 0:
			value, n := binary.Uvarint(raw[pos:])
			require.Greater(t, n, 0)
			pos += n
			if _, seen := fields[fieldNum]; !seen {
				fields[fieldNum] = sigField{varint: value}
			}
		case 2:
			length, n := binary.Uvarint(raw[pos:])
			require.Greater(t, n, 0)
			require.LessOrEqual(t, pos+n+int(length), len(raw))
			start := pos + n
			if _, seen := fields[fieldNum]; !seen {
				fields[fieldNum] = sigField{bytes: raw[start : start+int(length)]}
			}
			pos = start + int(length)
		case 1:
			pos += 8
		case 5:
			pos += 4
		default:
			t.Fatalf("unexpected wire type %d", wireType)
		}
	}
	return fields
}

// walkSignatureTop decodes the top level of a signature blob.
func walkSignatureTop(t *testing.T, raw []byte) map[string]sigField {
	t.Helper()
	out := make(map[string]sigField)
	for fieldNum, field := range walkProtoFields(t, raw) {
		out["f"+strconv.FormatUint(fieldNum, 10)] = field
	}
	return out
}

// walkSignatureInner decodes the message stored in top-level field 2.
func walkSignatureInner(t *testing.T, raw []byte) map[string]sigField {
	t.Helper()
	out := make(map[string]sigField)
	for fieldNum, field := range walkProtoFields(t, raw) {
		out["f"+strconv.FormatUint(fieldNum, 10)] = field
	}
	return out
}

// walkSignatureHeader decodes the plaintext header (inner field 1) and adds
// the text form of its length-delimited fields.
func walkSignatureHeader(t *testing.T, raw []byte) map[string]sigField {
	t.Helper()
	out := make(map[string]sigField)
	for fieldNum, field := range walkProtoFields(t, raw) {
		key := "f" + strconv.FormatUint(fieldNum, 10)
		if field.bytes != nil && fieldNum != 5 && fieldNum != 14 && fieldNum != 24 && fieldNum != 27 {
			field.text = string(field.bytes)
		}
		out[key] = field
	}
	return out
}

func TestAWSClaudeSignatureIssueAndRestore(t *testing.T) {
	now := time.Unix(1797385408, 0)
	tests := []struct {
		name         string
		fixture      string
		expectF6     string
		expectOuter1 bool
	}{
		{"sonnet-4-6", awsbFixtureSonnet46, "claude-sonnet-4-6", false},
		{"opus-4-7", awsbFixtureOpus47, "claude-opus-4-7", false},
		{"opus-5", awsbFixtureOpus5, "claude-honey", true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			store := awsbTestStore{}
			sigAWSBSave = store.save
			sigAWSBLoad = store.load
			defer func() {
				sigAWSBSave = common.RedisSet
				sigAWSBLoad = common.RedisMGet
			}()

			issued := issueClaudeSignature(tc.fixture, "", now, sigProfileAWSB, nil)
			require.NotEqual(t, tc.fixture, issued, "signature should be issued")

			raw, err := base64.StdEncoding.DecodeString(issued)
			require.NoError(t, err)
			fields := walkSignatureTop(t, raw)
			if tc.expectOuter1 {
				require.Contains(t, fields, "f1", "top-level field 1 present")
				assert.EqualValues(t, 2, fields["f1"].varint)
			} else {
				assert.NotContains(t, fields, "f1", "no top-level field 1")
			}
			require.Contains(t, fields, "f2")
			inner := walkSignatureInner(t, fields["f2"].bytes)
			require.Contains(t, inner, "f1")
			header := walkSignatureHeader(t, inner["f1"].bytes)
			assert.EqualValues(t, 36, header["f1"].varint, "live awsb header version (2026-12-24 captures)")
			assert.Equal(t, tc.expectF6, header["f6"].text, "header field 6 mapped")
			assert.Equal(t, awsBHeaderF11, header["f11"].text, "field 11 is the constant live-channel value")
			assert.Equal(t, "thinking", header["f8"].text)
			assert.Equal(t, headerF5Length, len(header["f5"].bytes), "field 5 keeps the 64-byte profile")
			// The trimmed fixtures carry no field 21, so the resolved time
			// is now and the fresh-age window backdates it 5-10 seconds;
			// copying a real issuance time is covered by
			// TestOfficialClaudeSignatureEdgeCases.
			assert.GreaterOrEqual(t, header["f21"].varint, uint64(now.Unix()-10))
			assert.LessOrEqual(t, header["f21"].varint, uint64(now.Unix()-5))
			// The 12-16-era field 14/17/22 group is gone from the live channel.
			for _, absent := range []string{"f14", "f17", "f22"} {
				assert.NotContains(t, header, absent)
			}
			switch tc.name {
			case "sonnet-4-6":
				assert.Equal(t, uprofHaiku45Sonnet46, header["f15"].text)
				assert.NotContains(t, header, "f24")
			case "opus-4-7":
				assert.Equal(t, uprofOpus47, header["f15"].text)
				assert.NotContains(t, header, "f24")
			case "opus-5":
				assert.Equal(t, uprofOpus5, header["f15"].text)
				assert.Equal(t, f24Series, header["f24"].bytes, "trailing config block from the 2026-12-24 captures")
				assert.Equal(t, f27Series, header["f27"].bytes, "trailing prefix-binding block from the 2026-12-24 captures")
			}
			// Size profile is preserved per field.
			orig, err := base64.StdEncoding.DecodeString(tc.fixture)
			require.NoError(t, err)
			origInner := walkSignatureInner(t, walkSignatureTop(t, orig)["f2"].bytes)
			assert.Equal(t, len(origInner["f2"].bytes), len(inner["f2"].bytes), "field 2 length kept")
			assert.Equal(t, len(origInner["f3"].bytes), len(inner["f3"].bytes), "field 3 length kept")
			assert.Equal(t, len(origInner["f4"].bytes), len(inner["f4"].bytes), "field 4 length kept")
			assert.Equal(t, len(origInner["f5"].bytes), len(inner["f5"].bytes), "payload length kept")

			// Restore path returns the exact original bytes.
			restored, _ := RestoreAWSClaudeSignatureIDs([]byte(`{"messages":[{"role":"assistant","content":[{"type":"thinking","thinking":"","signature":"` + issued + `"}]}]}`))
			back := gjson.GetBytes(restored, "messages.0.content.0.signature").String()
			assert.Equal(t, tc.fixture, back, "restore round-trips byte-for-byte")
		})
	}
}

func TestAWSClaudeSignaturePassthroughCases(t *testing.T) {
	now := time.Unix(1797385408, 0)
	store := awsbTestStore{}
	sigAWSBSave = store.save
	sigAWSBLoad = store.load
	defer func() {
		sigAWSBSave = common.RedisSet
		sigAWSBLoad = common.RedisMGet
	}()

	for _, tc := range []struct {
		name string
		sig  string
	}{
		{"not base64", "not-base64!!!"},
		{"truncated protobuf", "Cg=="},
		{"unknown model name", "CgIKAhoDCAE="},
	} {
		t.Run(tc.name, func(t *testing.T) {
			assert.Equal(t, tc.sig, issueClaudeSignature(tc.sig, "", now, sigProfileAWSB, nil))
		})
	}

	t.Run("no f6 header passes through", func(t *testing.T) {
		// 18-byte bare header: f1=20,f2=1,f3=2,f7=1,f8=thinking inside f2,
		// with body fields 2/3/4/5 and outer f3.
		raw := []byte{0x12, 0x1c, 0x0a, 0x0c, 0x08, 0x14, 0x10, 0x01, 0x18, 0x02, 0x38, 0x01, 0x42, 0x08, 't', 'h', 'i', 'n', 'k', 'i', 'n', 'g', 0x12, 0x04, 1, 2, 3, 4, 0x12, 0x04, 5, 6, 7, 8, 0x18, 0x01}
		sig := base64.StdEncoding.EncodeToString(raw)
		assert.Equal(t, sig, issueClaudeSignature(sig, "", now, sigProfileAWSB, nil))
	})

	t.Run("store failure keeps original", func(t *testing.T) {
		failing := &awsbFailingStore{}
		sigAWSBSave = failing.save
		defer func() { sigAWSBSave = store.save }()
		issued := issueClaudeSignature(awsbFixtureOpus47, "", now, sigProfileAWSB, nil)
		assert.Equal(t, awsbFixtureOpus47, issued)
		assert.Equal(t, 1, failing.writes)
	})

	t.Run("restore miss keeps issued form", func(t *testing.T) {
		restored, _ := RestoreAWSClaudeSignatureIDs([]byte(`{"messages":[{"content":[{"type":"thinking","signature":"AQIDBA=="}]}]}`))
		assert.Equal(t, "AQIDBA==", gjson.GetBytes(restored, "messages.0.content.0.signature").String())
	})

	t.Run("redis disabled short-circuits restore", func(t *testing.T) {
		prev := common.RedisEnabled
		common.RedisEnabled = false
		defer func() { common.RedisEnabled = prev }()
		restored, _ := RestoreAWSClaudeSignatureIDs([]byte(`{"messages":[]}`))
		assert.JSONEq(t, `{"messages":[]}`, string(restored))
	})
}

func TestAWSClaudeSignatureField5Randomized(t *testing.T) {
	now := time.Unix(1797385408, 0)
	store := awsbTestStore{}
	sigAWSBSave = store.save
	sigAWSBLoad = store.load
	defer func() {
		sigAWSBSave = common.RedisSet
		sigAWSBLoad = common.RedisMGet
	}()

	headerF5Of := func(issued string) []byte {
		raw, err := base64.StdEncoding.DecodeString(issued)
		require.NoError(t, err)
		inner := walkSignatureInner(t, walkSignatureTop(t, raw)["f2"].bytes)
		return walkSignatureHeader(t, inner["f1"].bytes)["f5"].bytes
	}
	first := issueClaudeSignature(awsbFixtureSonnet46, "", now, sigProfileAWSB, nil)
	second := issueClaudeSignature(awsbFixtureSonnet46, "", now, sigProfileAWSB, nil)
	require.NotEqual(t, first, second)
	assert.NotEqual(t, headerF5Of(first), headerF5Of(second),
		"live awsb randomizes the 64-byte header field 5 per request (12-16 R1/R2 and the 2026-12-24 rounds all differ)")
}

func TestBedrockOverlayUsageKeyOrder(t *testing.T) {
	// Gateway rewrite order in, live Bedrock order out (awsb captures
	// 2026-12-24): output counters follow input_tokens and the synthesized
	// nested objects close the usage object.
	body := `{"id":"msg_bdrk_01x","usage":{"input_tokens":8,"cache_creation_input_tokens":0,` +
		`"cache_read_input_tokens":0,"output_tokens":16,"output_tokens_details":{"thinking_tokens":4},` +
		`"service_tier":"standard"}}`
	result := bedrockOverlayBody([]byte(body), "")
	var keys []string
	gjson.GetBytes(result, "usage").ForEach(func(k, _ gjson.Result) bool {
		keys = append(keys, k.String())
		return true
	})
	assert.Equal(t, bedrockUsageKeyOrder, keys)

	start := `{"type":"message_start","message":{"id":"msg_bdrk_01x","usage":{"service_tier":"standard","input_tokens":8,"cache_read_input_tokens":0}}}`
	got := bedrockOverlayStreamEvent(start, "message_start", "")
	var streamKeys []string
	gjson.Get(got, "message.usage").ForEach(func(k, _ gjson.Result) bool {
		streamKeys = append(streamKeys, k.String())
		return true
	})
	assert.Equal(t, []string{"input_tokens", "cache_read_input_tokens", "cache_creation", "service_tier"}, streamKeys,
		"absent counters stay absent; present keys take the native order")
}

func TestBedrockOverlayModelEcho(t *testing.T) {
	body := `{"id":"msg_bdrk_01x","model":"claude-haiku-4-5","usage":{"input_tokens":1,"output_tokens":2}}`
	result := bedrockOverlayBody([]byte(body), "claude-haiku-4-5-20251001")
	assert.Equal(t, "claude-haiku-4-5-20251001", gjson.GetBytes(result, "model").String(),
		"live Bedrock echoes the request name; the gateway model mapping must not leak")

	same := bedrockOverlayBody([]byte(body), "claude-haiku-4-5")
	assert.Equal(t, "claude-haiku-4-5", gjson.GetBytes(same, "model").String())

	untouched := bedrockOverlayBody([]byte(body), "")
	assert.Equal(t, "claude-haiku-4-5", gjson.GetBytes(untouched, "model").String(), "empty origin keeps the upstream name")

	start := `{"type":"message_start","message":{"id":"msg_bdrk_01x","model":"claude-haiku-4-5","usage":{"input_tokens":1}}}`
	got := bedrockOverlayStreamEvent(start, "message_start", "claude-haiku-4-5-20251001")
	assert.Equal(t, "claude-haiku-4-5-20251001", gjson.Get(got, "message.model").String())
}

func TestAWSClaudeSignatureStreamEvent(t *testing.T) {
	store := awsbTestStore{}
	sigAWSBSave = store.save
	sigAWSBLoad = store.load
	defer func() {
		sigAWSBSave = common.RedisSet
		sigAWSBLoad = common.RedisMGet
	}()
	now := time.Unix(1797385408, 0)

	issued := issueClaudeStreamSignature(`{"type":"content_block_delta","index":0,"delta":{"type":"signature_delta","signature":"`+awsbFixtureOpus47+`"}}`, "", now, sigProfileAWSB, nil)
	require.NotEqual(t, awsbFixtureOpus47, issued)
	restored, _ := RestoreAWSClaudeSignatureIDs([]byte(`{"messages":[{"content":[{"type":"thinking","signature":"` + gjson.Get(issued, "delta.signature").String() + `"}]}]}`))
	assert.Equal(t, awsbFixtureOpus47, gjson.GetBytes(restored, "messages.0.content.0.signature").String())

	untouched := issueClaudeStreamSignature(`{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"hi"}}`, "", now, sigProfileAWSB, nil)
	assert.JSONEq(t, `{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"hi"}}`, untouched)
}

func TestAWSClaudeSignatureMultipleBlocks(t *testing.T) {
	store := awsbTestStore{}
	sigAWSBSave = store.save
	sigAWSBLoad = store.load
	defer func() {
		sigAWSBSave = common.RedisSet
		sigAWSBLoad = common.RedisMGet
	}()
	now := time.Unix(1797385408, 0)

	body := []byte(`{"content":[{"type":"thinking","signature":"` + awsbFixtureSonnet46 + `"},{"type":"text","text":"hi"},{"type":"thinking","signature":"` + awsbFixtureOpus5 + `"}]}`)
	issued := issueClaudeBodySignatures(body, "", now, sigProfileAWSB, nil)
	first := gjson.GetBytes(issued, "content.0.signature").String()
	second := gjson.GetBytes(issued, "content.2.signature").String()
	require.NotEqual(t, awsbFixtureSonnet46, first)
	require.NotEqual(t, awsbFixtureOpus5, second)
	require.NotEqual(t, first, second)

	restored, _ := RestoreAWSClaudeSignatureIDs([]byte(`{"messages":[{"content":[{"type":"thinking","signature":"` + first + `"},{"type":"thinking","signature":"` + second + `"}]}]}`))
	assert.Equal(t, awsbFixtureSonnet46, gjson.GetBytes(restored, "messages.0.content.0.signature").String())
	assert.Equal(t, awsbFixtureOpus5, gjson.GetBytes(restored, "messages.0.content.1.signature").String())
}

func TestAWSClaudeSignatureHandlerMount(t *testing.T) {
	store := awsbTestStore{}
	sigAWSBSave = store.save
	sigAWSBLoad = store.load
	defer func() {
		sigAWSBSave = common.RedisSet
		sigAWSBLoad = common.RedisMGet
	}()
	prev := common.RedisEnabled
	common.RedisEnabled = true
	defer func() { common.RedisEnabled = prev }()

	body := []byte(`{"type":"message","role":"assistant","model":"claude-sonnet-4-6","content":[{"type":"thinking","thinking":"","signature":"` + awsbFixtureSonnet46 + `"}],"stop_reason":"end_turn"}`)
	for _, tc := range []struct {
		name    string
		setting string
		issued  bool
	}{
		{"awsb off", `{"normalize_claude_body":true}`, false},
		{"awsb on", `{"normalize_claude_body":true,"awsb_claude_signature":true}`, true},
		{"official on", `{"normalize_claude_body":true,"official_claude_signature":true}`, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(w)
			c.Request = httptest.NewRequest(http.MethodPost, "/v1/messages", nil)
			info := &relaycommon.RelayInfo{RelayFormat: types.RelayFormatClaude, ChannelMeta: &relaycommon.ChannelMeta{}}
			require.NoError(t, common.UnmarshalJsonStr(tc.setting, &info.ChannelSetting))
			require.Nil(t, HandleClaudeResponseData(c, info, &ClaudeResponseInfo{}, nil, body))
			sig := gjson.GetBytes(w.Body.Bytes(), "content.0.signature").String()
			require.NotEmpty(t, sig)
			assert.Equal(t, tc.issued, sig != awsbFixtureSonnet46)
			if tc.name == "official on" {
				dec, err := base64.StdEncoding.DecodeString(sig)
				require.NoError(t, err)
				header := walkSignatureHeader(t, walkSignatureInner(t, walkSignatureTop(t, dec)["f2"].bytes)["f1"].bytes)
				assert.EqualValues(t, 36, header["f1"].varint, "official mount issues the official header shape")
			}
			if tc.issued {
				restored, _ := RestoreAWSClaudeSignatureIDs([]byte(`{"messages":[{"content":[{"type":"thinking","signature":"` + sig + `"}]}]}`))
				assert.Equal(t, awsbFixtureSonnet46, gjson.GetBytes(restored, "messages.0.content.0.signature").String())
			}
		})
	}
}

// TestOfficialClaudeSignatureIssueAndRestore covers the official
// first-party issuer: header shape per the official capture (field 1 = 36,
// no field 2, a UUID field 11, the model-name container field 19, and none
// of the Bedrock-only fields), a preserved size profile, and byte-exact
// restore through the shared Redis mapping.
func TestOfficialClaudeSignatureIssueAndRestore(t *testing.T) {
	now := time.Unix(1797385408, 0)
	tests := []struct {
		name     string
		fixture  string
		expectF6 string
		expectF7 uint64
		// viper3 extension expectations: the envelope type number (0 = no
		// top-level field 1), the field 10 codename and the field 24/27
		// extension segments.
		expectOuterF1 uint64
		expectF10     string
		expectF24F27  bool
	}{
		{"sonnet-4-6", awsbFixtureSonnet46, "claude-sonnet-4-6", 0, 0, "", false},
		{"opus-4-7", awsbFixtureOpus47, "claude-opus-4-7", 0, 0, "", false},
		{"opus-5", awsbFixtureOpus5, "claude-opus-5", 1, 2, "MYCRO_MODEL_HEDGEHOG", true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			store := awsbTestStore{}
			sigAWSBSave = store.save
			sigAWSBLoad = store.load
			defer func() {
				sigAWSBSave = common.RedisSet
				sigAWSBLoad = common.RedisMGet
			}()

			issued := issueClaudeSignature(tc.fixture, "", now, sigProfileOfficial, nil)
			require.NotEqual(t, tc.fixture, issued, "signature should be issued")

			raw, err := base64.StdEncoding.DecodeString(issued)
			require.NoError(t, err)
			top := walkSignatureTop(t, raw)
			if tc.expectOuterF1 == 0 {
				assert.NotContains(t, top, "f1", "no top-level field 1")
			} else {
				assert.EqualValues(t, tc.expectOuterF1, top["f1"].varint, "viper3 envelope type number")
			}
			require.Contains(t, top, "f2")
			assert.EqualValues(t, 1, top["f3"].varint)
			inner := walkSignatureInner(t, top["f2"].bytes)
			require.Contains(t, inner, "f1")
			header := walkSignatureHeader(t, inner["f1"].bytes)
			assert.EqualValues(t, 36, header["f1"].varint, "official field 1 is 36")
			assert.NotContains(t, header, "f2", "official header has no field 2")
			assert.EqualValues(t, 2, header["f3"].varint)
			assert.Equal(t, tc.expectF6, header["f6"].text, "header field 6 mapped")
			assert.EqualValues(t, tc.expectF7, header["f7"].varint)
			assert.Equal(t, "thinking", header["f8"].text)
			assert.Equal(t, officialSignatureOrgUUID, header["f11"].text, "field 11 is the fixed organization UUID, as in genuine first-party captures")
			require.Contains(t, header, "f19", "official header carries the model-name container")
			f19 := walkProtoFields(t, header["f19"].bytes)
			assert.Equal(t, tc.expectF6, string(f19[1].bytes), "field 19 repeats the model name")
			// The trimmed fixtures carry no field 21, so the resolved time
			// is now and the fresh-age window backdates it 5-10 seconds;
			// copying a real issuance time is covered by
			// TestOfficialClaudeSignatureEdgeCases.
			assert.GreaterOrEqual(t, header["f21"].varint, uint64(now.Unix()-10))
			assert.LessOrEqual(t, header["f21"].varint, uint64(now.Unix()-5))
			for _, absent := range []string{"f14", "f15", "f17", "f22", "f28"} {
				assert.NotContains(t, header, absent, "official header omits "+absent)
			}
			if tc.expectF10 == "" {
				assert.NotContains(t, header, "f10", "no codename field")
			} else {
				assert.Equal(t, tc.expectF10, header["f10"].text, "field 10 carries the viper3 codename")
			}
			if tc.expectF24F27 {
				assert.Equal(t, officialF24, header["f24"].bytes, "field 24 is the viper3 config block")
				assert.Equal(t, officialF27, header["f27"].bytes, "field 27 is the viper3 prefix-binding block")
			} else {
				assert.NotContains(t, header, "f24", "no extension segment")
				assert.NotContains(t, header, "f27", "no extension segment")
			}

			// Size profile is preserved per field.
			orig, err := base64.StdEncoding.DecodeString(tc.fixture)
			require.NoError(t, err)
			origInner := walkSignatureInner(t, walkSignatureTop(t, orig)["f2"].bytes)
			assert.Equal(t, len(origInner["f2"].bytes), len(inner["f2"].bytes), "field 2 length kept")
			assert.Equal(t, len(origInner["f3"].bytes), len(inner["f3"].bytes), "field 3 length kept")
			assert.Equal(t, len(origInner["f4"].bytes), len(inner["f4"].bytes), "field 4 length kept")
			assert.Equal(t, len(origInner["f5"].bytes), len(inner["f5"].bytes), "payload length kept")
			// Header field 5 copies the original header's field 5 bytes.
			origHeader := walkSignatureHeader(t, origInner["f1"].bytes)
			if orig5, ok := origHeader["f5"]; ok {
				require.Contains(t, header, "f5")
				assert.Equal(t, orig5.bytes, header["f5"].bytes, "header field 5 copies the original")
			} else {
				assert.NotContains(t, header, "f5")
			}

			// Restore path returns the exact original bytes.
			restored, _ := RestoreAWSClaudeSignatureIDs([]byte(`{"messages":[{"role":"assistant","content":[{"type":"thinking","thinking":"","signature":"` + issued + `"}]}]}`))
			back := gjson.GetBytes(restored, "messages.0.content.0.signature").String()
			assert.Equal(t, tc.fixture, back, "restore round-trips byte-for-byte")
		})
	}
}

func TestOfficialClaudeSignatureEdgeCases(t *testing.T) {
	now := time.Unix(1797385408, 0)
	store := awsbTestStore{}
	sigAWSBSave = store.save
	sigAWSBLoad = store.load
	defer func() {
		sigAWSBSave = common.RedisSet
		sigAWSBLoad = common.RedisMGet
	}()

	t.Run("header without field 5 issues without one", func(t *testing.T) {
		// Valid parseable signature whose header lacks field 5: f6 model
		// name for a table entry, no f5, plus the required body fields.
		header := appendInt(nil, 1, 20)
		header = appendInt(header, 3, 2)
		header = appendString(header, 6, "claude-opus-4-7")
		header = appendString(header, 8, "thinking")
		inner := appendLenDelim(nil, 1, header)
		inner = appendLenDelim(inner, 2, []byte{1, 2, 3, 4})
		inner = appendLenDelim(inner, 3, []byte{5, 6, 7, 8})
		inner = appendLenDelim(inner, 4, []byte{9, 10, 11, 12})
		inner = appendLenDelim(inner, 5, []byte{13, 14, 15, 16})
		raw := appendLenDelim(nil, 2, inner)
		raw = appendInt(raw, 3, 1)
		sig := base64.StdEncoding.EncodeToString(raw)
		issued := issueClaudeSignature(sig, "", now, sigProfileOfficial, nil)
		require.NotEqual(t, sig, issued)
		dec, err := base64.StdEncoding.DecodeString(issued)
		require.NoError(t, err)
		headerFields := walkSignatureHeader(t, walkSignatureInner(t, walkSignatureTop(t, dec)["f2"].bytes)["f1"].bytes)
		assert.NotContains(t, headerFields, "f5", "no original field 5, none issued")
		assert.Equal(t, "claude-opus-4-7", headerFields["f6"].text)
	})

	t.Run("unknown model name passes through", func(t *testing.T) {
		sig := "CgIKAhoDCAE="
		assert.Equal(t, sig, issueClaudeSignature(sig, "", now, sigProfileOfficial, nil))
	})

	t.Run("field 21 copies plausible original and falls back otherwise", func(t *testing.T) {
		build := func(f21 *int64) string {
			header := appendInt(nil, 1, 20)
			header = appendInt(header, 3, 2)
			header = appendString(header, 6, "claude-opus-4-7")
			header = appendString(header, 8, "thinking")
			if f21 != nil {
				header = appendInt(header, 21, uint64(*f21))
			}
			inner := appendLenDelim(nil, 1, header)
			inner = appendLenDelim(inner, 2, []byte{1, 2, 3, 4})
			inner = appendLenDelim(inner, 3, []byte{5, 6, 7, 8})
			inner = appendLenDelim(inner, 4, []byte{9, 10, 11, 12})
			inner = appendLenDelim(inner, 5, []byte{13, 14, 15, 16})
			raw := appendLenDelim(nil, 2, inner)
			raw = appendInt(raw, 3, 1)
			return base64.StdEncoding.EncodeToString(raw)
		}
		issuedF21Of := func(sig string) uint64 {
			t.Helper()
			issued := issueClaudeSignature(sig, "", now, sigProfileOfficial, nil)
			require.NotEqual(t, sig, issued)
			raw, err := base64.StdEncoding.DecodeString(issued)
			require.NoError(t, err)
			header := walkSignatureHeader(t, walkSignatureInner(t, walkSignatureTop(t, raw)["f2"].bytes)["f1"].bytes)
			return header["f21"].varint
		}
		inWindow := func(v uint64) bool {
			return v >= uint64(now.Unix()-f21FreshAgeMaxSeconds) && v <= uint64(now.Unix()-f21FreshAgeMinSeconds)
		}
		plausible := now.Unix() - 42
		assert.EqualValues(t, plausible, issuedF21Of(build(&plausible)), "plausible original issuance time is copied")
		assert.True(t, inWindow(issuedF21Of(build(nil))), "missing field 21 lands in the fresh-age window")
		fresh := now.Unix() - 2
		assert.True(t, inWindow(issuedF21Of(build(&fresh))), "a near-zero-age copy is backdated into the window")
		future := now.Unix() + 86400
		assert.True(t, inWindow(issuedF21Of(build(&future))), "far-future field 21 lands in the window")
		stale := now.Unix() - 86400*30
		assert.True(t, inWindow(issuedF21Of(build(&stale))), "far-past field 21 lands in the window")
	})

	t.Run("store failure keeps original", func(t *testing.T) {
		failing := &awsbFailingStore{}
		sigAWSBSave = failing.save
		defer func() { sigAWSBSave = store.save }()
		issued := issueClaudeSignature(awsbFixtureOpus47, "", now, sigProfileOfficial, nil)
		assert.Equal(t, awsbFixtureOpus47, issued)
		assert.Equal(t, 1, failing.writes)
	})
}

// TestOfficialClaudeSignatureCompactModels covers the 5-5 series and the
// fable models: the 2026-12-23 captures sign them in the compact envelope -
// top-level field 1 = 4 (the CAQS prefix) and a header of fields 1 (=36),
// 3, 7 and 8, plus the field 2 flag on the Bedrock side. Both profiles
// issue their compact shape whatever layout the original carries (older
// partitions send a compact header, the e7b3c94d partition a full one);
// unlisted models keep passing through.
func TestOfficialClaudeSignatureCompactModels(t *testing.T) {
	now := time.Unix(1797385408, 0)
	store := awsbTestStore{}
	sigAWSBSave = store.save
	sigAWSBLoad = store.load
	defer func() {
		sigAWSBSave = common.RedisSet
		sigAWSBLoad = common.RedisMGet
	}()

	// A capture-shaped compact signature: outer field 1 = 4, header
	// f1=20/f3=2/f7=1/f8=thinking, body fields 12/12/48 and a 96-byte
	// payload.
	header := appendInt(nil, 1, 20)
	header = appendInt(header, 3, 2)
	header = appendInt(header, 7, 1)
	header = appendString(header, 8, "thinking")
	inner := appendLenDelim(nil, 1, header)
	inner = appendLenDelim(inner, 2, randBytes(12))
	inner = appendLenDelim(inner, 3, randBytes(12))
	inner = appendLenDelim(inner, 4, randBytes(48))
	inner = appendLenDelim(inner, 5, randBytes(96))
	raw := appendInt(nil, 1, 4)
	raw = appendLenDelim(raw, 2, inner)
	raw = appendInt(raw, 3, 1)
	sig := base64.StdEncoding.EncodeToString(raw)

	assertCompactShape := func(t *testing.T, issued string) map[string]sigField {
		t.Helper()
		assert.True(t, strings.HasPrefix(issued, "CAQS"), "compact envelope starts with the CAQS prefix")
		dec, err := base64.StdEncoding.DecodeString(issued)
		require.NoError(t, err)
		top := walkSignatureTop(t, dec)
		assert.EqualValues(t, 4, top["f1"].varint, "top-level envelope type is 4")
		assert.EqualValues(t, 1, top["f3"].varint)
		innerF := walkSignatureInner(t, top["f2"].bytes)
		issuedHeader := walkSignatureHeader(t, innerF["f1"].bytes)
		assert.EqualValues(t, 36, issuedHeader["f1"].varint, "compact header version is 36")
		assert.EqualValues(t, 2, issuedHeader["f3"].varint)
		assert.EqualValues(t, 1, issuedHeader["f7"].varint)
		assert.Equal(t, "thinking", issuedHeader["f8"].text)
		for _, absent := range []string{"f2", "f5", "f6", "f10", "f11", "f19", "f21", "f24", "f27", "f28"} {
			assert.NotContains(t, issuedHeader, absent, "compact header omits "+absent)
		}
		return innerF
	}

	for _, model := range []string{"claude-opus-5-5", "claude-sonnet-5-5", "claude-opus-5-6", "claude-sonnet-5-6", "claude-haiku-5-5", "claude-fable-5-1", "claude-fable-5-2"} {
		t.Run("official issues compact for "+model, func(t *testing.T) {
			issued := issueClaudeSignature(sig, model, now, sigProfileOfficial, nil)
			require.NotEqual(t, sig, issued, "listed compact model is issued")

			innerF := assertCompactShape(t, issued)
			// Size profile is preserved per field.
			origInner := walkSignatureInner(t, walkSignatureTop(t, raw)["f2"].bytes)
			for _, fname := range []string{"f2", "f3", "f4", "f5"} {
				assert.Equal(t, len(origInner[fname].bytes), len(innerF[fname].bytes), "body field length kept")
			}

			restored, _ := RestoreAWSClaudeSignatureIDs([]byte(`{"messages":[{"role":"assistant","content":[{"type":"thinking","thinking":"","signature":"` + issued + `"}]}]}`))
			assert.Equal(t, sig, gjson.GetBytes(restored, "messages.0.content.0.signature").String(), "restore round-trips byte-for-byte")
		})
	}

	t.Run("full original of a compact model issues compact", func(t *testing.T) {
		// The e7b3c94d partition sends full headers for the 5-5 series;
		// the issued shape follows the viper3 reference either way.
		issued := issueClaudeSignature(awsbFixtureOpus5, "claude-opus-5-5", now, sigProfileOfficial, nil)
		require.NotEqual(t, awsbFixtureOpus5, issued)
		assertCompactShape(t, issued)

		restored, _ := RestoreAWSClaudeSignatureIDs([]byte(`{"messages":[{"role":"assistant","content":[{"type":"thinking","thinking":"","signature":"` + issued + `"}]}]}`))
		assert.Equal(t, awsbFixtureOpus5, gjson.GetBytes(restored, "messages.0.content.0.signature").String(), "restore round-trips byte-for-byte")
	})

	t.Run("awsb profile issues the Bedrock compact shape", func(t *testing.T) {
		// The 2026-12-23 awsb/lyy captures sign the 5-5 series in the compact
		// envelope with the header field 2 flag the first-party captures omit.
		issued := issueClaudeSignature(sig, "claude-opus-5-5", now, sigProfileAWSB, nil)
		require.NotEqual(t, sig, issued, "listed compact model is issued under the AWSB profile")
		assert.True(t, strings.HasPrefix(issued, "CAQS"), "compact envelope starts with the CAQS prefix")
		dec, err := base64.StdEncoding.DecodeString(issued)
		require.NoError(t, err)
		top := walkSignatureTop(t, dec)
		assert.EqualValues(t, 4, top["f1"].varint, "top-level envelope type is 4")
		assert.EqualValues(t, 1, top["f3"].varint)
		innerF := walkSignatureInner(t, top["f2"].bytes)
		issuedHeader := walkSignatureHeader(t, innerF["f1"].bytes)
		assert.EqualValues(t, 36, issuedHeader["f1"].varint, "compact header version is 36")
		assert.EqualValues(t, 1, issuedHeader["f2"].varint, "Bedrock compact header carries the field 2 flag")
		assert.EqualValues(t, 2, issuedHeader["f3"].varint)
		assert.EqualValues(t, 1, issuedHeader["f7"].varint)
		assert.Equal(t, "thinking", issuedHeader["f8"].text)
		for _, absent := range []string{"f5", "f6", "f10", "f11", "f19", "f21", "f24", "f27", "f28"} {
			assert.NotContains(t, issuedHeader, absent, "Bedrock compact header omits "+absent)
		}

		restored, _ := RestoreAWSClaudeSignatureIDs([]byte(`{"messages":[{"role":"assistant","content":[{"type":"thinking","thinking":"","signature":"` + issued + `"}]}]}`))
		assert.Equal(t, sig, gjson.GetBytes(restored, "messages.0.content.0.signature").String(), "restore round-trips byte-for-byte")
	})

	t.Run("unlisted model passes through", func(t *testing.T) {
		assert.Equal(t, sig, issueClaudeSignature(sig, "claude-mystery-9", now, sigProfileOfficial, nil))
		assert.Equal(t, sig, issueClaudeSignature(sig, "", now, sigProfileOfficial, nil))
	})
}

// TestOfficialClaudeSignatureViperExtensions covers the full-header
// extension fields the viper3 reference shows for models the trimmed
// fixtures do not include: field 28 on opus-4-6 and the field 24/27
// extension segments on sonnet-5 (which carries no envelope type number).
func TestOfficialClaudeSignatureViperExtensions(t *testing.T) {
	now := time.Unix(1797385408, 0)
	store := awsbTestStore{}
	sigAWSBSave = store.save
	sigAWSBLoad = store.load
	defer func() {
		sigAWSBSave = common.RedisSet
		sigAWSBLoad = common.RedisMGet
	}()

	buildOriginal := func(model string) string {
		header := appendInt(nil, 1, 36)
		header = appendInt(header, 3, 2)
		header = appendLenDelim(header, 5, randBytes(64))
		header = appendString(header, 6, model)
		header = appendString(header, 8, "thinking")
		inner := appendLenDelim(nil, 1, header)
		inner = appendLenDelim(inner, 2, randBytes(12))
		inner = appendLenDelim(inner, 3, randBytes(12))
		inner = appendLenDelim(inner, 4, randBytes(48))
		inner = appendLenDelim(inner, 5, randBytes(96))
		raw := appendLenDelim(nil, 2, inner)
		raw = appendInt(raw, 3, 1)
		return base64.StdEncoding.EncodeToString(raw)
	}

	for _, tc := range []struct {
		model        string
		expectF24F27 bool
		expectF28    bool
	}{
		{"claude-opus-4-6", false, true},
		{"claude-sonnet-5", true, false},
	} {
		t.Run(tc.model, func(t *testing.T) {
			original := buildOriginal(tc.model)
			issued := issueClaudeSignature(original, "", now, sigProfileOfficial, nil)
			require.NotEqual(t, original, issued)

			dec, err := base64.StdEncoding.DecodeString(issued)
			require.NoError(t, err)
			top := walkSignatureTop(t, dec)
			assert.NotContains(t, top, "f1", "these models carry no envelope type number")
			header := walkSignatureHeader(t, walkSignatureInner(t, top["f2"].bytes)["f1"].bytes)
			assert.NotContains(t, header, "f10", "only opus-5 carries the codename field")
			if tc.expectF24F27 {
				assert.Equal(t, officialF24, header["f24"].bytes, "field 24 is the viper3 config block")
				assert.Equal(t, officialF27, header["f27"].bytes, "field 27 is the viper3 prefix-binding block")
			} else {
				assert.NotContains(t, header, "f24")
				assert.NotContains(t, header, "f27")
			}
			if tc.expectF28 {
				assert.EqualValues(t, 1, header["f28"].varint, "field 28 is the viper3 flag")
			} else {
				assert.NotContains(t, header, "f28")
			}

			restored, _ := RestoreAWSClaudeSignatureIDs([]byte(`{"messages":[{"role":"assistant","content":[{"type":"thinking","thinking":"","signature":"` + issued + `"}]}]}`))
			assert.Equal(t, original, gjson.GetBytes(restored, "messages.0.content.0.signature").String(), "restore round-trips byte-for-byte")
		})
	}

	t.Run("claude-fable-5 native shape issues the viper3 reference", func(t *testing.T) {
		// The live 5000 upstream passes fable-5 through in its native
		// shape: CAIS envelope, header version 16, a per-signature random
		// nonce in field 11, and no f19/f21/f24/f27. The official issuer
		// rebuilds it as the viper3 reference: version 36, the fixed
		// organization UUID, and the full extension set.
		header := appendInt(nil, 1, 16)
		header = appendInt(header, 3, 2)
		f5 := randBytes(64)
		header = appendLenDelim(header, 5, f5)
		header = appendString(header, 6, "claude-fable-5")
		header = appendInt(header, 7, 1)
		header = appendString(header, 8, "thinking")
		header = appendString(header, 11, "11e040ff-1cf2-4b2a-9ce3-5a3af1c9941c")
		inner := appendLenDelim(nil, 1, header)
		inner = appendLenDelim(inner, 2, randBytes(12))
		inner = appendLenDelim(inner, 3, randBytes(12))
		inner = appendLenDelim(inner, 4, randBytes(48))
		inner = appendLenDelim(inner, 5, randBytes(96))
		raw := appendInt(nil, 1, 2)
		raw = appendLenDelim(raw, 2, inner)
		raw = appendInt(raw, 3, 1)
		original := base64.StdEncoding.EncodeToString(raw)

		issued := issueClaudeSignature(original, "", now, sigProfileOfficial, nil)
		require.NotEqual(t, original, issued)
		assert.True(t, strings.HasPrefix(issued, "CAIS"), "fable-5 keeps the CAIS envelope")

		dec, err := base64.StdEncoding.DecodeString(issued)
		require.NoError(t, err)
		top := walkSignatureTop(t, dec)
		assert.EqualValues(t, 2, top["f1"].varint, "top-level envelope type is 2")
		issuedHeader := walkSignatureHeader(t, walkSignatureInner(t, top["f2"].bytes)["f1"].bytes)
		assert.EqualValues(t, 36, issuedHeader["f1"].varint, "native version 16 becomes the reference version 36")
		assert.EqualValues(t, 2, issuedHeader["f3"].varint)
		assert.Equal(t, f5, issuedHeader["f5"].bytes, "field 5 copies the original")
		assert.Equal(t, "claude-fable-5", issuedHeader["f6"].text)
		assert.EqualValues(t, 1, issuedHeader["f7"].varint)
		assert.Equal(t, "thinking", issuedHeader["f8"].text)
		assert.NotContains(t, issuedHeader, "f10", "only opus-5 carries the codename field")
		assert.Equal(t, officialSignatureOrgUUID, issuedHeader["f11"].text, "the native per-signature nonce becomes the fixed organization UUID")
		require.Contains(t, issuedHeader, "f19")
		f19 := walkProtoFields(t, issuedHeader["f19"].bytes)
		assert.Equal(t, "claude-fable-5", string(f19[1].bytes), "field 19 repeats the model name")
		assert.GreaterOrEqual(t, issuedHeader["f21"].varint, uint64(now.Unix()-10), "no original field 21 lands in the fresh-age window")
		assert.LessOrEqual(t, issuedHeader["f21"].varint, uint64(now.Unix()-5))
		assert.Equal(t, officialF24, issuedHeader["f24"].bytes)
		assert.Equal(t, officialF27, issuedHeader["f27"].bytes)
		assert.NotContains(t, issuedHeader, "f28")

		restored, _ := RestoreAWSClaudeSignatureIDs([]byte(`{"messages":[{"role":"assistant","content":[{"type":"thinking","thinking":"","signature":"` + issued + `"}]}]}`))
		assert.Equal(t, original, gjson.GetBytes(restored, "messages.0.content.0.signature").String(), "restore round-trips byte-for-byte")
	})

	t.Run("table model with a compact original issues full by served name", func(t *testing.T) {
		// The model-name fallback: a header without field 6 still signs
		// when the served model names a table entry.
		header := appendInt(nil, 1, 20)
		header = appendInt(header, 3, 2)
		header = appendInt(header, 7, 1)
		header = appendString(header, 8, "thinking")
		inner := appendLenDelim(nil, 1, header)
		inner = appendLenDelim(inner, 2, randBytes(12))
		inner = appendLenDelim(inner, 3, randBytes(12))
		inner = appendLenDelim(inner, 4, randBytes(48))
		inner = appendLenDelim(inner, 5, randBytes(96))
		raw := appendInt(nil, 1, 4)
		raw = appendLenDelim(raw, 2, inner)
		raw = appendInt(raw, 3, 1)
		original := base64.StdEncoding.EncodeToString(raw)

		issued := issueClaudeSignature(original, "claude-opus-4-7", now, sigProfileOfficial, nil)
		require.NotEqual(t, original, issued)

		dec, err := base64.StdEncoding.DecodeString(issued)
		require.NoError(t, err)
		top := walkSignatureTop(t, dec)
		assert.NotContains(t, top, "f1", "opus-4-7 carries no envelope type number")
		issuedHeader := walkSignatureHeader(t, walkSignatureInner(t, top["f2"].bytes)["f1"].bytes)
		assert.EqualValues(t, 36, issuedHeader["f1"].varint)
		assert.Equal(t, "claude-opus-4-7", issuedHeader["f6"].text, "field 6 names the served model")
		assert.EqualValues(t, 0, issuedHeader["f7"].varint, "field 7 comes from the table entry")
		assert.NotContains(t, issuedHeader, "f5", "compact originals carry no digest to copy")
		for _, absent := range []string{"f24", "f27", "f28"} {
			assert.NotContains(t, issuedHeader, absent)
		}

		restored, _ := RestoreAWSClaudeSignatureIDs([]byte(`{"messages":[{"role":"assistant","content":[{"type":"thinking","thinking":"","signature":"` + issued + `"}]}]}`))
		assert.Equal(t, original, gjson.GetBytes(restored, "messages.0.content.0.signature").String(), "restore round-trips byte-for-byte")
	})
}

func TestSignatureProfileSelection(t *testing.T) {
	prev := common.RedisEnabled
	defer func() { common.RedisEnabled = prev }()
	tests := []struct {
		name     string
		redis    bool
		setting  string
		expected sigProfile
	}{
		{"redis disabled", false, `{"official_claude_signature":true}`, sigProfileNone},
		{"official wins over awsb on legacy data", true, `{"official_claude_signature":true,"awsb_claude_signature":true}`, sigProfileOfficial},
		{"awsb selected", true, `{"awsb_claude_signature":true}`, sigProfileAWSB},
		{"official selected", true, `{"official_claude_signature":true}`, sigProfileOfficial},
		{"none set", true, `{}`, sigProfileNone},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			common.RedisEnabled = tc.redis
			info := &relaycommon.RelayInfo{ChannelMeta: &relaycommon.ChannelMeta{}}
			require.NoError(t, common.UnmarshalJsonStr(tc.setting, &info.ChannelSetting))
			assert.Equal(t, tc.expected, signatureProfile(info))
		})
	}
	t.Run("nil info", func(t *testing.T) {
		common.RedisEnabled = true
		assert.Equal(t, sigProfileNone, signatureProfile(nil))
	})
}

// flipSignatureByte flips one low bit of the decoded signature at offset
// and re-encodes it, mirroring the third-party verifier's tamper probes.
func flipSignatureByte(t *testing.T, sig string, offset int) string {
	t.Helper()
	raw, err := base64.StdEncoding.DecodeString(sig)
	require.NoError(t, err)
	require.Less(t, offset, len(raw))
	raw[offset] ^= 0x01
	return base64.StdEncoding.EncodeToString(raw)
}

// thinkingReplayBody builds a Claude request body replaying the given
// signatures as assistant thinking blocks. Base64 text is JSON-safe, so the
// signatures are inlined without escaping.
func thinkingReplayBody(sigs ...string) []byte {
	var sb strings.Builder
	sb.WriteString(`{"messages":[{"role":"assistant","content":[`)
	for i, s := range sigs {
		if i > 0 {
			sb.WriteByte(',')
		}
		sb.WriteString(`{"type":"thinking","thinking":"","signature":"` + s + `"}`)
	}
	sb.WriteString(`]}]}`)
	return []byte(sb.String())
}

// TestClaudeSignatureOriginTagRejection covers the gateway origin tags
// embedded in issued signatures: with a configured secret, a replayed
// issued form that misses the Redis mapping is rejected whenever either tag
// still verifies (a single-byte edit invalidates at most one tag), while
// native signatures, unparseable bytes and untagged forms keep passing
// through untouched.
func TestClaudeSignatureOriginTagRejection(t *testing.T) {
	now := time.Unix(1797385408, 0)
	store := awsbTestStore{}
	sigAWSBSave = store.save
	sigAWSBLoad = store.load
	defer func() {
		sigAWSBSave = common.RedisSet
		sigAWSBLoad = common.RedisMGet
	}()

	for _, tc := range []struct {
		name    string
		profile sigProfile
	}{
		{"awsb", sigProfileAWSB},
		{"official", sigProfileOfficial},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("CLAUDE_SIG_ORIGIN_SECRET", "origin-test-secret")
			issued := issueClaudeSignature(awsbFixtureSonnet46, "", now, tc.profile, nil)
			require.NotEqual(t, awsbFixtureSonnet46, issued)
			raw, err := base64.StdEncoding.DecodeString(issued)
			require.NoError(t, err)
			parts, ok := parseSignatureParts(raw)
			require.True(t, ok)
			headerStart := bytes.Index(raw, parts.headerRaw)
			require.NotEqual(t, -1, headerStart)
			tag2Start := parts.payloadEnd - originTagLength
			middleStart := parts.payloadStart + originTagLength + originBindLength
			mid := middleStart + (tag2Start-middleStart)/2

			t.Run("intact issued form still restores", func(t *testing.T) {
				restored, stats := RestoreAWSClaudeSignatureIDs(thinkingReplayBody(issued))
				assert.Equal(t, 1, stats.Restored)
				assert.Zero(t, stats.Rejected)
				assert.Empty(t, stats.RejectedPath)
				assert.Equal(t, awsbFixtureSonnet46, gjson.GetBytes(restored, "messages.0.content.0.signature").String())
			})

			for _, flip := range []struct {
				name   string
				offset int
			}{
				{"payload middle", mid},
				{"tag2 slot", tag2Start + 3},
				{"tag1 slot", parts.payloadStart + 3},
				{"bind slot", parts.payloadStart + originTagLength + 3},
				{"header model name", headerStart + bytes.Index(parts.headerRaw, []byte("claude-sonnet-4-6"))},
				{"header last byte", headerStart + len(parts.headerRaw) - 1},
			} {
				t.Run("tampered "+flip.name+" rejected", func(t *testing.T) {
					tampered := flipSignatureByte(t, issued, flip.offset)
					restored, stats := RestoreAWSClaudeSignatureIDs(thinkingReplayBody(tampered))
					assert.Equal(t, 1, stats.Rejected)
					assert.Equal(t, "messages.0.content.0", stats.RejectedPath)
					assert.Equal(t, tampered, gjson.GetBytes(restored, "messages.0.content.0.signature").String(), "rejected body is not modified")
				})
			}

			t.Run("unparseable outer byte passes through", func(t *testing.T) {
				broken := flipSignatureByte(t, issued, 0)
				restored, stats := RestoreAWSClaudeSignatureIDs(thinkingReplayBody(broken))
				assert.Zero(t, stats.Rejected)
				assert.Equal(t, 1, stats.Passthrough)
				assert.Equal(t, broken, gjson.GetBytes(restored, "messages.0.content.0.signature").String())
			})
		})
	}

	t.Run("native signature passes through", func(t *testing.T) {
		t.Setenv("CLAUDE_SIG_ORIGIN_SECRET", "origin-test-secret")
		restored, stats := RestoreAWSClaudeSignatureIDs(thinkingReplayBody(awsbFixtureSonnet46))
		assert.Zero(t, stats.Rejected)
		assert.Equal(t, 1, stats.Passthrough)
		assert.Equal(t, awsbFixtureSonnet46, gjson.GetBytes(restored, "messages.0.content.0.signature").String())
	})

	t.Run("expired issued form rejected with first path reported", func(t *testing.T) {
		t.Setenv("CLAUDE_SIG_ORIGIN_SECRET", "origin-test-secret")
		issued := issueClaudeSignature(awsbFixtureSonnet46, "", now, sigProfileOfficial, nil)
		require.NotEqual(t, awsbFixtureSonnet46, issued)
		sigAWSBLoad = awsbTestStore{}.load
		defer func() { sigAWSBLoad = store.load }()
		restored, stats := RestoreAWSClaudeSignatureIDs(thinkingReplayBody(awsbFixtureOpus47, issued))
		assert.Equal(t, 1, stats.Passthrough, "native block passes through")
		assert.Equal(t, 1, stats.Rejected)
		assert.Equal(t, "messages.0.content.1", stats.RejectedPath)
		assert.Equal(t, issued, gjson.GetBytes(restored, "messages.0.content.1.signature").String())
	})

	t.Run("without secret issued forms stay untagged and lenient", func(t *testing.T) {
		t.Setenv("CLAUDE_SIG_ORIGIN_SECRET", "")
		issued := issueClaudeSignature(awsbFixtureOpus47, "", now, sigProfileAWSB, nil)
		require.NotEqual(t, awsbFixtureOpus47, issued)
		raw, err := base64.StdEncoding.DecodeString(issued)
		require.NoError(t, err)
		parts, ok := parseSignatureParts(raw)
		require.True(t, ok)
		tampered := flipSignatureByte(t, issued, parts.payloadStart+originTagLength+1)
		restored, stats := RestoreAWSClaudeSignatureIDs(thinkingReplayBody(tampered))
		assert.Zero(t, stats.Rejected)
		assert.Equal(t, 1, stats.Passthrough)
		assert.Equal(t, tampered, gjson.GetBytes(restored, "messages.0.content.0.signature").String())
	})

	t.Run("rotated secret still recognizes old tags", func(t *testing.T) {
		t.Setenv("CLAUDE_SIG_ORIGIN_SECRET", "rot-old")
		issued := issueClaudeSignature(awsbFixtureSonnet46, "", now, sigProfileOfficial, nil)
		require.NotEqual(t, awsbFixtureSonnet46, issued)
		t.Setenv("CLAUDE_SIG_ORIGIN_SECRET", "rot-new, rot-old")
		sigAWSBLoad = awsbTestStore{}.load
		defer func() { sigAWSBLoad = store.load }()
		_, stats := RestoreAWSClaudeSignatureIDs(thinkingReplayBody(issued))
		assert.Equal(t, 1, stats.Rejected)
	})
}

// TestClaudeSignaturePrefixBinding covers the conversation-prefix binding:
// issued forms embed an HMAC of the canonical prefix digest, replays under
// an unmodified prefix restore even when the client switches the system
// representation, moves cache control markers or changes tools and sampling
// parameters, and a replay under a modified prefix is rejected with the
// bound-to-conversation reason even though the Redis mapping hits.
func TestClaudeSignaturePrefixBinding(t *testing.T) {
	now := time.Unix(1797385408, 0)
	store := awsbTestStore{}
	sigAWSBSave = store.save
	sigAWSBLoad = store.load
	defer func() {
		sigAWSBSave = common.RedisSet
		sigAWSBLoad = common.RedisMGet
	}()
	t.Setenv("CLAUDE_SIG_ORIGIN_SECRET", "origin-test-secret")

	const firstUser = "Solve 12+13 step by step."
	issueRequest := []byte(`{"system":"You are careful.","tools":[{"name":"calc"}],"max_tokens":999,"messages":[{"role":"user","content":[{"type":"text","text":"` + firstUser + `","cache_control":{"type":"ephemeral"}}]}]}`)
	digest := SignaturePrefixDigest(issueRequest, -1)
	require.Len(t, digest, 32)
	issued := issueClaudeSignature(awsbFixtureSonnet46, "", now, sigProfileOfficial, digest)
	require.NotEqual(t, awsbFixtureSonnet46, issued)

	// replay builds a continuation whose representation is noisy: block-form
	// system with a cache marker, changed tools and changed max_tokens.
	replay := func(prefixText, sig string) []byte {
		return []byte(`{"system":[{"type":"text","text":"You are careful.","cache_control":{"type":"ephemeral"}}],"tools":[{"name":"calc"},{"name":"extra"}],"max_tokens":500,"messages":[` +
			`{"role":"user","content":[{"type":"text","text":"` + prefixText + `"}]},` +
			`{"role":"assistant","content":[{"type":"thinking","thinking":"","signature":"` + sig + `"},{"type":"text","text":"25"}]},` +
			`{"role":"user","content":"What was the answer?"}]}`)
	}

	t.Run("unmodified prefix restores despite representation noise", func(t *testing.T) {
		restored, stats := RestoreAWSClaudeSignatureIDs(replay(firstUser, issued))
		assert.Zero(t, stats.Rejected)
		assert.Equal(t, 1, stats.Restored)
		assert.Equal(t, awsbFixtureSonnet46, gjson.GetBytes(restored, "messages.1.content.0.signature").String())
	})

	t.Run("modified prefix rejected as bound on mapping hit", func(t *testing.T) {
		restored, stats := RestoreAWSClaudeSignatureIDs(replay("Solve 13+13 step by step.", issued))
		assert.Equal(t, 1, stats.Rejected)
		assert.Equal(t, 1, stats.RejectedBound)
		assert.True(t, stats.RejectedIsBound)
		assert.Equal(t, "messages.1.content.0", stats.RejectedPath)
		assert.Equal(t, issued, gjson.GetBytes(restored, "messages.1.content.0.signature").String(), "rejected body is not modified")
	})

	t.Run("prefix signatures do not affect the digest", func(t *testing.T) {
		replayWithOld := func(oldSig, latest string) []byte {
			return []byte(`{"system":"You are careful.","messages":[` +
				`{"role":"user","content":[{"type":"text","text":"` + firstUser + `"}]},` +
				`{"role":"assistant","content":[{"type":"thinking","thinking":"","signature":"` + oldSig + `"}]},` +
				`{"role":"assistant","content":[{"type":"thinking","thinking":"","signature":"` + latest + `"}]},` +
				`{"role":"user","content":"go on"}]}`)
		}
		prefixDigest := SignaturePrefixDigest(replayWithOld("Zm9ybS1vbmU=", issued), 2)
		assert.Equal(t, prefixDigest, SignaturePrefixDigest(replayWithOld("Zm9ybS10d28=", issued), 2),
			"the excluded signature field must not change the prefix digest")
		bound := issueClaudeSignature(awsbFixtureOpus47, "", now, sigProfileOfficial, prefixDigest)
		require.NotEqual(t, awsbFixtureOpus47, bound)
		for _, old := range []string{"Zm9ybS1vbmU=", "Zm9ybS10d28="} {
			restored, stats := RestoreAWSClaudeSignatureIDs(replayWithOld(old, bound))
			assert.Zero(t, stats.Rejected)
			assert.Equal(t, 1, stats.Restored, "the bound form restores under either prefix signature variant")
			assert.Equal(t, awsbFixtureOpus47, gjson.GetBytes(restored, "messages.2.content.0.signature").String())
		}
	})

	t.Run("canonical digest ignores representation noise only", func(t *testing.T) {
		base := `{"system":"S","tools":[{"name":"a"}],"max_tokens":10,"messages":[{"role":"user","content":"hi"}]}`
		noisy := `{"system":[{"type":"text","text":"S","cache_control":{"type":"ephemeral"}}],"tools":[{"name":"a"},{"name":"b"}],"max_tokens":99,"temperature":0.5,"messages":[{"role":"user","content":[{"type":"text","text":"hi","cache_control":{"type":"ephemeral"}}]}]}`
		assert.Equal(t, SignaturePrefixDigest([]byte(base), -1), SignaturePrefixDigest([]byte(noisy), -1))
		changed := `{"system":"S","messages":[{"role":"user","content":"hi!"}]}`
		assert.NotEqual(t, SignaturePrefixDigest([]byte(base), -1), SignaturePrefixDigest([]byte(changed), -1))
		assert.NotEqual(t, SignaturePrefixDigest([]byte(base), -1), SignaturePrefixDigest([]byte(base), 0))
	})

	t.Run("binding disabled or missing digest keeps replays lenient", func(t *testing.T) {
		plain := issueClaudeSignature(awsbFixtureOpus47, "", now, sigProfileOfficial, nil)
		require.NotEqual(t, awsbFixtureOpus47, plain)
		t.Setenv("CLAUDE_SIG_PREFIX_BINDING", "false")
		unbound := issueClaudeSignature(awsbFixtureSonnet46, "", now, sigProfileOfficial, digest)
		require.NotEqual(t, awsbFixtureSonnet46, unbound)
		for _, tc := range []struct {
			name string
			sig  string
		}{
			{"form issued without digest", plain},
			{"form issued while disabled", unbound},
			{"bound form while check disabled", issued},
		} {
			t.Run(tc.name, func(t *testing.T) {
				restored, stats := RestoreAWSClaudeSignatureIDs(replay("Solve 99+99 step by step.", tc.sig))
				assert.Zero(t, stats.Rejected)
				assert.Equal(t, 1, stats.Restored)
				assert.NotEmpty(t, gjson.GetBytes(restored, "messages.1.content.0.signature").String())
			})
		}
	})
}

// TestOfficialClaudeMessageIDRewrite covers the dedicated switch: the
// response message id is rewritten into the official time-sortable shape on
// both the non-streaming body and the streaming message_start event, while
// normalization alone leaves the upstream id untouched.
func TestOfficialClaudeMessageIDRewrite(t *testing.T) {
	idPattern := regexp.MustCompile(`^msg_01[0-9A-Za-z]{22}$`)
	const upstreamID = "msg_01RnDmJunk0000000000AAAA"

	t.Run("generator shape and ordering", func(t *testing.T) {
		anchor := time.Unix(messageIDRefUnix, 0)
		first := generateClaudeMessageId(anchor)
		assert.Regexp(t, idPattern, first)
		assert.True(t, strings.HasPrefix(first, "msg_011CiBB"), "the anchor window matches the ground-truth captures")
		sibling := generateClaudeMessageId(anchor.Add(time.Minute))
		assert.Equal(t, first[:11], sibling[:11], "ids within one time unit share the prefix")
		assert.NotEqual(t, first, sibling, "the random tails differ")
		later := generateClaudeMessageId(time.Unix(messageIDRefUnix+messageIDUnitSecs*186, 0))
		assert.Greater(t, later[:11], first[:11], "ids advance with the clock (two-day drift observed in independent samples)")
		clamped := generateClaudeMessageId(anchor.Add(-90 * 24 * time.Hour))
		assert.True(t, strings.HasPrefix(clamped, "msg_011CiBB"), "a clock behind the anchor clamps to it")
	})

	newInfo := func(t *testing.T, setting string) *relaycommon.RelayInfo {
		t.Helper()
		info := &relaycommon.RelayInfo{RelayFormat: types.RelayFormatClaude, ChannelMeta: &relaycommon.ChannelMeta{}}
		require.NoError(t, common.UnmarshalJsonStr(setting, &info.ChannelSetting))
		return info
	}
	newContext := func() (*gin.Context, *httptest.ResponseRecorder) {
		w := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(w)
		c.Request = httptest.NewRequest(http.MethodPost, "/v1/messages", nil)
		return c, w
	}
	body := []byte(`{"type":"message","role":"assistant","id":"` + upstreamID + `","model":"claude-sonnet-4-6","content":[{"type":"text","text":"hi"}],"stop_reason":"end_turn"}`)

	t.Run("non-stream body id rewritten only with the switch", func(t *testing.T) {
		c, w := newContext()
		require.Nil(t, HandleClaudeResponseData(c, newInfo(t, `{"official_claude_message_id":true}`), &ClaudeResponseInfo{}, nil, body))
		got := gjson.GetBytes(w.Body.Bytes(), "id").String()
		assert.Regexp(t, idPattern, got)
		assert.NotEqual(t, upstreamID, got)

		c2, w2 := newContext()
		require.Nil(t, HandleClaudeResponseData(c2, newInfo(t, `{"normalize_claude_body":true}`), &ClaudeResponseInfo{}, nil, body))
		assert.Equal(t, upstreamID, gjson.GetBytes(w2.Body.Bytes(), "id").String(), "normalization alone leaves the id alone")
	})

	t.Run("stream message_start id rewritten", func(t *testing.T) {
		c, w := newContext()
		state := &ClaudeResponseInfo{Usage: &dto.Usage{}}
		start := `{"type":"message_start","message":{"type":"message","role":"assistant","id":"` + upstreamID + `","model":"claude-sonnet-4-6","content":[],"usage":{"input_tokens":1,"output_tokens":0}}}`
		require.Nil(t, HandleStreamResponseData(c, newInfo(t, `{"official_claude_message_id":true}`), state, start))
		var got string
		for line := range strings.SplitSeq(w.Body.String(), "\n") {
			if data, ok := strings.CutPrefix(line, "data: "); ok {
				got = gjson.Get(data, "message.id").String()
			}
		}
		require.NotEmpty(t, got)
		assert.Regexp(t, idPattern, got)

		c2, w2 := newContext()
		require.Nil(t, HandleStreamResponseData(c2, newInfo(t, `{}`), &ClaudeResponseInfo{Usage: &dto.Usage{}}, start))
		for line := range strings.SplitSeq(w2.Body.String(), "\n") {
			if data, ok := strings.CutPrefix(line, "data: "); ok {
				assert.Equal(t, upstreamID, gjson.Get(data, "message.id").String())
			}
		}
	})
}

func TestNormalizeClaudeStreamEvent_SignatureDeltaPreserved(t *testing.T) {
	// Signatures pass through unchanged: stripping broke multi-turn replay
	// against MAX ("Invalid signature in thinking block").
	maxSig := "EowCCqgBCBIYAipAc3duPkzTaEMW0m7JPMbEOEl6zlsI41lphmevbb3tiLZ1C6CywRun1StpGA8ZJIhKFY0Lg9h8qcZdLa6dczh+QzIPY2xhdWRlLW9wdXMtNC02OABCCHRoaW5raW5nWiQ1MDgyMDQ1ZS1kM2ExLTQwYjctOWVkNi05ZDc3ZTQ1MzZlNGZyECoIT/gREtyJulZW+Otv/w+IAQGoAdjn5tUGsAECEgxPNYRGn4nCPdt85VkaDCO0ySHwRXcgRNUrryIwSaUw8dVd+sZg2Cm/QY3NX0rNklBnJ2DytxNqmWh9gKVmOnqIuxIh7hFoiJtmUTr5KhGNz2GMRRrGah8EIe8GxWchexgB"
	input := `{"type":"content_block_delta","index":0,"delta":{"type":"signature_delta","signature":"` + maxSig + `"}}`

	result := normalizeClaudeStreamEvent(input, "content_block_delta", false, true)

	assert.Equal(t, maxSig, gjson.Get(result, "delta.signature").String())
}

func TestNormalizeClaudeBody_ThinkingSignaturePreserved(t *testing.T) {
	maxSig := "EowCCqgBCBIYAipAc3duPkzTaEMW0m7JPMbEOEl6zlsI41lphmevbb3tiLZ1C6CywRun1StpGA8ZJIhKFY0Lg9h8qcZdLa6dczh+QzIPY2xhdWRlLW9wdXMtNC02OABCCHRoaW5raW5nWiQ1MDgyMDQ1ZS1kM2ExLTQwYjctOWVkNi05ZDc3ZTQ1MzZlNGZyECoIT/gREtyJulZW+Otv/w+IAQGoAdjn5tUGsAECEgxPNYRGn4nCPdt85VkaDCO0ySHwRXcgRNUrryIwSaUw8dVd+sZg2Cm/QY3NX0rNklBnJ2DytxNqmWh9gKVmOnqIuxIh7hFoiJtmUTr5KhGNz2GMRRrGah8EIe8GxWchexgB"
	input := `{"model":"claude-opus-4-6","content":[{"type":"thinking","thinking":"5","signature":"` + maxSig + `"},{"type":"text","text":"hello"}],"usage":{"input_tokens":8,"output_tokens":16}}`

	result := normalizeClaudeBody([]byte(input), false, true)

	assert.Equal(t, maxSig, gjson.GetBytes(result, "content.0.signature").String())
	assert.Equal(t, "text", gjson.GetBytes(result, "content.1.type").String(), "text block preserved")
}

func TestNormalizeClaudeBody_SafeguardResultsRemoved(t *testing.T) {
	input := `{"content":[],"safeguard_results":[],"usage":{"input_tokens":8,"output_tokens":16}}`
	result := normalizeClaudeBody([]byte(input), false, false)
	assert.False(t, gjson.GetBytes(result, "safeguard_results").Exists())

	start := `{"type":"message_start","message":{"safeguard_results":[],"usage":{"input_tokens":8}}}`
	assert.False(t, gjson.Get(normalizeClaudeStreamEvent(start, "message_start", false, false), "message.safeguard_results").Exists())

	delta := `{"type":"message_delta","delta":{"stop_reason":"end_turn","safeguard_results":[]},"usage":{"output_tokens":16}}`
	assert.False(t, gjson.Get(normalizeClaudeStreamEvent(delta, "message_delta", false, false), "delta.safeguard_results").Exists())
}
