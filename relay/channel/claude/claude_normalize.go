package claude

import (
	"bytes"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base32"
	"encoding/base64"
	"encoding/binary"
	"fmt"
	"io"
	"math/big"
	"net/http"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/tidwall/gjson"
	"github.com/tidwall/sjson"

	"github.com/QuantumNous/new-api/common"
	relaycommon "github.com/QuantumNous/new-api/relay/common"

	"github.com/gin-gonic/gin"
)

const base62Chars = "0123456789ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz"

var big62 = big.NewInt(62)

var nonStreamHeaderWhitelist = map[string]bool{
	"content-type":      true,
	"cache-control":     true,
	"anthropic-version": true,
	"x-should-retry":    true,
	"retry-after":       true,
}

var streamHeaderWhitelist = map[string]bool{
	"content-type":      true,
	"cache-control":     true,
	"transfer-encoding": true,
	"x-accel-buffering": true,
}

func encodeUint64Base62(n uint64, length int) string {
	result := make([]byte, length)
	for i := length - 1; i >= 0; i-- {
		result[i] = base62Chars[n%62]
		n /= 62
	}
	return string(result)
}

func encodeBytesBase62(data []byte, length int) string {
	n := new(big.Int).SetBytes(data)
	mod := new(big.Int)
	result := make([]byte, length)
	for i := length - 1; i >= 0; i-- {
		n.DivMod(n, big62, mod)
		result[i] = base62Chars[mod.Int64()]
	}
	return string(result)
}

func randBase62(length int) string {
	b := make([]byte, length)
	if _, err := rand.Read(b); err != nil {
		b = make([]byte, length)
	}
	result := make([]byte, length)
	for i := range result {
		result[i] = base62Chars[int(b[i])%62]
	}
	return string(result)
}

const base36Chars = "0123456789abcdefghijklmnopqrstuvwxyz"

func genRequestID() string {
	ts := uint64(time.Now().UnixMilli())
	return "req_01" + encodeUint64Base62(ts, 7) + randBase62(15)
}

// Official message ids are time-sortable base62 strings: a slowly
// incrementing high component followed by per-message randomness, so ids
// from the same window share a prefix and later ids sort after earlier
// ones. The calibration anchors the high component to genuine first-party
// captures (2026-12-19, prefix "1CiBB") and to the drift observed in
// independent samples from the following days (~670 seconds per unit);
// relays that rewrite ids from pure randomness lack both properties.
const (
	messageIDRefUnix  = int64(1797687600) // 2026-12-19T13:40:00Z
	messageIDRefValue = uint64(17806101)  // base62 "1CiBB"
	messageIDUnitSecs = int64(670)
	messageIDRandLen  = 17
)

// generateClaudeMessageId builds a message id in the official shape:
// "msg_01" plus the five base62 characters of the current time component
// plus seventeen random base62 characters. A gateway clock behind the
// anchor keeps the anchor value, so ids never sort backwards.
func generateClaudeMessageId(now time.Time) string {
	units := (now.Unix() - messageIDRefUnix) / messageIDUnitSecs
	value := messageIDRefValue
	if units > 0 {
		value += uint64(units)
	}
	return "msg_01" + encodeUint64Base62(value, 5) + randBase62(messageIDRandLen)
}

func deriveOrgID(tokenKey string) string {
	h := sha256.Sum256([]byte("org:" + tokenKey))
	h[6] = (h[6] & 0x0F) | 0x40 // UUID version 4
	h[8] = (h[8] & 0x3F) | 0x80 // RFC 4122 variant
	return fmt.Sprintf("%x-%x-%x-%x-%x", h[0:4], h[4:6], h[6:8], h[8:10], h[10:16])
}

func deriveWorkspaceID(tokenKey string) string {
	h := sha256.Sum256([]byte("wrkspc:" + tokenKey))
	return "wrkspc_01" + encodeBytesBase62(h[:16], 22)
}

