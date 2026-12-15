package claude

import (
	"crypto/rand"
	"encoding/base64"
	"fmt"
	"time"

	"github.com/QuantumNous/new-api/common"
	relaycommon "github.com/QuantumNous/new-api/relay/common"

	"github.com/tidwall/gjson"
)

const (
	// signatureIDLength is the fixed length of a UUIDv4 in text form.
	signatureIDLength = 36
	// signatureIDKeyPrefix namespaces the scramble mappings, keeping them apart
	// from the general-purpose Redis cache.
	signatureIDKeyPrefix = "claude:sigid:"
	// defaultSignatureIDTTLHours covers a conversation left open across days.
	defaultSignatureIDTTLHours = 168
)

// signatureIDFieldPrefix is the protobuf tag for field 11 with wire type 2
// followed by its length of 36. The nonce sits in plaintext inside the
// authenticated signature header, so swapping its bytes in place leaves the
// ciphertext, the length prefixes, and the tag untouched.
var signatureIDFieldPrefix = []byte{0x5A, 0x24}

// Overridable so the scrambler can be exercised without a live Redis.
var (
	signatureIDSave = common.RedisSet
	signatureIDLoad = common.RedisMGet
)

// shouldScrambleSignatureID reports whether the channel asked for signature
// nonce randomization and the backing store is available.
func shouldScrambleSignatureID(info *relaycommon.RelayInfo) bool {
	if info == nil || info.ChannelMeta == nil || !common.RedisEnabled {
		return false
	}
	return info.ChannelSetting.ScrambleClaudeSignatureID
}

func signatureIDTTL() time.Duration {
	hours := common.GetEnvOrDefault("CLAUDE_SIGID_TTL_HOURS", defaultSignatureIDTTLHours)
	if hours <= 0 {
		hours = defaultSignatureIDTTLHours
	}
	return time.Duration(hours) * time.Hour
}

// locateSignatureID finds the UUIDv4 stored in protobuf field 11 of a thinking
// signature. It returns the byte offset of the value and the UUID text as it
// appears. ok is false when the signature carries no such field, which is the
// case for newer signature formats.
func locateSignatureID(raw []byte) (offset int, value string, ok bool) {
	for i := 0; i+len(signatureIDFieldPrefix)+signatureIDLength <= len(raw); i++ {
		if raw[i] != signatureIDFieldPrefix[0] || raw[i+1] != signatureIDFieldPrefix[1] {
			continue
		}
		start := i + len(signatureIDFieldPrefix)
		if isSignatureIDText(raw[start : start+signatureIDLength]) {
			return start, string(raw[start : start+signatureIDLength]), true
		}
	}
	return 0, "", false
}

// isSignatureIDText reports whether b is a UUIDv4 in text form. Requiring the
// version and variant bits keeps an unrelated 36-byte field from being mistaken
// for the nonce.
func isSignatureIDText(b []byte) bool {
	if len(b) != signatureIDLength {
		return false
	}
	digits := make([]byte, 0, 32)
	for i, c := range b {
		switch i {
		case 8, 13, 18, 23:
			if c != '-' {
				return false
			}
		default:
			digit, ok := lowerHexDigit(c)
			if !ok {
				return false
			}
			digits = append(digits, digit)
		}
	}
	if digits[12] != '4' {
		return false
	}
	switch digits[16] {
	case '8', '9', 'a', 'b':
		return true
	default:
		return false
	}
}

func lowerHexDigit(c byte) (byte, bool) {
	switch {
	case c >= '0' && c <= '9', c >= 'a' && c <= 'f':
		return c, true
	case c >= 'A' && c <= 'F':
		return c - 'A' + 'a', true
	default:
		return 0, false
	}
}

// newSignatureID builds a random UUIDv4 in the same text form the upstream uses.
func newSignatureID() (string, bool) {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", false
	}
	b[6] = (b[6] & 0x0F) | 0x40 // UUID version 4
	b[8] = (b[8] & 0x3F) | 0x80 // RFC 4122 variant
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:16]), true
}

func overwriteSignatureID(raw []byte, offset int, id string) {
	if offset < 0 || len(id) != signatureIDLength || offset+signatureIDLength > len(raw) {
		return
	}
	copy(raw[offset:offset+signatureIDLength], id)
}

