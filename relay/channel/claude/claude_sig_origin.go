package claude

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"os"
	"strings"
	"sync"

	"github.com/QuantumNous/new-api/common"
)

// Gateway origin tagging for issued thinking signatures.
//
// An issued signature is byte-indistinguishable in shape from a genuine
// first-party one, so a replay that misses the Redis mapping cannot be
// classified by shape alone: it may be a native signature, a form issued
// before tagging existed, or an issued one whose bytes were tampered with
// after leaving the gateway. To make the last case detectable, the issuer
// embeds two 16-byte truncated HMAC-SHA256 tags in the random payload:
// tag 1 covers the plaintext header, tag 2 covers the payload bytes between
// the two tag slots. A single-byte edit anywhere in a parseable signature
// invalidates at most one of the two tags, so a valid tag under either
// domain proves gateway origin. A replayed signature that misses the
// mapping but verifies under either tag is a tampered or expired issued
// form and is rejected the way the official API rejects a signature it
// cannot verify. Signatures without a valid tag keep passing through
// untouched, preserving native replays, cross-channel migrations and
// pre-tagging issued forms.

const (
	originTag1Domain = "claude-sig-origin:v1:t1"
	originTag2Domain = "claude-sig-origin:v1:t2"
	originTagLength  = 16
	// originMinTaggedPayload is the smallest payload that carries both
	// tags with at least sixteen random bytes between them.
	originMinTaggedPayload = 2*originTagLength + 16
)

var originTaggingWarnOnce sync.Once

// sigOriginSecrets returns the configured origin tag keys. The first entry
// signs newly issued signatures; every entry verifies replays, so a
// comma-separated list rotates keys without breaking live conversations.
// An empty list disables tagging and origin classification entirely.
func sigOriginSecrets() [][]byte {
	env := os.Getenv("CLAUDE_SIG_ORIGIN_SECRET")
	if env == "" {
		return nil
	}
	var keys [][]byte
	for part := range strings.SplitSeq(env, ",") {
		if part = strings.TrimSpace(part); part != "" {
			keys = append(keys, []byte(part))
		}
	}
	return keys
}

func originTag(domain string, secret, message []byte) []byte {
	mac := hmac.New(sha256.New, secret)
	mac.Write([]byte(domain))
	mac.Write(message)
	return mac.Sum(nil)[:originTagLength]
}

// buildOriginPayload returns the payload bytes for one issued signature.
// With a configured key and a large enough payload it is
// tag1 || random || tag2, where tag1 covers the plaintext header and tag2
// covers the random middle; otherwise it is pure random bytes, leaving the
// signature untagged and its replays lenient.
func buildOriginPayload(header []byte, payloadLen int) []byte {
	secrets := sigOriginSecrets()
	if len(secrets) == 0 {
		originTaggingWarnOnce.Do(func() {
			common.SysLog(common.LogText("CLAUDE_SIG_ORIGIN_SECRET is not set; issued Claude signatures carry no origin tag, so tampered replays cannot be rejected"))
		})
		return randBytes(payloadLen)
	}
	if payloadLen < originMinTaggedPayload {
		return randBytes(payloadLen)
	}
	middle := randBytes(payloadLen - 2*originTagLength)
	payload := make([]byte, 0, payloadLen)
	payload = append(payload, originTag(originTag1Domain, secrets[0], header)...)
	payload = append(payload, middle...)
	payload = append(payload, originTag(originTag2Domain, secrets[0], middle)...)
	return payload
}

// sigOrigin classifies a replayed thinking signature that missed the Redis
// mapping.
type sigOrigin int

const (
	// sigOriginUnknown is any signature without a valid origin tag:
	// native, foreign, pre-tagging or unparseable. It passes through.
	sigOriginUnknown sigOrigin = iota
	// sigOriginIssued proves this gateway issued the signature. Without a
	// mapping it is tampered or expired and must be rejected.
	sigOriginIssued
)

// classifySignatureOrigin reports whether a signature was issued by this
// gateway under any configured key.
func classifySignatureOrigin(sig string) sigOrigin {
	secrets := sigOriginSecrets()
	if len(secrets) == 0 {
		return sigOriginUnknown
	}
	raw, err := base64.StdEncoding.DecodeString(sig)
	if err != nil {
		return sigOriginUnknown
	}
	parts, ok := parseSignatureParts(raw)
	if !ok || parts.headerRaw == nil || parts.payloadEnd-parts.payloadStart < originMinTaggedPayload {
		return sigOriginUnknown
	}
	tag1 := raw[parts.payloadStart : parts.payloadStart+originTagLength]
	middle := raw[parts.payloadStart+originTagLength : parts.payloadEnd-originTagLength]
	tag2 := raw[parts.payloadEnd-originTagLength : parts.payloadEnd]
	for _, secret := range secrets {
		if hmac.Equal(tag1, originTag(originTag1Domain, secret, parts.headerRaw)) ||
			hmac.Equal(tag2, originTag(originTag2Domain, secret, middle)) {
			return sigOriginIssued
		}
	}
	return sigOriginUnknown
}