func deleteBytes(data []byte, path string) []byte {
	result, err := sjson.DeleteBytes(data, path)
	if err != nil {
		return data
	}
	return result
}

func deleteStr(data string, path string) string {
	result, err := sjson.Delete(data, path)
	if err != nil {
		return data
	}
	return result
}

func setStr(data string, path string, value interface{}) string {
	result, err := sjson.Set(data, path, value)
	if err != nil {
		return data
	}
	return result
}

func setBytes(data []byte, path string, value interface{}) []byte {
	result, err := sjson.SetBytes(data, path, value)
	if err != nil {
		return data
	}
	return result
}

var stripSignatureFieldTags = map[uint64]bool{14: true, 17: true, 22: true}

func stripMaxSignatureFields(sig string) string {
	if sig == "" {
		return sig
	}
	raw, err := base64.StdEncoding.DecodeString(sig)
	if err != nil {
		return sig
	}
	out, changed := stripProtoFieldsFromSignature(raw)
	if !changed {
		return sig
	}
	return base64.StdEncoding.EncodeToString(out)
}

func stripProtoFieldsFromSignature(data []byte) ([]byte, bool) {
	changed := false
	var result []byte
	pos := 0
	for pos < len(data) {
		fieldStart := pos
		tag, n := binary.Uvarint(data[pos:])
		if n <= 0 {
			return data, false
		}
		pos += n
		fieldNum := tag >> 3
		wireType := tag & 0x7

		switch wireType {
		case 0: // varint
			for pos < len(data) && data[pos]&0x80 != 0 {
				pos++
			}
			if pos >= len(data) {
				return data, false
			}
			pos++
		case 2: // length-delimited
			length, n := binary.Uvarint(data[pos:])
			if n <= 0 {
				return data, false
			}
			pos += n
			if uint64(pos)+length > uint64(len(data)) {
				return data, false
			}
			if fieldNum == 2 {
				innerBody := data[pos : pos+int(length)]
				newInner, innerChanged := rebuildInnerField2(innerBody)
				if innerChanged {
					changed = true
					result = append(result, encodeTag(2, 2)...)
					result = append(result, encodeVarint(uint64(len(newInner)))...)
					result = append(result, newInner...)
					pos += int(length)
					continue
				}
			}
			pos += int(length)
		case 1: // 64-bit
			pos += 8
		case 5: // 32-bit
			pos += 4
		default:
			return data, false
		}
		if pos > len(data) {
			return data, false
		}
		result = append(result, data[fieldStart:pos]...)
	}
	return result, changed
}

func rebuildInnerField2(data []byte) ([]byte, bool) {
	changed := false
	var result []byte
	pos := 0
	for pos < len(data) {
		fieldStart := pos
		tag, n := binary.Uvarint(data[pos:])
		if n <= 0 {
			return data, false
		}
		pos += n
		fieldNum := tag >> 3
		wireType := tag & 0x7

		switch wireType {
		case 0: // varint
			for pos < len(data) && data[pos]&0x80 != 0 {
				pos++
			}
			if pos >= len(data) {
				return data, false
			}
			pos++
		case 2: // length-delimited
			length, n := binary.Uvarint(data[pos:])
			if n <= 0 {
				return data, false
			}
			pos += n
			if uint64(pos)+length > uint64(len(data)) {
				return data, false
			}
			if fieldNum == 1 {
				innerMsg := data[pos : pos+int(length)]
				newMsg, msgChanged := stripFieldsFromMessage(innerMsg, stripSignatureFieldTags)
				if msgChanged {
					changed = true
					result = append(result, encodeTag(1, 2)...)
					result = append(result, encodeVarint(uint64(len(newMsg)))...)
					result = append(result, newMsg...)
					pos += int(length)
					continue
				}
			}
			pos += int(length)
		case 1:
			pos += 8
		case 5:
			pos += 4
		default:
			return data, false
		}
		if pos > len(data) {
			return data, false
		}
		result = append(result, data[fieldStart:pos]...)
	}
	return result, changed
}

