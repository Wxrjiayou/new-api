package claude

import (
	"bytes"
	"crypto/rand"
	"crypto/sha256"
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
	"github.com/QuantumNous/new-api/relaykit/types"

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

func randBase36(length int) string {
	b := make([]byte, length)
	if _, err := rand.Read(b); err != nil {
		b = make([]byte, length)
	}
	result := make([]byte, length)
	for i := range result {
		result[i] = base36Chars[int(b[i])%36]
	}
	return string(result)
}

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
	data = deleteBytes(data, "stop_details")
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
			data = deleteBytes(data, "content."+idx+".caller")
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
		data = deleteStr(data, "message.stop_details")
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
		data = deleteStr(data, "delta.stop_details")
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

	// Bedrock responses carry none of the Claude API-specific headers, but
	// they do carry the upstream request id: the 2026-12-23 awsb/lyy captures
	// show x-amzn-requestid on every successful response (a random UUID v4
	// per request) and none on error responses.
	if shouldBedrockFormat(info) {
		setBedrockTransportHeaders(c)
		if httpResp != nil && httpResp.StatusCode == http.StatusOK {
			if amznID := upstreamHeader(httpResp, "X-Amzn-Requestid"); amznID != "" {
				c.Writer.Header().Set("x-amzn-requestid", amznID)
			} else {
				c.Writer.Header().Set("x-amzn-requestid", uuid.New().String())
			}
			// Bedrock passes the messages-format content type through
			// verbatim; a charset parameter is a gateway rewrite fingerprint.
			c.Writer.Header().Set("Content-Type", "application/json")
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

// bedrockAltSvcValue is the HTTP/3 advertisement the live awsb channel
// sends on every response (2026-12-24 captures, success and error alike).
const bedrockAltSvcValue = `h3=":443"; ma=2592000`

// setBedrockTransportHeaders writes the transport-level headers the live
// awsb channel shows on every response: the Alt-Svc advertisement and an
// explicit Connection: close (the reference channel closes each connection
// after the body instead of keeping it alive). Callers must invoke it
// before the first body byte is written.
func setBedrockTransportHeaders(c *gin.Context) {
	if c.Writer == nil {
		return
	}
	c.Writer.Header().Set("Alt-Svc", bedrockAltSvcValue)
	c.Writer.Header().Set("Connection", "close")
}

// setBedrockStreamHeaders writes the response headers a Bedrock
// messages-format stream carries ahead of the first event: a per-request
// x-amzn-requestid, copied from the upstream when it passes one and a fresh
// random UUID v4 otherwise. It must run before the first chunk write.
func setBedrockStreamHeaders(c *gin.Context, resp *http.Response) {
	if c.Writer == nil {
		return
	}
	setBedrockTransportHeaders(c)
	if amznID := upstreamHeader(resp, "X-Amzn-Requestid"); amznID != "" {
		c.Writer.Header().Set("x-amzn-requestid", amznID)
	} else {
		c.Writer.Header().Set("x-amzn-requestid", uuid.New().String())
	}
}

func writeClaudeNormalizedResponse(c *gin.Context, httpResp *http.Response, data []byte, info *relaycommon.RelayInfo) {
	if c.Writer == nil {
		return
	}

	if httpResp != nil {
		for k, v := range httpResp.Header {
			if nonStreamHeaderWhitelist[strings.ToLower(k)] && len(v) > 0 {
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

// New-generation Bedrock message ids (XJB-class accounts since 1120):
// msg_bdrk_ + 52 lowercase base36 characters, no 01 segment. Message ids are
// never echoed in later requests, so they are regenerated outright instead of
// being prefix-swapped like tool ids.
const bedrockNewMsgPrefix = "msg_bdrk_"
const bedrockNewMsgBodyLen = 52

func newBedrockMessageID() string {
	return bedrockNewMsgPrefix + randBase36(bedrockNewMsgBodyLen)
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

// reorderJSONKeys rewrites one JSON object with the listed keys first (in
// list order) and every other key after them in its original relative
// order. sjson appends added keys at the object tail, so the overlay
// reorders once at exit. Non-object input is returned unchanged.
func reorderJSONKeys(raw string, order []string) string {
	result := gjson.Parse(raw)
	if !result.IsObject() {
		return raw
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
	placed := make(map[string]bool, len(order))
	for _, name := range order {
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
			return raw
		}
		parts = append(parts, string(keyJSON)+":"+values[name])
	}
	return "{" + strings.Join(parts, ",") + "}"
}

func reorderTopLevelJSON(data []byte) []byte {
	return []byte(reorderJSONKeys(string(data), bedrockTopLevelKeyOrder))
}

// bedrockUsageKeyOrder is the usage key order the live Bedrock channel
// shows (awsb captures 2026-12-24): the output counters follow
// input_tokens directly and the two nested objects the gateway may
// synthesize (cache_creation, service_tier) close the object. The gateway
// rewrite order (cache counters after input_tokens, synthesized keys at
// the tail) is observable, so the overlay restores the native order.
var bedrockUsageKeyOrder = []string{
	"input_tokens", "output_tokens", "output_tokens_details",
	"cache_creation_input_tokens", "cache_read_input_tokens",
	"cache_creation", "service_tier",
}

func reorderBedrockUsage(data string, path string) string {
	usage := gjson.Get(data, path)
	if !usage.Exists() || !usage.IsObject() {
		return data
	}
	out, err := sjson.SetRaw(data, path, reorderJSONKeys(usage.Raw, bedrockUsageKeyOrder))
	if err != nil {
		return data
	}
	return out
}

// bedrockOverlayBody applies the Bedrock response shape. originModel is the
// model name the client requested: live Bedrock echoes the request name
// verbatim, while the gateway's model mapping can replace it with the
// internal upstream name (2026-12-24: a dated haiku-4-5-20251001 request
// came back as the short name). An empty originModel leaves the body model
// untouched.
func bedrockOverlayBody(data []byte, originModel string) []byte {
	if id := gjson.GetBytes(data, "id").String(); strings.HasPrefix(id, "msg_") && !isBedrockNewMessageID(id) {
		data = setBytes(data, "id", newBedrockMessageID())
	}
	if originModel != "" {
		if m := gjson.GetBytes(data, "model"); m.Exists() && m.String() != originModel {
			data = setBytes(data, "model", originModel)
		}
	}
	if !gjson.GetBytes(data, "stop_details").Exists() {
		data = setBytes(data, "stop_details", nil)
	}
	// The 5-5 generation messages-format captures (awsb/lyy 2026-12-23)
	// carry an explicit null container; dropping the key outright was the
	// 1119-generation shape.
	if !gjson.GetBytes(data, "container").Exists() {
		data = setBytes(data, "container", nil)
	}
	// req_id is a number-pool-private field appended to the response JSON by
	// the upstream relay; real Bedrock responses never carry it.
	data = deleteBytes(data, "req_id")
	// Real Bedrock usage carries none of these keys (1117/1118 dual-reference
	// captures): null placeholders are themselves a first-party fingerprint.
	data = deleteBytes(data, "usage.inference_geo")
	data = deleteBytes(data, "usage.speed")
	data = deleteBytes(data, "usage.iterations")
	data = deleteBytes(data, "usage.server_tool_use")
	if !gjson.GetBytes(data, "usage.service_tier").Exists() {
		data = setBytes(data, "usage.service_tier", "standard")
	}
	if !gjson.GetBytes(data, "usage.cache_creation").Exists() {
		data = setBytes(data, "usage.cache_creation", map[string]int{
			"ephemeral_5m_input_tokens": 0,
			"ephemeral_1h_input_tokens": 0,
		})
	}
	// output_tokens_details appears only when thinking actually occurred.
	if otd := gjson.GetBytes(data, "usage.output_tokens_details"); !otd.Exists() || otd.Type == gjson.Null {
		data = deleteBytes(data, "usage.output_tokens_details")
	}
	data = []byte(reorderBedrockUsage(string(data), "usage"))
	gjson.GetBytes(data, "content").ForEach(func(key, value gjson.Result) bool {
		idx := key.String()
		if value.Get("type").String() == "tool_use" {
			if tid := value.Get("id").String(); strings.HasPrefix(tid, "toolu_01") {
				data = setBytes(data, "content."+idx+".id", rewriteIDToBedrock(tid, "toolu_01", bedrockToolPrefix))
			}
		}
		return true
	})
	return reorderTopLevelJSON(data)
}

// bedrockOverlayStreamEvent applies the Bedrock stream shape to one SSE
// event. originModel is the client-requested model name, echoed back on
// message_start the same way the non-streaming overlay does.
func bedrockOverlayStreamEvent(data string, eventType string, originModel string) string {
	switch eventType {
	case "message_start":
		if id := gjson.Get(data, "message.id").String(); strings.HasPrefix(id, "msg_") && !isBedrockNewMessageID(id) {
			data = setStr(data, "message.id", newBedrockMessageID())
		}
		if originModel != "" {
			if m := gjson.Get(data, "message.model"); m.Exists() && m.String() != originModel {
				data = setStr(data, "message.model", originModel)
			}
		}
		if !gjson.Get(data, "message.stop_details").Exists() {
			data = setStr(data, "message.stop_details", nil)
		}
		if !gjson.Get(data, "message.container").Exists() {
			data = setStr(data, "message.container", nil)
		}
		data = deleteStr(data, "message.req_id")
		// Bedrock streaming usage carries none of these keys at all.
		data = deleteStr(data, "message.usage.inference_geo")
		data = deleteStr(data, "message.usage.speed")
		data = deleteStr(data, "message.usage.iterations")
		data = deleteStr(data, "message.usage.server_tool_use")
		if otd := gjson.Get(data, "message.usage.output_tokens_details"); otd.Exists() && otd.Type == gjson.Null {
			data = deleteStr(data, "message.usage.output_tokens_details")
		}
		if !gjson.Get(data, "message.usage.service_tier").Exists() {
			data = setStr(data, "message.usage.service_tier", "standard")
		}
		if !gjson.Get(data, "message.usage.cache_creation").Exists() {
			data = setStr(data, "message.usage.cache_creation", map[string]int{
				"ephemeral_5m_input_tokens": 0,
				"ephemeral_1h_input_tokens": 0,
			})
		}
		data = reorderBedrockUsage(data, "message.usage")
	case "content_block_start":
		if gjson.Get(data, "content_block.type").String() == "tool_use" {
			if tid := gjson.Get(data, "content_block.id").String(); strings.HasPrefix(tid, "toolu_01") {
				data = setStr(data, "content_block.id", rewriteIDToBedrock(tid, "toolu_01", bedrockToolPrefix))
			}
		}
	case "message_delta":
		if !gjson.Get(data, "delta.stop_details").Exists() {
			data = setStr(data, "delta.stop_details", nil)
		}
		data = deleteStr(data, "delta.container")
		if gjson.Get(data, "usage").Exists() {
			data = deleteStr(data, "usage.speed")
			data = deleteStr(data, "usage.iterations")
			data = deleteStr(data, "usage.server_tool_use")
			if otd := gjson.Get(data, "usage.output_tokens_details"); otd.Exists() && otd.Type == gjson.Null {
				data = deleteStr(data, "usage.output_tokens_details")
			}
			if !gjson.Get(data, "usage.service_tier").Exists() {
				data = setStr(data, "usage.service_tier", "standard")
			}
			if !gjson.Get(data, "usage.cache_creation").Exists() {
				data = setStr(data, "usage.cache_creation", map[string]int{
					"ephemeral_5m_input_tokens": 0,
					"ephemeral_1h_input_tokens": 0,
				})
			}
			data = reorderBedrockUsage(data, "usage")
		}
	}
	return data
}

// bedrockMessageStop builds a message_stop event with real invocation metrics.
func bedrockMessageStop(inputTokens, outputTokens, cacheRead, cacheWrite int, firstByteMs, totalMs int64) string {
	data := `{"type":"message_stop"}`
	data = setStr(data, "amazon-bedrock-invocationMetrics", map[string]any{
		"inputTokenCount":           inputTokens,
		"outputTokenCount":          outputTokens,
		"invocationLatency":         totalMs,
		"firstByteLatency":          firstByteMs,
		"cacheReadInputTokenCount":  cacheRead,
		"cacheWriteInputTokenCount": cacheWrite,
	})
	return data
}

func WrapBedrockRequestError(apiErr *types.NewAPIError) *types.NewAPIError {
	return wrapBedrockRequestError(apiErr, "InvokeModel")
}

// bedrockValidationMarker introduces the inner Anthropic-style message
// inside the Go SDK error shell a real Bedrock 400 travels in.
const bedrockValidationMarker = "ValidationException: "

func wrapBedrockRequestError(apiErr *types.NewAPIError, operation string) *types.NewAPIError {
	if apiErr == nil {
		return nil
	}
	// The error may already travel inside the Go SDK shell ("operation
	// error Bedrock Runtime: ...") from an upstream Bedrock relay. The live
	// awsb channel presents the validation text inside that shell as a
	// plain invalid_request_error (2026-12-24 thinking rejection captures),
	// so unwrap it instead of forwarding the shell; wrapping twice would
	// also nest the SDK prefix and fingerprint the relay.
	if strings.Contains(apiErr.Error(), "operation error Bedrock Runtime") {
		if cleaned, ok := unwrapBedrockValidationError(apiErr); ok {
			return cleaned
		}
		return apiErr
	}
	var exType string
	switch {
	case apiErr.StatusCode == http.StatusBadRequest:
		exType = "ValidationException"
	case apiErr.StatusCode == http.StatusForbidden || apiErr.StatusCode == http.StatusUnauthorized:
		exType = "AccessDeniedException"
	case apiErr.StatusCode == http.StatusNotFound:
		exType = "ResourceNotFoundException"
	case apiErr.StatusCode == http.StatusTooManyRequests:
		exType = "ThrottlingException"
	case apiErr.StatusCode >= 500:
		exType = "InternalServerException"
	default:
		exType = "ValidationException"
	}
	reqID := uuid.New().String()
	msg := apiErr.Error()
	bedrockMsg := fmt.Sprintf("operation error Bedrock Runtime: %s, https response error StatusCode: %d, RequestID: %s, %s: %s",
		operation, apiErr.StatusCode, reqID, exType, msg)
	return types.WithClaudeError(types.ClaudeError{Message: bedrockMsg}, apiErr.StatusCode)
}

// unwrapBedrockValidationError extracts the Anthropic-style text a real
// Bedrock ValidationException carries out of the Go SDK error shell and
// presents it the way the live awsb channel does: a plain
// invalid_request_error with the upstream message verbatim. Only
// ValidationException is unwrapped; other exception classes keep the shell
// because no live capture shows how the reference channel presents them.
func unwrapBedrockValidationError(apiErr *types.NewAPIError) (*types.NewAPIError, bool) {
	msg := apiErr.Error()
	idx := strings.LastIndex(msg, bedrockValidationMarker)
	if idx < 0 {
		return nil, false
	}
	inner := strings.TrimSpace(msg[idx+len(bedrockValidationMarker):])
	if inner == "" {
		return nil, false
	}
	return types.WithClaudeError(types.ClaudeError{
		Type:    "invalid_request_error",
		Message: inner,
	}, apiErr.StatusCode), true
}
