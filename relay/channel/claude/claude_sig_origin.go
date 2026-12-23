package claude

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"os"
	"slices"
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
// tag 1 covers the plaintext header, tag 2 covers the random middle after
// the binding slot (see claude_sig_binding.go). A single-byte edit anywhere
// in a parseable signature invalidates at most one of the two tags, so a
// valid tag under either domain proves gateway origin. A replayed signature
// that misses the mapping but verifies under either tag is a tampered or
// expired issued form and is rejected the way the official API rejects a
// signature it cannot verify; a proven issued form whose binding slot does
// not match the current conversation prefix is rejected even when the
// mapping hits. Signatures without a valid tag keep passing through
// untouched, preserving native replays, cross-channel migrations and
// pre-tagging issued forms.

const (
	originTag1Domain = "claude-sig-origin:v1:t1"
	originTag2Domain = "claude-sig-origin:v1:t2"
	originTagLength  = 16
	// originMinTaggedPayload is the smallest payload that carries both
	// origin tags, the binding slot and at least sixteen random bytes.
	originMinTaggedPayload = 2*originTagLength + originBindLength + 16
)

var zeroBindSlot [originBindLength]byte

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
// tag1 || bind || random || tag2, where tag1 covers the plaintext header,
// tag2 covers the random middle, and bind is the HMAC of the conversation
// prefix digest (all-zero when binding is disabled or no digest is
// available). Otherwise it is pure random bytes, leaving the signature
// untagged and its replays lenient.
func buildOriginPayload(header []byte, payloadLen int, bindDigest []byte) []byte {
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
	bind := make([]byte, originBindLength)
	if sigPrefixBindingEnabled() && len(bindDigest) > 0 {
		copy(bind, originTag(originBindDomain, secrets[0], bindDigest))
	}
	middle := randBytes(payloadLen - 2*originTagLength - originBindLength)
	payload := make([]byte, 0, payloadLen)
	payload = append(payload, originTag(originTag1Domain, secrets[0], header)...)
	payload = append(payload, bind...)
	payload = append(payload, middle...)
	payload = append(payload, originTag(originTag2Domain, secrets[0], middle)...)
	return payload
}

// sigOriginVerdict classifies a replayed thinking signature by gateway
// origin and conversation binding.
type sigOriginVerdict int

const (
	// sigOriginNotOurs is any signature without a valid origin tag:
	// native, foreign, pre-tagging or unparseable. It passes through when
	// the Redis mapping misses.
	sigOriginNotOurs sigOriginVerdict = iota
	// sigOriginOurs proves this gateway issued the signature and carries
	// no checkable binding (zero slot, or binding enforcement disabled).
	sigOriginOurs
	// sigOriginOursBound proves gateway origin and the replay's
	// conversation prefix matches the issuance prefix.
	sigOriginOursBound
	// sigOriginOursUnbound proves gateway origin but the prefix binding
	// does not match: the signature is replayed under a modified
	// conversation and must be rejected even when the mapping hits.
	sigOriginOursUnbound
)

// verifyIssuedOrigin classifies a replayed signature under any configured
// key. prefixDigest is invoked lazily, only for a proven issued form that
// carries a binding slot.
func verifyIssuedOrigin(sig string, prefixDigest func() []byte) sigOriginVerdict {
	secrets := sigOriginSecrets()
	if len(secrets) == 0 {
		return sigOriginNotOurs
	}
	raw, err := base64.StdEncoding.DecodeString(sig)
	if err != nil {
		return sigOriginNotOurs
	}
	parts, ok := parseSignatureParts(raw)
	if !ok || parts.headerRaw == nil || parts.payloadEnd-parts.payloadStart < originMinTaggedPayload {
		return sigOriginNotOurs
	}
	tag1 := raw[parts.payloadStart : parts.payloadStart+originTagLength]
	bind := raw[parts.payloadStart+originTagLength : parts.payloadStart+originTagLength+originBindLength]
	middle := raw[parts.payloadStart+originTagLength+originBindLength : parts.payloadEnd-originTagLength]
	tag2 := raw[parts.payloadEnd-originTagLength : parts.payloadEnd]
	ours := false
	for _, secret := range secrets {
		if hmac.Equal(tag1, originTag(originTag1Domain, secret, parts.headerRaw)) ||
			hmac.Equal(tag2, originTag(originTag2Domain, secret, middle)) {
			ours = true
			break
		}
	}
	if !ours {
		return sigOriginNotOurs
	}
	if !sigPrefixBindingEnabled() || slices.Equal(bind, zeroBindSlot[:]) {
		return sigOriginOurs
	}
	digest := prefixDigest()
	if digest == nil {
		return sigOriginOursUnbound
	}
	for _, secret := range secrets {
		if hmac.Equal(bind, originTag(originBindDomain, secret, digest)) {
			return sigOriginOursBound
		}
	}
	return sigOriginOursUnbound
}