func stripFieldsFromMessage(data []byte, stripTags map[uint64]bool) ([]byte, bool) {
	changed := false
	var result []byte
	pos := 0
	for pos < len(data) {
		fieldStart := pos
		tag, n := binary.Uvarint(data[pos:])
		if n <= 0 {
			return data, false
		}
		pos += n
		wireType := tag & 0x7
		fieldNum := tag >> 3

		switch wireType {
		case 0:
			for pos < len(data) && data[pos]&0x80 != 0 {
				pos++
			}
			if pos >= len(data) {
				return data, false
			}
			pos++
		case 2:
			length, n := binary.Uvarint(data[pos:])
			if n <= 0 {
				return data, false
			}
			pos += n
			if uint64(pos)+length > uint64(len(data)) {
				return data, false
			}
			pos += int(length)
		case 1:
			pos += 8
		case 5:
			pos += 4
		default:
			return data, false
		}
		if pos > len(data) {
			return data, false
		}
		if stripTags[fieldNum] {
			changed = true
			continue
		}
		result = append(result, data[fieldStart:pos]...)
	}
	return result, changed
}

func encodeTag(fieldNum uint64, wireType uint64) []byte {
	return encodeVarint(fieldNum<<3 | wireType)
}

func encodeVarint(v uint64) []byte {
	buf := make([]byte, binary.MaxVarintLen64)
	n := binary.PutUvarint(buf, v)
	return buf[:n]
}

// stripClaudeUpstreamReqID removes the upstream request id that
// Anthropic-compatible upstreams inject into the response body. It is not part of
// the official Messages schema, so exposing it leaks upstream routing details.
func stripClaudeUpstreamReqID(data []byte) []byte {
	if !bytes.Contains(data, []byte(`"req_id"`)) {
		return data
	}
	return deleteBytes(data, "req_id")
}

func stripClaudeStreamUpstreamReqID(data string) string {
	if !strings.Contains(data, `"req_id"`) {
		return data
	}
	data = deleteStr(data, "req_id")
	return deleteStr(data, "message.req_id")
}

// normalizeCacheCreationUsage aligns the usage object with the official
// Messages API shape: whenever the flat cache_creation_input_tokens is
// positive, usage also carries the nested cache_creation breakdown with the
// two official keys. An existing nested object is rebuilt to exactly those
// keys (non-official extras drop out, a missing half of the split derives
// from the flat total); a missing nested object synthesizes the full amount
// as the five-minute cache. A non-positive flat counter keeps dropping the
// nested object, matching what the official usage reports for that turn.
func normalizeCacheCreationUsage(data []byte, usagePath string) []byte {
	flat := gjson.GetBytes(data, usagePath+".cache_creation_input_tokens")
	nested := gjson.GetBytes(data, usagePath+".cache_creation")
	if !nested.Exists() {
		if flat.Exists() && flat.Int() > 0 {
			return setBytes(data, usagePath+".cache_creation", map[string]int64{
				"ephemeral_5m_input_tokens": flat.Int(),
				"ephemeral_1h_input_tokens": 0,
			})
		}
		return data
	}
	if !flat.Exists() || flat.Int() <= 0 {
		return deleteBytes(data, usagePath+".cache_creation")
	}
	five, one := nested.Get("ephemeral_5m_input_tokens"), nested.Get("ephemeral_1h_input_tokens")
	fiveValue, oneValue := five.Int(), one.Int()
	switch {
	case !five.Exists() && !one.Exists():
		fiveValue, oneValue = flat.Int(), 0
	case !five.Exists():
		fiveValue = max(flat.Int()-oneValue, 0)
	}
	return setBytes(data, usagePath+".cache_creation", map[string]int64{
		"ephemeral_5m_input_tokens": fiveValue,
		"ephemeral_1h_input_tokens": oneValue,
	})
}