// scrambleSignatureID replaces the nonce with a fresh random UUIDv4 and records
// the original under the generated one. Every failure returns the signature
// unchanged: a nonce the request path cannot restore would fail upstream
// authentication, so it is better to emit the original.
func scrambleSignatureID(sig string) string {
	if sig == "" {
		return sig
	}
	raw, err := base64.StdEncoding.DecodeString(sig)
	if err != nil {
		return sig
	}
	offset, original, ok := locateSignatureID(raw)
	if !ok {
		return sig
	}
	newID, ok := newSignatureID()
	if !ok {
		return sig
	}
	if err := signatureIDSave(signatureIDKeyPrefix+newID, original, signatureIDTTL()); err != nil {
		return sig
	}
	overwriteSignatureID(raw, offset, newID)
	return base64.StdEncoding.EncodeToString(raw)
}

// RestoreSignatureIDs swaps scrambled thinking-signature nonces in a Claude
// request body back to their originals before the body goes upstream. It is a
// no-op for channels that did not enable the setting.
func RestoreSignatureIDs(info *relaycommon.RelayInfo, data []byte) []byte {
	// Always attempt to restore signatures, since multi-turn conversations may
	// include thinking blocks from previous responses that contain scrambled NONCE IDs
	// needing conversion back to upstream UUIDs. The restore function has fast-path
	// returns for data with no signatures, making this safe to call unconditionally.
	return restoreClaudeSignatureIDs(data)
}

// scrambleClaudeBodySignatureIDs rewrites the thinking block nonces of a
// non-streaming response body.
func scrambleClaudeBodySignatureIDs(data []byte) []byte {
	gjson.GetBytes(data, "content").ForEach(func(key, value gjson.Result) bool {
		if value.Get("type").String() == "thinking" {
			sig := value.Get("signature").String()
			if scrambled := scrambleSignatureID(sig); scrambled != sig {
				data = setBytes(data, "content."+key.String()+".signature", scrambled)
			}
		}
		return true
	})
	return data
}

// scrambleClaudeStreamSignatureID rewrites the nonce of a signature_delta event.
func scrambleClaudeStreamSignatureID(data string) string {
	if gjson.Get(data, "delta.type").String() != "signature_delta" {
		return data
	}
	sig := gjson.Get(data, "delta.signature").String()
	if scrambled := scrambleSignatureID(sig); scrambled != sig {
		return setStr(data, "delta.signature", scrambled)
	}
	return data
}

// restoreClaudeSignatureIDs swaps scrambled nonces in a Claude request body back
// to their originals. A nonce with no mapping is left alone, so conversations
// that predate the feature keep working. All lookups share one round trip.
func restoreClaudeSignatureIDs(data []byte) []byte {
	if len(data) == 0 {
		return data
	}
	type pending struct {
		path   string
		offset int
		raw    []byte
	}
	var signatures []pending
	var keys []string
	gjson.GetBytes(data, "messages").ForEach(func(messageIndex, message gjson.Result) bool {
		message.Get("content").ForEach(func(blockIndex, block gjson.Result) bool {
			if block.Get("type").String() != "thinking" {
				return true
			}
			raw, err := base64.StdEncoding.DecodeString(block.Get("signature").String())
			if err != nil {
				return true
			}
			offset, value, ok := locateSignatureID(raw)
			if !ok {
				return true
			}
			signatures = append(signatures, pending{
				path:   "messages." + messageIndex.String() + ".content." + blockIndex.String() + ".signature",
				offset: offset,
				raw:    raw,
			})
			keys = append(keys, signatureIDKeyPrefix+value)
			return true
		})
		return true
	})
	if len(signatures) == 0 {
		return data
	}
	originals, err := signatureIDLoad(keys)
	if err != nil {
		return data
	}
	for i, item := range signatures {
		if i >= len(originals) || originals[i] == "" {
			continue
		}
		overwriteSignatureID(item.raw, item.offset, originals[i])
		data = setBytes(data, item.path, base64.StdEncoding.EncodeToString(item.raw))
	}
	return data
}
