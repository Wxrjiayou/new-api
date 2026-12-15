package claude

import (
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/QuantumNous/new-api/common"
	relaycommon "github.com/QuantumNous/new-api/relay/common"
	"github.com/QuantumNous/new-api/relaykit/dto"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func TestRestoreSignatureIDs_WithoutRedisPassesThrough(t *testing.T) {
	prevEnabled, prevLoad := common.RedisEnabled, signatureIDLoad
	common.RedisEnabled = false
	signatureIDLoad = common.RedisMGet
	t.Cleanup(func() {
		common.RedisEnabled = prevEnabled
		signatureIDLoad = prevLoad
	})

	// Field 11 is present, so restore would look up a mapping. Without Redis the
	// lookup must short-circuit rather than dereference the nil client.
	sig := buildThinkingSignature(t, testSigIDOriginal)
	request := []byte(`{"messages":[{"role":"assistant","content":[{"type":"thinking","signature":"` + sig + `"}]}]}`)

	require.NotPanics(t, func() {
		assert.Equal(t, string(request), string(RestoreSignatureIDs(&relaycommon.RelayInfo{}, request)))
	})
}

func TestNormalizeClaudeBody_Full(t *testing.T) {
	input := `{"model":"claude-sonnet-4-6","id":"msg_abc","type":"message","role":"assistant","content":[{"type":"text","text":"Hi"}],"stop_reason":"end_turn","stop_sequence":null,"stop_details":null,"usage":{"input_tokens":8,"cache_creation_input_tokens":0,"cache_read_input_tokens":0,"cache_creation":{"ephemeral_5m_input_tokens":0,"ephemeral_1h_input_tokens":0},"output_tokens":16,"service_tier":"standard","inference_geo":"not_available","iterations":[{"input_tokens":8,"output_tokens":16}]},"input_transformations":[],"diagnostics":null,"context_management":{"applied_edits":[]}}`

	result := normalizeClaudeBody([]byte(input))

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

	result := normalizeClaudeBody([]byte(input))

	assert.Equal(t, "global", gjson.GetBytes(result, "usage.inference_geo").String())
	assert.True(t, gjson.GetBytes(result, "container").Exists())
	assert.Equal(t, gjson.Null, gjson.GetBytes(result, "container").Type)
	require.False(t, gjson.GetBytes(result, "context_management").Exists())
}

func TestNormalizeClaudeBody_NoIterationsNoContextMgmt(t *testing.T) {
	input := `{"usage":{"input_tokens":8,"output_tokens":16,"service_tier":"standard","inference_geo":"not_available"}}`

	result := normalizeClaudeBody([]byte(input))

	assert.Equal(t, "global", gjson.GetBytes(result, "usage.inference_geo").String())
	assert.True(t, gjson.GetBytes(result, "container").Exists())
}

func TestNormalizeClaudeStreamEvent_MessageStart(t *testing.T) {
	input := `{"type":"message_start","message":{"model":"claude-sonnet-4-6","id":"msg_abc","type":"message","role":"assistant","content":[],"stop_reason":null,"stop_details":null,"usage":{"input_tokens":8,"cache_creation_input_tokens":0,"cache_read_input_tokens":0,"cache_creation":{"ephemeral_5m_input_tokens":0,"ephemeral_1h_input_tokens":0},"output_tokens":1,"service_tier":"standard","inference_geo":"not_available"},"input_transformations":[],"diagnostics":null}}`

	result := normalizeClaudeStreamEvent(input, "message_start")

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

	result := normalizeClaudeStreamEvent(input, "message_start")

	require.False(t, gjson.Get(result, "message.context_management").Exists())
	assert.Equal(t, "global", gjson.Get(result, "message.usage.inference_geo").String())
	assert.True(t, gjson.Get(result, "message.container").Exists())
}

func TestNormalizeClaudeStreamEvent_MessageDelta(t *testing.T) {
	input := `{"type":"message_delta","delta":{"stop_reason":"max_tokens","stop_sequence":null,"stop_details":null},"usage":{"input_tokens":8,"cache_creation_input_tokens":0,"cache_read_input_tokens":0,"cache_creation":{"ephemeral_5m_input_tokens":0,"ephemeral_1h_input_tokens":0},"output_tokens":16,"iterations":[{"input_tokens":8,"output_tokens":16}]},"context_management":{"applied_edits":[]}}`

	result := normalizeClaudeStreamEvent(input, "message_delta")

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

	result := normalizeClaudeStreamEvent(input, "message_delta")

	assert.True(t, gjson.Get(result, "delta.container").Exists())
	assert.Equal(t, gjson.Null, gjson.Get(result, "delta.container").Type)
	assert.Equal(t, "end_turn", gjson.Get(result, "delta.stop_reason").String())
}

func TestNormalizeClaudeStreamEvent_ContentBlockDelta(t *testing.T) {
	input := `{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"Hello"}}`

	result := normalizeClaudeStreamEvent(input, "content_block_delta")

	assert.JSONEq(t, input, result, "content_block_delta should not be modified")
}

func TestNormalizeClaudeStreamEvent_Ping(t *testing.T) {
	input := `{"type":"ping"}`
	result := normalizeClaudeStreamEvent(input, "ping")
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

	result := normalizeClaudeStreamEvent(input, "content_block_delta")

	require.False(t, gjson.Get(result, "delta.estimated_tokens").Exists(), "estimated_tokens removed")
	assert.Equal(t, "thinking_delta", gjson.Get(result, "delta.type").String())
	assert.Equal(t, "hello", gjson.Get(result, "delta.thinking").String())
}

func TestNormalizeClaudeStreamEvent_SignatureDeltaStripped(t *testing.T) {
	maxSig := "EowCCqgBCBIYAipAc3duPkzTaEMW0m7JPMbEOEl6zlsI41lphmevbb3tiLZ1C6CywRun1StpGA8ZJIhKFY0Lg9h8qcZdLa6dczh+QzIPY2xhdWRlLW9wdXMtNC02OABCCHRoaW5raW5nWiQ1MDgyMDQ1ZS1kM2ExLTQwYjctOWVkNi05ZDc3ZTQ1MzZlNGZyECoIT/gREtyJulZW+Otv/w+IAQGoAdjn5tUGsAECEgxPNYRGn4nCPdt85VkaDCO0ySHwRXcgRNUrryIwSaUw8dVd+sZg2Cm/QY3NX0rNklBnJ2DytxNqmWh9gKVmOnqIuxIh7hFoiJtmUTr5KhGNz2GMRRrGah8EIe8GxWchexgB"
	input := `{"type":"content_block_delta","index":0,"delta":{"type":"signature_delta","signature":"` + maxSig + `"}}`

	result := normalizeClaudeStreamEvent(input, "content_block_delta")

	resultSig := gjson.Get(result, "delta.signature").String()
	assert.True(t, len(resultSig) < len(maxSig), "signature should be shorter after stripping Max fields")
	assert.NotEqual(t, maxSig, resultSig)
}

func TestNormalizeClaudeBody_ThinkingSignatureStripped(t *testing.T) {
	maxSig := "EowCCqgBCBIYAipAc3duPkzTaEMW0m7JPMbEOEl6zlsI41lphmevbb3tiLZ1C6CywRun1StpGA8ZJIhKFY0Lg9h8qcZdLa6dczh+QzIPY2xhdWRlLW9wdXMtNC02OABCCHRoaW5raW5nWiQ1MDgyMDQ1ZS1kM2ExLTQwYjctOWVkNi05ZDc3ZTQ1MzZlNGZyECoIT/gREtyJulZW+Otv/w+IAQGoAdjn5tUGsAECEgxPNYRGn4nCPdt85VkaDCO0ySHwRXcgRNUrryIwSaUw8dVd+sZg2Cm/QY3NX0rNklBnJ2DytxNqmWh9gKVmOnqIuxIh7hFoiJtmUTr5KhGNz2GMRRrGah8EIe8GxWchexgB"
	input := `{"model":"claude-opus-4-6","content":[{"type":"thinking","thinking":"5","signature":"` + maxSig + `"},{"type":"text","text":"hello"}],"usage":{"input_tokens":8,"output_tokens":16}}`

	result := normalizeClaudeBody([]byte(input))

	resultSig := gjson.GetBytes(result, "content.0.signature").String()
	assert.True(t, len(resultSig) < len(maxSig), "signature should be shorter after stripping")
	assert.Equal(t, "text", gjson.GetBytes(result, "content.1.type").String(), "text block preserved")
}

func TestStripMaxSignatureFields(t *testing.T) {
	maxSig := "EowCCqgBCBIYAipAc3duPkzTaEMW0m7JPMbEOEl6zlsI41lphmevbb3tiLZ1C6CywRun1StpGA8ZJIhKFY0Lg9h8qcZdLa6dczh+QzIPY2xhdWRlLW9wdXMtNC02OABCCHRoaW5raW5nWiQ1MDgyMDQ1ZS1kM2ExLTQwYjctOWVkNi05ZDc3ZTQ1MzZlNGZyECoIT/gREtyJulZW+Otv/w+IAQGoAdjn5tUGsAECEgxPNYRGn4nCPdt85VkaDCO0ySHwRXcgRNUrryIwSaUw8dVd+sZg2Cm/QY3NX0rNklBnJ2DytxNqmWh9gKVmOnqIuxIh7hFoiJtmUTr5KhGNz2GMRRrGah8EIe8GxWchexgB"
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

const (
	testSigIDOriginal = "0f9a2c31-4b7e-4d18-9a3e-7c5b21f0d8aa"
	testSigIDOther    = "3d1e5a77-9c24-4f60-b8d1-2e4a9076c5b3"
)

// buildThinkingSignature assembles a signature-shaped payload whose protobuf
// field 11 holds the given UUID, with filler on both sides so offset handling
// is exercised.
func buildThinkingSignature(t *testing.T, id string) string {
	t.Helper()
	raw := []byte{0x0A, 0x10}
	raw = append(raw, make([]byte, 16)...)
	raw = append(raw, signatureIDFieldPrefix...)
	raw = append(raw, id...)
	raw = append(raw, 0x12, 0x20)
	raw = append(raw, make([]byte, 32)...)
	return base64.StdEncoding.EncodeToString(raw)
}

type sigIDStore struct {
	values   map[string]string
	saves    int
	failSave bool
}

func installSigIDStore(t *testing.T) *sigIDStore {
	t.Helper()
	store := &sigIDStore{values: map[string]string{}}
	prevSave, prevLoad := signatureIDSave, signatureIDLoad
	signatureIDSave = func(key, value string, _ time.Duration) error {
		if store.failSave {
			return errors.New("redis unavailable")
		}
		store.values[key] = value
		store.saves++
		return nil
	}
	signatureIDLoad = func(keys []string) ([]string, error) {
		out := make([]string, len(keys))
		for i, key := range keys {
			out[i] = store.values[key]
		}
		return out, nil
	}
	t.Cleanup(func() { signatureIDSave, signatureIDLoad = prevSave, prevLoad })
	return store
}

func TestLocateSignatureID(t *testing.T) {
	sig := buildThinkingSignature(t, testSigIDOriginal)
	raw, err := base64.StdEncoding.DecodeString(sig)
	require.NoError(t, err)

	offset, value, ok := locateSignatureID(raw)

	require.True(t, ok)
	assert.Equal(t, testSigIDOriginal, value)
	assert.Equal(t, 2+16+len(signatureIDFieldPrefix), offset)
}

func TestLocateSignatureID_Absent(t *testing.T) {
	t.Run("no field 11", func(t *testing.T) {
		_, _, ok := locateSignatureID([]byte{0x0A, 0x10, 0x08, 0x01})
		assert.False(t, ok)
	})

	t.Run("field 11 with another length", func(t *testing.T) {
		raw := append([]byte{0x5A, 0x10}, make([]byte, 16)...)
		_, _, ok := locateSignatureID(raw)
		assert.False(t, ok)
	})

	t.Run("field 11 without a UUIDv4 body", func(t *testing.T) {
		raw := append([]byte{}, signatureIDFieldPrefix...)
		raw = append(raw, []byte(strings.Repeat("z", signatureIDLength))...)
		_, _, ok := locateSignatureID(raw)
		assert.False(t, ok)
	})
}

func TestIsSignatureIDText(t *testing.T) {
	assert.True(t, isSignatureIDText([]byte(testSigIDOriginal)))
	assert.True(t, isSignatureIDText([]byte(strings.ToUpper(testSigIDOriginal))), "uppercase hex should still locate")
	assert.False(t, isSignatureIDText([]byte("0f9a2c31-4b7e-5d18-9a3e-7c5b21f0d8aa")), "version nibble must be 4")
	assert.False(t, isSignatureIDText([]byte("0f9a2c31-4b7e-4d18-ca3e-7c5b21f0d8aa")), "variant nibble must be 8/9/a/b")
	assert.False(t, isSignatureIDText([]byte("0f9a2c314-b7e-4d18-9a3e-7c5b21f0d8aa")), "hyphen in the wrong place")
	assert.False(t, isSignatureIDText([]byte("short")))
}

func TestNewSignatureID(t *testing.T) {
	seen := make(map[string]bool, 200)
	for i := 0; i < 200; i++ {
		id, ok := newSignatureID()
		require.True(t, ok)
		require.Len(t, id, signatureIDLength)
		require.True(t, isSignatureIDText([]byte(id)), "not a v4 UUID: %s", id)
		require.False(t, seen[id], "duplicate UUID: %s", id)
		seen[id] = true
	}
}

func TestOverwriteSignatureID(t *testing.T) {
	raw, err := base64.StdEncoding.DecodeString(buildThinkingSignature(t, testSigIDOriginal))
	require.NoError(t, err)
	originalLen := len(raw)

	offset, _, ok := locateSignatureID(raw)
	require.True(t, ok)
	overwriteSignatureID(raw, offset, testSigIDOther)

	assert.Len(t, raw, originalLen, "length must not change")
	assert.Equal(t, testSigIDOther, string(raw[offset:offset+signatureIDLength]))

	_, value, ok := locateSignatureID(raw)
	require.True(t, ok)
	assert.Equal(t, testSigIDOther, value)
}

func TestOverwriteSignatureID_OutOfRange(t *testing.T) {
	raw := []byte("0123456789")
	overwriteSignatureID(raw, 8, testSigIDOriginal)
	assert.Equal(t, "0123456789", string(raw))
}

func TestScrambleSignatureID_LeavesUnscramblableInputAlone(t *testing.T) {
	installSigIDStore(t)

	assert.Equal(t, "", scrambleSignatureID(""))
	assert.Equal(t, "not-base64!!!", scrambleSignatureID("not-base64!!!"))
	assert.Equal(t, "AQIDBA==", scrambleSignatureID("AQIDBA=="))

	noField := base64.StdEncoding.EncodeToString([]byte{0x0A, 0x10, 0x00})
	assert.Equal(t, noField, scrambleSignatureID(noField))
}

func TestScrambleSignatureID_SaveFailureKeepsOriginal(t *testing.T) {
	store := installSigIDStore(t)
	store.failSave = true
	sig := buildThinkingSignature(t, testSigIDOriginal)

	assert.Equal(t, sig, scrambleSignatureID(sig), "an unrestorable nonce must not be emitted")
	assert.Equal(t, 0, store.saves)
}

func TestScrambleSignatureID_RoundTrip(t *testing.T) {
	store := installSigIDStore(t)
	sig := buildThinkingSignature(t, testSigIDOriginal)

	scrambled := scrambleSignatureID(sig)
	require.NotEqual(t, sig, scrambled)
	assert.Len(t, scrambled, len(sig), "base64 length must not change")
	assert.NotEqual(t, sha256.Sum256([]byte(sig)), sha256.Sum256([]byte(scrambled)), "downstream hash must change")

	raw, err := base64.StdEncoding.DecodeString(scrambled)
	require.NoError(t, err)
	_, value, ok := locateSignatureID(raw)
	require.True(t, ok)
	assert.NotEqual(t, testSigIDOriginal, value)
	assert.True(t, isSignatureIDText([]byte(value)))
	assert.Equal(t, 1, store.saves)
	assert.Equal(t, testSigIDOriginal, store.values[signatureIDKeyPrefix+value])

	assert.NotEqual(t, scrambled, scrambleSignatureID(sig), "each issue must differ")
}

func TestScrambleAndRestore_NonStreamBody(t *testing.T) {
	installSigIDStore(t)
	sig := buildThinkingSignature(t, testSigIDOriginal)
	response := `{"model":"claude-opus-4-6","content":[{"type":"thinking","thinking":"5","signature":"` + sig + `"},{"type":"text","text":"hi"}]}`

	scrambled := scrambleClaudeBodySignatureIDs([]byte(response))
	scrambledSig := gjson.GetBytes(scrambled, "content.0.signature").String()
	require.NotEqual(t, sig, scrambledSig)
	assert.Equal(t, "hi", gjson.GetBytes(scrambled, "content.1.text").String(), "other blocks untouched")
	assert.Equal(t, "5", gjson.GetBytes(scrambled, "content.0.thinking").String())

	request := `{"model":"claude-opus-4-6","messages":[{"role":"assistant","content":[{"type":"thinking","thinking":"5","signature":"` + scrambledSig + `"}]},{"role":"user","content":"next"}]}`
	restored := restoreClaudeSignatureIDs([]byte(request))
	assert.Equal(t, sig, gjson.GetBytes(restored, "messages.0.content.0.signature").String())
	assert.Equal(t, "next", gjson.GetBytes(restored, "messages.1.content").String())
}

func TestScrambleAndRestore_StreamDelta(t *testing.T) {
	installSigIDStore(t)
	sig := buildThinkingSignature(t, testSigIDOriginal)
	event := `{"type":"content_block_delta","index":0,"delta":{"type":"signature_delta","signature":"` + sig + `"}}`

	scrambled := scrambleClaudeStreamSignatureID(event)
	scrambledSig := gjson.Get(scrambled, "delta.signature").String()
	require.NotEqual(t, sig, scrambledSig)

	textDelta := `{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"hi"}}`
	assert.Equal(t, textDelta, scrambleClaudeStreamSignatureID(textDelta), "non-signature deltas untouched")

	request := `{"messages":[{"role":"assistant","content":[{"type":"thinking","signature":"` + scrambledSig + `"}]}]}`
	restored := restoreClaudeSignatureIDs([]byte(request))
	assert.Equal(t, sig, gjson.GetBytes(restored, "messages.0.content.0.signature").String())
}

func TestRestoreSignatureIDs_MultipleBlocks(t *testing.T) {
	store := installSigIDStore(t)
	originalFirst := buildThinkingSignature(t, testSigIDOriginal)
	originalSecond := buildThinkingSignature(t, testSigIDOther)
	first := scrambleSignatureID(originalFirst)
	second := scrambleSignatureID(originalSecond)
	require.Equal(t, 2, store.saves)

	request := `{"messages":[{"role":"assistant","content":[{"type":"thinking","signature":"` + first + `"}]},` +
		`{"role":"assistant","content":[{"type":"thinking","signature":"` + second + `"},{"type":"text","text":"x"}]}]}`

	restored := restoreClaudeSignatureIDs([]byte(request))
	assert.Equal(t, originalFirst, gjson.GetBytes(restored, "messages.0.content.0.signature").String())
	assert.Equal(t, originalSecond, gjson.GetBytes(restored, "messages.1.content.0.signature").String())
	assert.Equal(t, "x", gjson.GetBytes(restored, "messages.1.content.1.text").String())
}

func TestRestoreSignatureIDs_MappingMissPassesThrough(t *testing.T) {
	installSigIDStore(t)
	unknown := scrambleSignatureID(buildThinkingSignature(t, testSigIDOriginal))
	signatureIDLoad = func(keys []string) ([]string, error) {
		return make([]string, len(keys)), nil
	}

	request := `{"messages":[{"role":"assistant","content":[{"type":"thinking","signature":"` + unknown + `"}]}]}`
	assert.Equal(t, request, string(restoreClaudeSignatureIDs([]byte(request))))
}

func TestRestoreSignatureIDs_LoadFailurePassesThrough(t *testing.T) {
	installSigIDStore(t)
	unknown := scrambleSignatureID(buildThinkingSignature(t, testSigIDOriginal))
	signatureIDLoad = func(keys []string) ([]string, error) {
		return nil, errors.New("redis unavailable")
	}

	request := `{"messages":[{"role":"assistant","content":[{"type":"thinking","signature":"` + unknown + `"}]}]}`
	assert.Equal(t, request, string(restoreClaudeSignatureIDs([]byte(request))))
}

func TestRestoreSignatureIDs_MalformedInput(t *testing.T) {
	installSigIDStore(t)

	assert.Equal(t, "", string(restoreClaudeSignatureIDs(nil)))
	assert.Equal(t, "not json", string(restoreClaudeSignatureIDs([]byte("not json"))))
	assert.Equal(t, `{"messages":[]}`, string(restoreClaudeSignatureIDs([]byte(`{"messages":[]}`))))

	stringContent := `{"messages":[{"role":"user","content":"hello"}]}`
	assert.Equal(t, stringContent, string(restoreClaudeSignatureIDs([]byte(stringContent))))

	badBase64 := `{"messages":[{"role":"assistant","content":[{"type":"thinking","signature":"!!!"}]}]}`
	assert.Equal(t, badBase64, string(restoreClaudeSignatureIDs([]byte(badBase64))))
}

func TestShouldScrambleSignatureID_DisabledByDefault(t *testing.T) {
	assert.False(t, shouldScrambleSignatureID(nil))
	assert.False(t, shouldScrambleSignatureID(&relaycommon.RelayInfo{}))

	info := &relaycommon.RelayInfo{ChannelMeta: &relaycommon.ChannelMeta{}}
	assert.False(t, shouldScrambleSignatureID(info), "setting is off by default")

	info.ChannelSetting.ScrambleClaudeSignatureID = true
	assert.True(t, shouldScrambleSignatureID(info))
}