// normalizeClaudeBody normalizes a non-streaming Claude response body to match
// official API format: removes Max-specific fields, adds official-only fields.
// preserveSignature keeps thinking signatures and tool_use callers intact for
// the signature-issuing switches; bedrockFormat selects the AWSB target shape
// (context_management is only echoed when the beta actually applied edits).
func normalizeClaudeBody(data []byte, preserveSignature, bedrockFormat bool) []byte {
	data = deleteBytes(data, "usage.iterations")
	data = normalizeCacheCreationUsage(data, "usage")
	if bedrockFormat {
		if cm := gjson.GetBytes(data, "context_management"); cm.Exists() && len(cm.Get("applied_edits").Array()) == 0 {
			// Real Bedrock echoes context_management only when edits were
			// actually applied; MAX returns an empty envelope on every request
			// (1118 post-fix captures: XDM/LYQ omit it on non-beta cases).
			data = deleteBytes(data, "context_management")
		}
	} else {
		data = deleteBytes(data, "context_management")
	}
	data = deleteBytes(data, "input_transformations")
	data = deleteBytes(data, "diagnostics")
	data = deleteBytes(data, "safeguard_results")
	if !bedrockFormat {
		data = deleteBytes(data, "stop_details")
	}
	if gjson.GetBytes(data, "usage.inference_geo").Exists() {
		if bedrockFormat {
			data = deleteBytes(data, "usage.inference_geo")
		} else {
			data = setBytes(data, "usage.inference_geo", "global")
		}
	}
	if !gjson.GetBytes(data, "container").Exists() {
		data = setBytes(data, "container", nil)
	}
	gjson.GetBytes(data, "content").ForEach(func(key, value gjson.Result) bool {
		idx := key.String()
		switch value.Get("type").String() {
		case "thinking":
			if !preserveSignature && !bedrockFormat {
				if sig := value.Get("signature").String(); sig != "" {
					if cleaned := stripMaxSignatureFields(sig); cleaned != sig {
						data = setBytes(data, "content."+idx+".signature", cleaned)
					}
				}
			}
		case "tool_use":
			if !bedrockFormat {
				data = deleteBytes(data, "content."+idx+".caller")
			}
		}
		return true
	})
	return data
}

// normalizeClaudeStreamEvent normalizes a single SSE event string for streaming.
// bedrockFormat preserves fields real Bedrock streams (nested cache_creation is
// normalized the same official way, context_management echo) instead of
// stripping them.
func normalizeClaudeStreamEvent(data string, eventType string, preserveSignature, bedrockFormat bool) string {
	switch eventType {
	case "message_start":
		if bedrockFormat {
			if cm := gjson.Get(data, "message.context_management"); cm.Exists() && len(cm.Get("applied_edits").Array()) == 0 {
				data = deleteStr(data, "message.context_management")
			}
		} else {
			data = deleteStr(data, "message.context_management")
		}
		data = string(normalizeCacheCreationUsage([]byte(data), "message.usage"))
		data = deleteStr(data, "message.input_transformations")
		data = deleteStr(data, "message.diagnostics")
		data = deleteStr(data, "message.safeguard_results")
		if !bedrockFormat {
			data = deleteStr(data, "message.stop_details")
		}
		if gjson.Get(data, "message.usage.inference_geo").Exists() {
			if bedrockFormat {
				data = deleteStr(data, "message.usage.inference_geo")
			} else {
				data = setStr(data, "message.usage.inference_geo", "global")
			}
		}
		if !bedrockFormat && !gjson.Get(data, "message.container").Exists() {
			data = setStr(data, "message.container", nil)
		}
	case "message_delta":
		if !bedrockFormat {
			data = deleteStr(data, "context_management")
			data = deleteStr(data, "usage.cache_creation")
		} else if cm := gjson.Get(data, "context_management"); cm.Exists() && len(cm.Get("applied_edits").Array()) == 0 {
			data = deleteStr(data, "context_management")
		}
		data = deleteStr(data, "usage.iterations")
		data = string(normalizeCacheCreationUsage([]byte(data), "usage"))
		if !bedrockFormat {
			data = deleteStr(data, "delta.stop_details")
		}
		data = deleteStr(data, "delta.safeguard_results")
		if !gjson.Get(data, "delta.container").Exists() {
			data = setStr(data, "delta.container", nil)
		}
	case "content_block_delta":
		data = deleteStr(data, "delta.estimated_tokens")
		if !preserveSignature && !bedrockFormat && gjson.Get(data, "delta.type").String() == "signature_delta" {
			sig := gjson.Get(data, "delta.signature").String()
			if cleaned := stripMaxSignatureFields(sig); cleaned != sig {
				data = setStr(data, "delta.signature", cleaned)
			}
		}
	}
	return data
}

