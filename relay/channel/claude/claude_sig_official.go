package claude

import (
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"time"

	"github.com/QuantumNous/new-api/common"

	relaycommon "github.com/QuantumNous/new-api/relay/common"
)

// Official first-party signature alignment.
//
// The gateway issues freshly generated thinking signatures whose plaintext
// header matches the official-API-observed shape: header field 1 is 36,
// there is no field 2, field 11 is a random UUID v4, the model name is
// repeated inside a field 19 container, and the Bedrock-only fields (14,
// 15, 17, 22, 24, 27) are absent. Field 5 has no per-model constant in the
// official capture, so it is copied from the original signature's header
// when present. Like the AWSB issuer, the body fields and payload are
// random bytes sized to the original, and the mapping is stored under the
// hash of the issued form so the request path can restore the original.

// sigProfile selects the issued signature shape for a channel.
type sigProfile int

const (
	// sigProfileNone leaves signatures untouched.
	sigProfileNone sigProfile = iota
	// sigProfileAWSB issues the Bedrock-observed shape.
	sigProfileAWSB
	// sigProfileOfficial issues the official first-party shape. It wins
	// over sigProfileAWSB when legacy channel data carries both flags,
	// even though saving such a combination is rejected.
	sigProfileOfficial
)

// signatureProfile reports which issuer the channel asked for and whether
// the backing store is available.
func signatureProfile(info *relaycommon.RelayInfo) sigProfile {
	if info == nil || info.ChannelMeta == nil || !common.RedisEnabled {
		return sigProfileNone
	}
	switch {
	case info.ChannelSetting.OfficialClaudeSignature:
		return sigProfileOfficial
	case info.ChannelSetting.AWSBClaudeSignature:
		return sigProfileAWSB
	default:
		return sigProfileNone
	}
}

// newSignatureUUID returns a random lowercase UUID v4. The version and
// variant bits match the UUID captured in the official signature sample.
func newSignatureUUID() (string, bool) {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", false
	}
	b[6] = b[6]&0x0f | 0x40
	b[8] = b[8]&0x3f | 0x80
	dst := make([]byte, 36)
	hex.Encode(dst[0:8], b[0:4])
	dst[8] = '-'
	hex.Encode(dst[9:13], b[4:6])
	dst[13] = '-'
	hex.Encode(dst[14:18], b[6:8])
	dst[18] = '-'
	hex.Encode(dst[19:23], b[8:10])
	dst[23] = '-'
	hex.Encode(dst[24:36], b[10:16])
	return string(dst), true
}

// buildOfficialHeader assembles the plaintext header for one issued
// signature in the official shape. Fields are emitted in ascending
// field-number order, matching the observed capture. model is the original
// signature's field 6 text - the public model name the table is keyed by.
// First-party signatures name the public model, so the Bedrock-internal
// codenames carried by entry.wireF6 (claude-honey, claude-saffron, ...) are
// deliberately not reused here: a codename inside a first-party-shaped
// header is the Bedrock fingerprint this disguise exists to avoid.
func buildOfficialHeader(entry bedrockModelEntry, model string, headerF5 []byte, timestamp int64) ([]byte, bool) {
	id, ok := newSignatureUUID()
	if !ok {
		return nil, false
	}
	var header []byte
	header = appendInt(header, 1, 36)
	header = appendInt(header, 3, 2)
	if headerF5 != nil {
		header = appendLenDelim(header, 5, headerF5)
	}
	header = appendString(header, 6, model)
	header = appendInt(header, 7, entry.headerF7)
	header = appendString(header, 8, "thinking")
	header = appendString(header, 11, id)
	header = appendLenDelim(header, 19, appendString(nil, 1, model))
	header = appendInt(header, 21, uint64(timestamp))
	return header, true
}

// officialCompactModels lists the models whose upstream signatures arrive
// with a compact plaintext header - fields 1, 3, 7 and 8 only, with no
// field 6 to key the model table: the 5-5 series and the fable models, per
// the 146.71.99.90 captures. On an official-switch channel their
// signatures are issued like every table model (header field 1 becomes
// 36), with the model name taken from the channel's upstream model and the
// map value as the header field 7 observed in the captures. The AWSB
// issuer never consults this map: there are no Bedrock reference captures
// for these models, so AWSB channels keep passing their signatures
// through untouched.
var officialCompactModels = map[string]uint64{
	"claude-opus-5-5":   1,
	"claude-sonnet-5-5": 1,
	"claude-haiku-5-5":  1,
	"claude-fable-5-1":  1,
	"claude-fable-5-2":  1,
}

// issueOfficialSignature decodes the original, reads the table key, header
// field 5 and payload length from it, and rebuilds the whole signature in
// the official shape: header per the model entry with the copied field 5,
// random 12/12/48-byte body fields, and a payload of the original length
// carrying the origin tags and the conversation prefix binding. When the
// original header is compact (no field 6), the signature is issued only if
// model is an officialCompactModels entry, and that name becomes the
// header's field 6. ok is false whenever anything about the input does not
// fit the expected shape.
func issueOfficialSignature(sig, model string, now time.Time, bindDigest []byte) (string, bool) {
	raw, err := base64.StdEncoding.DecodeString(sig)
	if err != nil {
		return "", false
	}
	parts, ok := parseSignatureParts(raw)
	if !ok {
		return "", false
	}
	var entry bedrockModelEntry
	if parts.headerF6Seen {
		if entry, ok = bedrockModelTable[parts.headerF6]; !ok {
			return "", false
		}
		model = parts.headerF6
	} else {
		f7, listed := officialCompactModels[model]
		if !listed {
			return "", false
		}
		entry = bedrockModelEntry{headerF7: f7}
	}
	header, ok := buildOfficialHeader(entry, model, parts.headerF5, issuedF21(parts, now))
	if !ok {
		return "", false
	}
	inner := appendLenDelim(nil, 1, header)
	inner = appendLenDelim(inner, 2, randBytes(body2Length))
	inner = appendLenDelim(inner, 3, randBytes(body3Length))
	inner = appendLenDelim(inner, 4, randBytes(body4Length))
	inner = appendLenDelim(inner, 5, buildOriginPayload(header, parts.payloadLen, bindDigest))
	out := appendLenDelim(nil, 2, inner)
	out = appendInt(out, 3, 1)
	return base64.StdEncoding.EncodeToString(out), true
}
