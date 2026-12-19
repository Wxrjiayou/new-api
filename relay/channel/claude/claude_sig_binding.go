package claude

import (
	"crypto/sha256"
	"strings"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	"github.com/gin-gonic/gin"
	"github.com/tidwall/gjson"
)

// Conversation prefix binding for issued thinking signatures.
//
// A genuine first-party API rejects a thinking block replayed under a
// different conversation prefix ("bound to a different conversation").
// Upstreams that only parse signatures accept such replays, so the gateway
// enforces the binding itself: the issuer embeds an HMAC of the outbound
// request's conversation prefix inside the issued payload, and the replay
// path recomputes the prefix digest of the current request and rejects a
// proven issued form whose binding does not match.

const (
	// originBindDomain separates the binding tag from the origin tags.
	originBindDomain = "claude-sig-origin:v1:bind"
	// originBindLength is the size of the binding tag slot inside the
	// issued payload.
	originBindLength = 16
)

// sigPrefixBindingEnabled reports whether issued signatures embed the
// conversation prefix binding. Disabling only relaxes behavior: forms
// issued while it was on stop being binding-checked, and new forms carry
// an all-zero slot that replays treat as unbound.
func sigPrefixBindingEnabled() bool {
	return common.GetEnvOrDefaultBool("CLAUDE_SIG_PREFIX_BINDING", true)
}

// sigBindDigest reads the request-path prefix digest stashed by the Claude
// handler for the response path's issuers.
func sigBindDigest(c *gin.Context) []byte {
	if c == nil {
		return nil
	}
	digest, _ := common.GetContextKeyType[[]byte](c, constant.ContextKeyClaudeSigPrefixDigest)
	return digest
}

// SignaturePrefixDigest canonicalizes the conversation prefix of a Claude
// request body — the system prompt plus the first upto messages, or every
// message when upto is negative — and returns its SHA-256. The canonical
// form keeps conversation semantics only: thinking signatures are excluded
// so the digest is stable across the issued/original restore swap, cache
// control markers are excluded because clients move them between turns,
// and tools and sampling parameters are excluded because clients change
// them mid-conversation without starting a new one. Issuing and replay must
// both call it on the outbound request body at the same pipeline stage so
// the two digests are computed from the same representation.
func SignaturePrefixDigest(data []byte, upto int) []byte {
	norm := map[string]any{"v": 1}
	if system := gjson.GetBytes(data, "system"); system.Exists() {
		norm["system"] = canonicalSystemValue(system)
	}
	var messages []any
	gjson.GetBytes(data, "messages").ForEach(func(index, message gjson.Result) bool {
		if upto >= 0 && int(index.Int()) >= upto {
			return false
		}
		entry := map[string]any{"role": message.Get("role").String()}
		if content := message.Get("content"); content.Exists() {
			entry["content"] = canonicalContentValue(content)
		}
		messages = append(messages, entry)
		return true
	})
	norm["messages"] = messages
	raw, err := common.Marshal(norm)
	if err != nil {
		return nil
	}
	sum := sha256.Sum256(raw)
	return sum[:]
}

// canonicalSystemValue reduces the system prompt to its stable text form.
// An all-text block list joins into the same string a string-form system
// produces, so clients that switch representation between turns keep the
// same digest; cache control markers never participate.
func canonicalSystemValue(value gjson.Result) any {
	if value.Type == gjson.String {
		return value.String()
	}
	if !value.IsArray() {
		return rawJSONValue(value)
	}
	blocks := value.Array()
	texts := make([]string, 0, len(blocks))
	allText := true
	for _, block := range blocks {
		if block.Get("type").String() != "text" {
			allText = false
			break
		}
		texts = append(texts, block.Get("text").String())
	}
	if allText {
		return strings.Join(texts, "\n")
	}
	out := make([]any, 0, len(blocks))
	for _, block := range blocks {
		canonical := map[string]any{"type": block.Get("type").String()}
		if text := block.Get("text"); text.Exists() {
			canonical["text"] = text.String()
		}
		out = append(out, canonical)
	}
	return out
}

// canonicalContentValue reduces one message content (a string or a block
// list) to the fields that carry conversation semantics. The whitelist
// drops cache control markers everywhere and the thinking signature, which
// differs between the issued and restored forms of the same block.
func canonicalContentValue(content gjson.Result) any {
	if content.Type == gjson.String {
		return content.String()
	}
	if !content.IsArray() {
		return rawJSONValue(content)
	}
	// A lone text block canonicalizes to the same string a string-form
	// content produces, matching the system prompt rule.
	if blocks := content.Array(); len(blocks) == 1 && blocks[0].Get("type").String() == "text" {
		return blocks[0].Get("text").String()
	}
	blocks := make([]any, 0, len(content.Array()))
	for _, block := range content.Array() {
		blockType := block.Get("type").String()
		var canonical map[string]any
		switch blockType {
		case "text":
			canonical = map[string]any{"type": blockType, "text": block.Get("text").String()}
		case "thinking":
			canonical = map[string]any{"type": blockType, "thinking": block.Get("thinking").String()}
		case "redacted_thinking":
			canonical = map[string]any{"type": blockType, "data": block.Get("data").String()}
		case "tool_use":
			canonical = map[string]any{
				"type":  blockType,
				"id":    block.Get("id").String(),
				"name":  block.Get("name").String(),
				"input": rawJSONValue(block.Get("input")),
			}
		case "tool_result":
			canonical = map[string]any{
				"type":        blockType,
				"tool_use_id": block.Get("tool_use_id").String(),
				"content":     canonicalContentValue(block.Get("content")),
			}
			if isError := block.Get("is_error"); isError.Exists() {
				canonical["is_error"] = isError.Bool()
			}
		default:
			canonical = map[string]any{"type": blockType}
			if fields, ok := rawJSONValue(block).(map[string]any); ok {
				for name, value := range fields {
					if name != "cache_control" && name != "type" {
						canonical[name] = value
					}
				}
			}
		}
		blocks = append(blocks, canonical)
	}
	return blocks
}

// rawJSONValue parses one raw JSON value into generic maps, slices and
// scalars so the canonical marshal reorders object keys deterministically.
func rawJSONValue(value gjson.Result) any {
	if !value.Exists() {
		return nil
	}
	var parsed any
	if err := common.UnmarshalJsonStr(value.Raw, &parsed); err != nil {
		return value.Raw
	}
	return parsed
}