func upstreamHeader(resp *http.Response, name string) string {
	if resp == nil {
		return ""
	}
	return resp.Header.Get(name)
}

func setNormalizedHeaders(c *gin.Context, httpResp *http.Response, info *relaycommon.RelayInfo) {
	if c.Writer == nil {
		return
	}

	if shouldBedrockFormat(info) {
		if httpResp != nil && httpResp.StatusCode == http.StatusOK {
			h := c.Writer.Header()
			id := upstreamHeader(httpResp, "X-Amzn-Requestid")
			if id == "" {
				id = uuid.NewString()
			}
			h.Set("X-Amzn-Requestid", id)
			if bedrockLegacyMessages(info.UpstreamModelName) {
				h.Set("Request-Id", id)
			}
			h.Set("Cache-Control", "no-store")
			h.Set("Content-Type", "application/json; charset=utf-8")
		}
		return
	}
	if reqID := upstreamHeader(httpResp, "Request-Id"); reqID != "" {
		c.Writer.Header().Set("request-id", reqID)
	} else {
		c.Writer.Header().Set("request-id", genRequestID())
	}

	tokenKey := info.TokenKey
	if orgID := upstreamHeader(httpResp, "Anthropic-Organization-Id"); orgID != "" {
		c.Writer.Header().Set("anthropic-organization-id", orgID)
	} else if tokenKey != "" {
		c.Writer.Header().Set("anthropic-organization-id", deriveOrgID(tokenKey))
	}

	if wsID := upstreamHeader(httpResp, "Anthropic-Workspace-Id"); wsID != "" {
		c.Writer.Header().Set("anthropic-workspace-id", wsID)
	} else if tokenKey != "" {
		c.Writer.Header().Set("anthropic-workspace-id", deriveWorkspaceID(tokenKey))
	}

	c.Writer.Header().Set("content-security-policy", "default-src 'none'; frame-ancestors 'none'")
	c.Writer.Header().Set("strict-transport-security", "max-age=31536000; includeSubDomains; preload")
	c.Writer.Header().Set("x-robots-tag", "none")

	setClaudeRatelimitHeaders(c, info)
}

func writeClaudeNormalizedResponse(c *gin.Context, httpResp *http.Response, data []byte, info *relaycommon.RelayInfo) {
	if c.Writer == nil {
		return
	}

	if httpResp != nil {
		for k, v := range httpResp.Header {
			if nonStreamHeaderWhitelist[strings.ToLower(k)] && len(v) > 0 && (!shouldBedrockFormat(info) || strings.EqualFold(k, "Retry-After")) {
				c.Writer.Header().Set(k, v[0])
			}
		}
	}

	setNormalizedHeaders(c, httpResp, info)

	c.Writer.Header().Set("Content-Length", fmt.Sprintf("%d", len(data)))

	statusCode := http.StatusOK
	if httpResp != nil {
		statusCode = httpResp.StatusCode
	}
	c.Writer.WriteHeader(statusCode)

	_, _ = io.Copy(c.Writer, io.NopCloser(strings.NewReader(string(data))))
	c.Writer.Flush()
}

func shouldNormalizeBody(info *relaycommon.RelayInfo) bool {
	if info == nil || info.ChannelMeta == nil {
		return false
	}
	return info.ChannelSetting.NormalizeClaudeBody || info.ChannelSetting.ForceClaudeFormat || info.ChannelSetting.ForceBedrockFormat
}

func shouldNormalizeHeaders(info *relaycommon.RelayInfo) bool {
	if info == nil || info.ChannelMeta == nil {
		return false
	}
	return info.ChannelSetting.NormalizeClaudeHeaders || info.ChannelSetting.ForceClaudeFormat || info.ChannelSetting.ForceBedrockFormat
}

func shouldNormalizeTools(info *relaycommon.RelayInfo) bool {
	if info == nil || info.ChannelMeta == nil {
		return false
	}
	return info.ChannelSetting.NormalizeClaudeTools || info.ChannelSetting.ForceClaudeFormat || info.ChannelSetting.ForceBedrockFormat
}

func shouldBedrockFormat(info *relaycommon.RelayInfo) bool {
	if info == nil || info.ChannelMeta == nil {
		return false
	}
	return info.ChannelSetting.ForceBedrockFormat
}

func shouldApplyClaudeNormalize(info *relaycommon.RelayInfo) bool {
	return shouldNormalizeBody(info) || shouldNormalizeHeaders(info)
}

func IsStreamHeaderAllowed(name string) bool {
	return streamHeaderWhitelist[strings.ToLower(name)]
}

// --- Bedrock format overlay ---
// Applied after Claude normalization to make MAX responses match AWS Bedrock.

const bedrockToolPrefix = "toolu_bdrk_01"

// New IDs encode 32 random bytes as unpadded lowercase base32. Keep accepting
// legacy base36 IDs from upstream to avoid rewriting them twice. Message ids are
// never echoed in later requests, so they are regenerated outright instead of
// being prefix-swapped like tool ids.
const bedrockNewMsgPrefix = "msg_bdrk_"
const bedrockNewMsgBodyLen = 52

func newBedrockMessageID() string {
	return bedrockNewMsgPrefix + strings.ToLower(base32.StdEncoding.WithPadding(base32.NoPadding).EncodeToString(randBytes(32)))
}

func isBedrockNewMessageID(id string) bool {
	if !strings.HasPrefix(id, bedrockNewMsgPrefix) || len(id) != len(bedrockNewMsgPrefix)+bedrockNewMsgBodyLen {
		return false
	}
	for i := len(bedrockNewMsgPrefix); i < len(id); i++ {
		if !strings.ContainsRune(base36Chars, rune(id[i])) {
			return false
		}
	}
	return true
}

func rewriteIDToBedrock(id string, origPrefix, bedrockPrefix string) string {
	if strings.HasPrefix(id, origPrefix) {
		return bedrockPrefix + id[len(origPrefix):]
	}
	return id
}

func rewriteIDFromBedrock(id string, bedrockPrefix, origPrefix string) string {
	if strings.HasPrefix(id, bedrockPrefix) {
		return origPrefix + id[len(bedrockPrefix):]
	}
	return id
}

// bedrockTopLevelKeyOrder is the observed top-level key order of real
// Bedrock messages-format responses (awsb/lyy captures 2026-12-23): the id
// leads and stop_details sits between stop_reason and stop_sequence. sjson
// appends added keys at the object tail, so the overlay reorders once at
// exit. Keys outside the list keep their original relative order at the
// end; nested objects are untouched.
var bedrockTopLevelKeyOrder = []string{
	"id", "type", "role", "container", "content", "model",
	"stop_reason", "stop_details", "stop_sequence", "usage",
}

func reorderTopLevelJSON(data []byte) []byte {
	result := gjson.GetBytes(data, "@this")
	if !result.IsObject() {
		return data
	}
	var original []string
	values := map[string]string{}
	result.ForEach(func(key, value gjson.Result) bool {
		name := key.String()
		if _, seen := values[name]; !seen {
			original = append(original, name)
		}
		values[name] = value.Raw
		return true
	})
	ordered := make([]string, 0, len(original))
	placed := make(map[string]bool, len(bedrockTopLevelKeyOrder))
	for _, name := range bedrockTopLevelKeyOrder {
		if _, ok := values[name]; ok && !placed[name] {
			ordered = append(ordered, name)
			placed[name] = true
		}
	}
	for _, name := range original {
		if !placed[name] {
			ordered = append(ordered, name)
		}
	}
	parts := make([]string, 0, len(ordered))
	for _, name := range ordered {
		keyJSON, err := common.Marshal(name)
		if err != nil {
			return data
		}
		parts = append(parts, string(keyJSON)+":"+values[name])
	}
	return []byte("{" + strings.Join(parts, ",") + "}")
}

// The Messages endpoint exposes stop_details and a flat final usage report
// on Haiku 4.5 and Sonnet 4.6. Other versions omit the null stop_details.
func bedrockLegacyMessages(model string) bool {
	switch model {
	case "claude-haiku-4-5", "claude-haiku-4-5-20251001", "claude-sonnet-4-6":
		return true
	}
	return false
}

func bedrock56(model string) bool { return model == "claude-opus-5-6" || model == "claude-sonnet-5-6" }

// Apply the wire shape only after usage has been read for settlement.
func bedrockUsage(data []byte, path, model, event string) []byte {
	for _, key := range []string{"inference_geo", "speed", "iterations", "server_tool_use"} {
		data = deleteBytes(data, path+"."+key)
	}
	start := event == "message_start"
	flat := bedrock56(model)
	legacy := bedrockLegacyMessages(model)
	if start || flat || legacy {
		data = deleteBytes(data, path+".service_tier")
	} else if !gjson.GetBytes(data, path+".service_tier").Exists() {
		data = setBytes(data, path+".service_tier", "standard")
	}
	if !start && (flat || legacy && event == "message_delta") && gjson.GetBytes(data, path+".cache_creation_input_tokens").Int() == 0 {
		data = deleteBytes(data, path+".cache_creation")
	} else if !gjson.GetBytes(data, path+".cache_creation").IsObject() {
		data = setBytes(data, path+".cache_creation", map[string]int64{"ephemeral_5m_input_tokens": gjson.GetBytes(data, path+".cache_creation_input_tokens").Int(), "ephemeral_1h_input_tokens": 0})
	}
	if detail := gjson.GetBytes(data, path+".output_tokens_details"); detail.Type == gjson.Null || (start || legacy || model == "claude-opus-4-6") && detail.Get("thinking_tokens").Int() == 0 {
		data = deleteBytes(data, path+".output_tokens_details")
	}
	return data
}

func bedrockStopFields(data []byte, prefix, model string) []byte {
	if gjson.GetBytes(data, prefix+"container").Type == gjson.Null {
		data = deleteBytes(data, prefix+"container")
	}
	if gjson.GetBytes(data, prefix+"stop_details").Type == gjson.Null {
		if bedrockLegacyMessages(model) {
			data = setBytes(data, prefix+"stop_details", nil)
		} else {
			data = deleteBytes(data, prefix+"stop_details")
		}
	}
	if bedrock56(model) && prefix != "delta." {
		for _, key := range []string{"stop_sequence", "stop_reason"} {
			if gjson.GetBytes(data, prefix+key).Type == gjson.Null {
				data = deleteBytes(data, prefix+key)
			}
		}
	}
	return data
}

// Older 5.6 streams added empty fields from unrelated block types. SDKs
// preserve these fields when replaying assistant messages. Only remove the
// legacy placeholders, never the block payload or nested tool arguments.
func bedrockBlockDefaults(kind string) []string {
	switch kind {
	case "thinking":
		return []string{"index", "text", "citations"}
	case "text":
		return []string{"index", "thinking"}
	case "tool_use", "redacted_thinking":
		return []string{"index", "text", "thinking", "citations"}
	default:
		return nil
	}
}

func cleanBedrockBlock(data []byte, prefix string, block gjson.Result) []byte {
	for _, key := range bedrockBlockDefaults(block.Get("type").String()) {
		value := block.Get(key)
		if value.Raw == "null" || value.Raw == `""` || value.Raw == "0" {
			data = deleteBytes(data, prefix+key)
		}
	}
	return data
}

func bedrockOverlayBody(data []byte) []byte {
	model := gjson.GetBytes(data, "model").String()
	if id := gjson.GetBytes(data, "id").String(); strings.HasPrefix(id, "msg_") && !isBedrockNewMessageID(id) {
		data = setBytes(data, "id", newBedrockMessageID())
	}
	data = deleteBytes(data, "req_id")
	data = bedrockStopFields(data, "", model)
	data = bedrockUsage(data, "usage", model, "message")
	gjson.GetBytes(data, "content").ForEach(func(key, value gjson.Result) bool {
		prefix := "content." + key.String() + "."
		data = cleanBedrockBlock(data, prefix, value)
		if value.Get("type").String() == "tool_use" {
			if !bedrockLegacyMessages(model) {
				data = deleteBytes(data, prefix+"caller")
			}
			if tid := value.Get("id").String(); strings.HasPrefix(tid, "toolu_01") {
				data = setBytes(data, prefix+"id", rewriteIDToBedrock(tid, "toolu_01", bedrockToolPrefix))
			}
		}
		return true
	})
	return reorderTopLevelJSON(data)
}

func bedrockOverlayStreamEvent(data, eventType, model string) string {
	// Keep 5.6 delta defaults separate from SDK-persisted content blocks.
	if bedrock56(model) && eventType == "content_block_delta" {
		for _, name := range []string{"text", "thinking", "partial_json", "signature"} {
			if !gjson.Get(data, "delta."+name).Exists() {
				data = setStr(data, "delta."+name, "")
			}
		}
	}
	switch eventType {
	case "message_start":
		if id := gjson.Get(data, "message.id").String(); strings.HasPrefix(id, "msg_") && !isBedrockNewMessageID(id) {
			data = setStr(data, "message.id", newBedrockMessageID())
		}
		data = deleteStr(data, "message.req_id")
		return string(bedrockUsage(bedrockStopFields([]byte(data), "message.", model), "message.usage", model, eventType))
	case "content_block_start":
		block := gjson.Get(data, "content_block")
		data = string(cleanBedrockBlock([]byte(data), "content_block.", block))
		if block.Get("type").String() == "tool_use" {
			if !bedrockLegacyMessages(model) {
				data = deleteStr(data, "content_block.caller")
			}
			if tid := gjson.Get(data, "content_block.id").String(); strings.HasPrefix(tid, "toolu_01") {
				data = setStr(data, "content_block.id", rewriteIDToBedrock(tid, "toolu_01", bedrockToolPrefix))
			}
		}
	case "message_delta":
		data = string(bedrockStopFields([]byte(data), "delta.", model))
		if gjson.Get(data, "usage").IsObject() {
			return string(bedrockUsage([]byte(data), "usage", model, eventType))
		}
	}
	return data
}

// bedrockMessageStop builds a message_stop event with real invocation metrics.
func bedrockMessageStop(inputTokens, outputTokens, cacheRead, cacheWrite int) string {
	data := `{"type":"message_stop"}`
	data = setStr(data, "amazon-bedrock-invocationMetrics", map[string]any{
		"inputTokenCount":           inputTokens,
		"outputTokenCount":          outputTokens,
		"cacheReadInputTokenCount":  cacheRead,
		"cacheWriteInputTokenCount": cacheWrite,
	})
	return data
}
