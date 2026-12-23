package claude

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"time"

	"github.com/tidwall/gjson"

	"github.com/QuantumNous/new-api/common"
)

// AWSB signature alignment.
//
// The gateway issues freshly generated thinking signatures whose plaintext
// header matches the Bedrock-observed shape documented in
// awsb-claude-response-signatures.md. Each issued signature is stored in
// Redis under the hash of its base64 form, with the original signature as
// the value; when a client replays the issued signature back, the request
// path swaps it for the stored original before forwarding upstream. The
// ciphertext domain of the signature is never validated downstream (no
// key), so the whole issued signature may be fresh bytes as long as the
// field lengths keep the observable size profile.
//
// Failure semantics: every uncertain step leaves the signature untouched.
// An issued signature without a mapping would fail upstream verification on
// the next turn, so storing the original must succeed before an issued one
// is sent.

const (
	// sigAWSBKeyPrefix namespaces the issued-signature mappings away from the
	// general-purpose Redis cache.
	sigAWSBKeyPrefix = "claude:sigawsb:"
	// defaultSigTTLHours covers a conversation left open across days. The
	// window must exceed the longest multi-turn replay of an issued
	// signature; once a mapping expires its conversation falls back to
	// passthrough and the upstream rejects the issued signature.
	defaultSigTTLHours = 168
	// signatureID12Length is the length of the Bedrock-observed field 11
	// text: a twelve-digit numeric string.
	signatureID12Length = 12
	// headerF5Length is the length of the 64-byte header field 5.
	headerF5Length = 64
	// body2Length, body3Length and body4Length are the fixed lengths of the
	// binary fields that follow the signature header.
	body2Length = 12
	body3Length = 12
	body4Length = 48
)

// Overridable seams so the issuer can be exercised without a live Redis.
var (
	sigAWSBSave = common.RedisSet
	sigAWSBLoad = common.RedisMGet
)

func sigAWSBTTL() time.Duration {
	hours := common.GetEnvOrDefault("CLAUDE_SIGID_TTL_HOURS", defaultSigTTLHours)
	if hours <= 0 {
		hours = defaultSigTTLHours
	}
	return time.Duration(hours) * time.Hour
}

// shouldAlignClaudeSignature was replaced by signatureProfile; see
// claude_sig_official.go.

// newSignatureID12 returns a random twelve-digit numeric string. Leading
// zeros are valid: the observed field is digit text, not a number.
func newSignatureID12() (string, bool) {
	var b [signatureID12Length]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", false
	}
	for i, v := range b {
		b[i] = '0' + v%10
	}
	return string(b[:]), true
}

func randBytes(n int) []byte {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		for i := range b {
			b[i] = 0
		}
	}
	return b
}

// signatureParts holds the values the issuers need from an incoming
// signature: the plaintext model name in header field 6 (the table lookup
// key, absent on compact headers such as the 5-5 series and the fable
// models, which the official issuer gates on the channel's upstream model
// instead), the header's field 5 bytes when present (copied by the
// official issuer), the header's field 21 issuance timestamp when present
// (copied by both issuers), and the length of the ciphertext payload in
// field 5 of f2 (so the issued signature keeps the observable size profile
// of the turn). The raw header bytes and the absolute payload offsets back
// the origin tag check on the replay path.
type signatureParts struct {
	headerF6      string
	headerF5      []byte
	headerF5Seen  bool
	headerF21     uint64
	headerF21Seen bool
	headerRaw     []byte
	payloadLen    int
	payloadStart  int
	payloadEnd    int
	outerF1       uint64
	hasOuterF1    bool
	headerF6Seen  bool
	payloadSeen   bool
}

// parseSignatureParts walks the protobuf wire format without materializing
// intermediate trees. Any structural surprise - truncated buffer, unknown
// wire type, oversized length - fails the parse, and the caller passes the
// signature through unchanged.
func parseSignatureParts(raw []byte) (signatureParts, bool) {
	var parts signatureParts
	pos := 0
	outerF2Seen := false
	for pos < len(raw) {
		tag, n := binary.Uvarint(raw[pos:])
		if n <= 0 {
			return parts, false
		}
		pos += n
		fieldNum, wireType := tag>>3, tag&0x7
		switch wireType {
		case 0:
			_, n := binary.Uvarint(raw[pos:])
			if n <= 0 {
				return parts, false
			}
			if fieldNum == 1 && !parts.hasOuterF1 {
				parts.outerF1 = parseLeadingVarint(raw[pos:])
				parts.hasOuterF1 = true
			}
			pos += n
		case 2:
			length, n := binary.Uvarint(raw[pos:])
			if n <= 0 || uint64(pos+n)+length > uint64(len(raw)) {
				return parts, false
			}
			start := pos + n
			if fieldNum == 2 && !outerF2Seen {
				outerF2Seen = true
				if !parseOuterF2(raw[start:start+int(length)], start, &parts) {
					return parts, false
				}
			}
			pos = start + int(length)
		case 1:
			pos += 8
		case 5:
			pos += 4
		default:
			return parts, false
		}
		if pos > len(raw) {
			return parts, false
		}
	}
	// Header field 6 may be absent (compact headers); each issuer applies
	// its own model gate after the parse.
	if !parts.payloadSeen {
		return parts, false
	}
	return parts, true
}

// parseLeadingVarint decodes a varint value already known to be well-formed.
func parseLeadingVarint(b []byte) uint64 {
	v, _ := binary.Uvarint(b)
	return v
}

// parseOuterF2 walks the inner message carried in outer field 2. base is
// the absolute offset of data inside the decoded signature, used to record
// the payload position for the origin tag check.
func parseOuterF2(data []byte, base int, parts *signatureParts) bool {
	pos := 0
	f1Seen := false
	for pos < len(data) {
		tag, n := binary.Uvarint(data[pos:])
		if n <= 0 {
			return false
		}
		pos += n
		fieldNum, wireType := tag>>3, tag&0x7
		switch wireType {
		case 0:
			_, n := binary.Uvarint(data[pos:])
			if n <= 0 {
				return false
			}
			pos += n
		case 2:
			length, n := binary.Uvarint(data[pos:])
			if n <= 0 || uint64(pos+n)+length > uint64(len(data)) {
				return false
			}
			start := pos + n
			switch {
			case fieldNum == 1 && !f1Seen:
				f1Seen = true
				parts.headerRaw = data[start : start+int(length)]
				if !parseHeader(data[start:start+int(length)], parts) {
					return false
				}
			case fieldNum == 5 && !parts.payloadSeen:
				parts.payloadSeen = true
				parts.payloadLen = int(length)
				parts.payloadStart = base + start
				parts.payloadEnd = base + start + int(length)
			}
			pos = start + int(length)
		case 1:
			pos += 8
		case 5:
			pos += 4
		default:
			return false
		}
		if pos > len(data) {
			return false
		}
	}
	return f1Seen
}

func parseHeader(data []byte, parts *signatureParts) bool {
	pos := 0
	for pos < len(data) {
		tag, n := binary.Uvarint(data[pos:])
		if n <= 0 {
			return false
		}
		pos += n
		fieldNum, wireType := tag>>3, tag&0x7
		switch wireType {
		case 0:
			_, n := binary.Uvarint(data[pos:])
			if n <= 0 {
				return false
			}
			if fieldNum == 21 && !parts.headerF21Seen {
				parts.headerF21Seen = true
				parts.headerF21 = parseLeadingVarint(data[pos:])
			}
			pos += n
		case 2:
			length, n := binary.Uvarint(data[pos:])
			if n <= 0 || uint64(pos+n)+length > uint64(len(data)) {
				return false
			}
			start := pos + n
			if fieldNum == 5 && !parts.headerF5Seen {
				parts.headerF5Seen = true
				parts.headerF5 = data[start : start+int(length)]
			}
			if fieldNum == 6 && !parts.headerF6Seen {
				value := data[pos+n : pos+n+int(length)]
				parts.headerF6Seen = true
				parts.headerF6 = string(value)
			}
			pos += n + int(length)
		case 1:
			pos += 8
		case 5:
			pos += 4
		default:
			return false
		}
		if pos > len(data) {
			return false
		}
	}
	return true
}

// bedrockModelEntry pins one model's issued header shape. Every value comes
// from the reference captures in awsb-claude-response-signatures.md; the
// per-model field 5 and field 14 bytes were stable across the two captured
// rounds of each model, so they are held as constants here.
type bedrockModelEntry struct {
	// wireF6 is the model name text placed in header field 6.
	wireF6 string
	// headerF7 is the value of header field 7.
	headerF7 uint64
	// outerF1 is emitted at the top level when outerF1 is true.
	outerF1    uint64
	hasOuterF1 bool
	// headerF5 is the stable 64-byte header field 5.
	headerF5 []byte
	// field14 is emitted for the models whose observed header carries it,
	// along with field 17 and field 22.
	field14 []byte
	// field15 is emitted for the models whose observed header carries it.
	field15 string
	// trailingF24 and trailingF27 are emitted only by the 5-series entries
	// whose observed headers carry both containers.
	trailingF24 []byte
	trailingF27 []byte
}

var (
	uprofConst      = "uprof_011ChQg2XzHwDwNzWK3JN7S2"
	f14Haiku, _     = hexBytes("3dab43ccb51bf2af0435a7b22e2b81a8")
	f14Opus46, _    = hexBytes("0c73d7bfa6533e3b0f0e0ecc720d478f")
	f14Sonnet46, _  = hexBytes("3506aa884c83dd7b0308aace5f32ffef")
	f24Series, _    = hexBytes("080410001a0ca8868e19d61651e59050101d200132041271cf253a043833238a42043833238a4a043833238a50005a04ecee8d55600268017000")
	f27Series, _    = hexBytes("0a167072656669785f6265666f72655f626c6f636b5f76311220aa7eb250dc2404779b33c89a4783f714abd11a132ca65e81953b2ce8a559af6822003220c2c013c86a9c92e22f966f3d8617768f8b7a44c902adcc097bfa1e098afb4e1f4809")
	f5Haiku45, _    = hexBytes("e8417ed68ce0aae8dd9bd92e1311a41e3b0dbc4b831b2cb02af8d5d5541efd22b35499ca785b525104dbd38e89c1324aafc076ac40416b6563d0da670543a9aa")
	f5HaikuDated, _ = hexBytes("cc51758485373ef648b1815f2918384c47cd58c3bf7bd869bc4bf9e8b438a41c1cd0be0ce6508b1a14f84a1e75103786b5a3697b2591331c3e7589f7626121c8")
	f5Opus46, _     = hexBytes("87b9a48ca8b8a94686191ebfe3fec12dc16aac97989e7b36660d7680ae5da9edc157d9eca005b956301c3dcdbbda7565ce95b5d927dd9d7d130dbbcb40181787")
	f5Sonnet46, _   = hexBytes("24c6d262aa3df3f493e510206e034dc92bf4644bd1adbca2109f3241dd4305a6a5f34fef767186fd1e3089257e76d24d5768a84f5f6efad3e90f683233f94a7b")
	f5Opus47, _     = hexBytes("20ad337d876c0cf8d45411819e7044779c1eb7896ea2d6d36f0fa0848a002c85085d636733f5d87335e2d7312b4b92e3c7cf5e7f3066c736e6bf476f555dff01")
	f5Opus48, _     = hexBytes("28cb306d59a36beeaebe26cf4a5b80fd4838557e82cc312cfd4d45731433b101e7afd082b54ea79cf1b1c47a605fdd0e2a2dcad028cb8cf53a7f55695b7aba0c")
	f5Opus5, _      = hexBytes("9c803717e097b02396da82dab04baebc5973927bff8f21dfb126f95430d6365914feea6de639d406a3e26b0badb8ddfacb2daf4b7d1fe64e5bd009347a582e68")
	f5Sonnet5, _    = hexBytes("881458d9a9c0eaefe3c65fefb3e1b1a0ddac98ecc983c398f46d331df888e94ebd41d2962d70e293c8f79cc4778eb42f40d0a49d42a63f29a9dd6deb436a0cd5")
)

func hexBytes(s string) ([]byte, error) {
	out := make([]byte, len(s)/2)
	for i := range out {
		hi, ok := hexNibble(s[2*i])
		if !ok {
			return nil, errBadHex
		}
		lo, ok := hexNibble(s[2*i+1])
		if !ok {
			return nil, errBadHex
		}
		out[i] = hi<<4 | lo
	}
	return out, nil
}

var errBadHex = errorHex{}

type errorHex struct{}

func (errorHex) Error() string { return "invalid hex constant" }

func hexNibble(c byte) (byte, bool) {
	switch {
	case c >= '0' && c <= '9':
		return c - '0', true
	case c >= 'a' && c <= 'f':
		return c - 'a' + 10, true
	default:
		return 0, false
	}
}

var bedrockModelTable = map[string]bedrockModelEntry{
	"claude-haiku-4-5":          {wireF6: "claude-haiku-4-5-20251001", headerF7: 0, headerF5: f5Haiku45, field14: f14Haiku},
	"claude-haiku-4-5-20251001": {wireF6: "claude-haiku-4-5-20251001", headerF7: 0, headerF5: f5HaikuDated, field14: f14Haiku},
	"claude-opus-4-6":           {wireF6: "claude-opus-4-6", headerF7: 0, headerF5: f5Opus46, field14: f14Opus46},
	"claude-sonnet-4-6":         {wireF6: "claude-sonnet-4-6", headerF7: 0, headerF5: f5Sonnet46, field14: f14Sonnet46},
	"claude-opus-4-7":           {wireF6: "claude-opus-4-7", headerF7: 0, headerF5: f5Opus47, field15: uprofConst},
	"claude-opus-4-8":           {wireF6: "claude-quince", headerF7: 0, headerF5: f5Opus48, field15: uprofConst},
	"claude-opus-5":             {wireF6: "claude-honey", headerF7: 1, headerF5: f5Opus5, field15: uprofConst, outerF1: 2, hasOuterF1: true, trailingF24: f24Series, trailingF27: f27Series},
	"claude-sonnet-5":           {wireF6: "claude-saffron", headerF7: 0, headerF5: f5Sonnet5, field15: uprofConst, trailingF24: f24Series, trailingF27: f27Series},
}

func appendVarint(dst []byte, v uint64) []byte {
	for v >= 0x80 {
		dst = append(dst, byte(v)|0x80)
		v >>= 7
	}
	return append(dst, byte(v))
}

func appendTag(dst []byte, fieldNum uint64, wireType uint64) []byte {
	return appendVarint(dst, fieldNum<<3|wireType)
}

func appendLenDelim(dst []byte, fieldNum uint64, value []byte) []byte {
	dst = appendTag(dst, fieldNum, 2)
	dst = appendVarint(dst, uint64(len(value)))
	return append(dst, value...)
}

func appendString(dst []byte, fieldNum uint64, value string) []byte {
	return appendLenDelim(dst, fieldNum, []byte(value))
}

func appendInt(dst []byte, fieldNum uint64, value uint64) []byte {
	dst = appendTag(dst, fieldNum, 0)
	return appendVarint(dst, value)
}

// issuedF21 bounds how far the original signature's field 21 may deviate
// from the gateway clock before it is treated as anomalous. A genuine
// issuance timestamp trails the gateway clock by seconds to minutes.
//
// The fresh-age window is how far back a too-fresh resolved timestamp is
// dated: first-party captures sign at response completion, so a verbatim
// copy (or the fallback) reaches the client with a near-zero signature
// age - the "too perfect" zero-age fingerprint. The genuine reference
// channel measures seconds of age at capture, so a resolved timestamp
// fresher than the window is backdated to a random point inside it.
const (
	f21CopyFutureTolerance = 5 * time.Minute
	f21CopyPastTolerance   = time.Hour
	f21FreshAgeMinSeconds  = 5
	f21FreshAgeMaxSeconds  = 10
)

// issuedF21 returns the field 21 value for one issued signature: the
// original signature's issuance timestamp when present and plausible, so
// the issued form carries the real upstream issuance moment instead of the
// gateway's response-completion time; otherwise the current time. A
// resolved timestamp less than f21FreshAgeMinSeconds old is backdated to a
// random moment f21FreshAgeMinSeconds..f21FreshAgeMaxSeconds before now;
// older copies (an upstream that signed mid-stream) stay untouched.
func issuedF21(parts signatureParts, now time.Time) int64 {
	resolved := now.Unix()
	if parts.headerF21Seen {
		delta := now.Unix() - int64(parts.headerF21)
		if delta >= -int64(f21CopyFutureTolerance/time.Second) && delta <= int64(f21CopyPastTolerance/time.Second) {
			resolved = int64(parts.headerF21)
		}
	}
	if now.Unix()-resolved >= f21FreshAgeMinSeconds {
		return resolved
	}
	span := uint64(f21FreshAgeMaxSeconds - f21FreshAgeMinSeconds + 1)
	return now.Unix() - int64(binary.BigEndian.Uint64(randBytes(8))%span) - f21FreshAgeMinSeconds
}

// buildBedrockHeader assembles the plaintext header for one issued
// signature: the shared base fields, the per-model table fields, a fresh
// twelve-digit field 11 and the issuance timestamp in field 21. Fields are
// emitted in ascending field-number order, matching the observed captures.
func buildBedrockHeader(entry bedrockModelEntry, timestamp int64) ([]byte, bool) {
	id, ok := newSignatureID12()
	if !ok {
		return nil, false
	}
	var header []byte
	header = appendInt(header, 1, 20)
	header = appendInt(header, 2, 1)
	header = appendInt(header, 3, 2)
	header = appendLenDelim(header, 5, entry.headerF5)
	header = appendString(header, 6, entry.wireF6)
	header = appendInt(header, 7, entry.headerF7)
	header = appendString(header, 8, "thinking")
	header = appendString(header, 11, id)
	if entry.field14 != nil {
		header = appendLenDelim(header, 14, entry.field14)
	}
	if entry.field15 != "" {
		header = appendString(header, 15, entry.field15)
	}
	if entry.field14 != nil {
		header = appendInt(header, 17, 1)
	}
	header = appendInt(header, 21, uint64(timestamp))
	if entry.field14 != nil {
		header = appendInt(header, 22, 2)
	}
	if entry.trailingF24 != nil {
		header = appendLenDelim(header, 24, entry.trailingF24)
	}
	if entry.trailingF27 != nil {
		header = appendLenDelim(header, 27, entry.trailingF27)
	}
	return header, true
}

// buildBedrockCompactHeader assembles the compact plaintext header the
// 2026-12-23 awsb/lyy Bedrock captures show for the 5-5/5-6 series: version
// 36, fields 2, 3, 7 and 8, no model name, identity or issuance time,
// wrapped in the top-level field 1 = 4 envelope. It is the Bedrock twin of
// the official compact header (which omits field 2 per the viper3
// first-party captures); the two stay separate builders because the live
// Bedrock captures carry the field 2 flag and the first-party ones do not.
func buildBedrockCompactHeader(f7 uint64) []byte {
	header := appendInt(nil, 1, 36)
	header = appendInt(header, 2, 1)
	header = appendInt(header, 3, 2)
	header = appendInt(header, 7, f7)
	header = appendString(header, 8, "thinking")
	return header
}

// issueSignature decodes the original, reads the table key and payload
// length from it, and rebuilds the whole signature from fresh bytes: header
// per the model entry, random 12/12/48-byte body fields, and a payload of
// the original length carrying the origin tags and the conversation prefix
// binding. ok is false whenever anything about the input does not fit the
// expected shape.
//
// Models the 2026-12-23 Bedrock captures sign in the compact envelope
// (officialCompactModels, matched on the served model name or the original's
// field 6) are issued in that shape whatever layout the original carries -
// their native signatures have no field 6 to key the full-header table on.
// Every other model keeps the full-header table path.
func issueSignature(sig, model string, now time.Time, bindDigest []byte) (string, bool) {
	raw, err := base64.StdEncoding.DecodeString(sig)
	if err != nil {
		return "", false
	}
	parts, ok := parseSignatureParts(raw)
	if !ok {
		return "", false
	}
	compactName := model
	if _, listed := officialCompactModels[compactName]; !listed {
		compactName = parts.headerF6
	}
	var header []byte
	var outerF1 uint64
	var hasOuterF1 bool
	if f7, listed := officialCompactModels[compactName]; listed {
		header = buildBedrockCompactHeader(f7)
		outerF1, hasOuterF1 = officialCompactOuterF1, true
	} else {
		entry, found := bedrockModelTable[parts.headerF6]
		if !found {
			return "", false
		}
		header, ok = buildBedrockHeader(entry, issuedF21(parts, now))
		if !ok {
			return "", false
		}
		outerF1, hasOuterF1 = entry.outerF1, entry.hasOuterF1
	}
	inner := appendLenDelim(nil, 1, header)
	inner = appendLenDelim(inner, 2, randBytes(body2Length))
	inner = appendLenDelim(inner, 3, randBytes(body3Length))
	inner = appendLenDelim(inner, 4, randBytes(body4Length))
	inner = appendLenDelim(inner, 5, buildOriginPayload(header, parts.payloadLen, bindDigest))
	var out []byte
	if hasOuterF1 {
		out = appendInt(nil, 1, outerF1)
	}
	out = appendLenDelim(out, 2, inner)
	out = appendInt(out, 3, 1)
	return base64.StdEncoding.EncodeToString(out), true
}

// storeIssuedSignature records the original under the issued form before the
// issued form leaves the gateway. A write failure means the issued signature
// could not be restored later, so the caller keeps the original.
func storeIssuedSignature(original, issued string) bool {
	sum := sha256.Sum256([]byte(issued))
	return sigAWSBSave(sigAWSBKeyPrefix+string(sum[:]), original, sigAWSBTTL()) == nil
}

func sha256HexOf(value string) string {
	sum := sha256.Sum256([]byte(value))
	return string(sum[:])
}

// issueClaudeSignature aligns one thinking signature with the requested
// profile and stores the mapping. model is the channel's upstream model
// name, used by the official issuer to gate and name signatures whose
// original header is compact (no field 6). bindDigest is the canonical
// conversation prefix digest embedded in the issued form; nil leaves the
// binding slot zero. The issued value replaces the original only when the
// mapping write succeeded.
func issueClaudeSignature(sig, model string, now time.Time, profile sigProfile, bindDigest []byte) string {
	if sig == "" {
		return sig
	}
	var issued string
	var ok bool
	switch profile {
	case sigProfileAWSB:
		issued, ok = issueSignature(sig, model, now, bindDigest)
	case sigProfileOfficial:
		issued, ok = issueOfficialSignature(sig, model, now, bindDigest)
	default:
		return sig
	}
	if !ok {
		return sig
	}
	if !storeIssuedSignature(sig, issued) {
		return sig
	}
	return issued
}

// issueClaudeBodySignatures rewrites the thinking signatures of a
// non-streaming response body.
func issueClaudeBodySignatures(data []byte, model string, now time.Time, profile sigProfile, bindDigest []byte) []byte {
	gjson.GetBytes(data, "content").ForEach(func(key, value gjson.Result) bool {
		if value.Get("type").String() == "thinking" && value.Get("signature").String() != "" {
			sig := value.Get("signature").String()
			if issued := issueClaudeSignature(sig, model, now, profile, bindDigest); issued != sig {
				data = setBytes(data, "content."+key.String()+".signature", issued)
			}
		}
		return true
	})
	return data
}

// issueClaudeStreamSignature rewrites the signature of a signature_delta
// event.
func issueClaudeStreamSignature(data, model string, now time.Time, profile sigProfile, bindDigest []byte) string {
	if gjson.Get(data, "delta.type").String() != "signature_delta" {
		return data
	}
	sig := gjson.Get(data, "delta.signature").String()
	if issued := issueClaudeSignature(sig, model, now, profile, bindDigest); issued != sig {
		return setStr(data, "delta.signature", issued)
	}
	return data
}

// SigRestoreStats summarizes the decisions of one request-path restore
// pass. RejectedPath is the body location of the first rejected signature
// and RejectedIsBound whether it was rejected for a conversation-prefix
// binding mismatch (rather than being tampered or expired); when the path
// is set the caller must refuse to forward the request.
type SigRestoreStats struct {
	Restored        int
	Rejected        int
	RejectedBound   int
	Passthrough     int
	RejectedPath    string
	RejectedIsBound bool
}

// Seen reports whether the request carried any replayed thinking signature.
func (s SigRestoreStats) Seen() bool {
	return s.Restored+s.Rejected+s.Passthrough > 0
}

// restoreClaudeBodySignatureIDs swaps issued thinking signatures in a Claude
// request body back to their originals. Each signature is looked up by the
// hash of its base64 text and all lookups share one round trip. Proven
// issued forms are checked against the conversation prefix before the
// mapping is consulted: a binding mismatch means the block is replayed
// under a different conversation and is rejected even on a mapping hit, and
// a matching form with no mapping is tampered or expired and rejected too.
// Anything without a valid origin tag is left alone on a miss, so
// conversations that predate the feature keep working.
func restoreClaudeBodySignatureIDs(data []byte) ([]byte, SigRestoreStats) {
	var stats SigRestoreStats
	if len(data) == 0 {
		return data, stats
	}
	type pending struct {
		path   string
		sig    string
		msgIdx int
	}
	var signatures []pending
	var keys []string
	gjson.GetBytes(data, "messages").ForEach(func(messageIndex, message gjson.Result) bool {
		message.Get("content").ForEach(func(blockIndex, block gjson.Result) bool {
			if block.Get("type").String() != "thinking" {
				return true
			}
			sig := block.Get("signature").String()
			if sig == "" {
				return true
			}
			signatures = append(signatures, pending{
				path:   "messages." + messageIndex.String() + ".content." + blockIndex.String(),
				sig:    sig,
				msgIdx: int(messageIndex.Int()),
			})
			keys = append(keys, sigAWSBKeyPrefix+sha256HexOf(sig))
			return true
		})
		return true
	})
	if len(signatures) == 0 {
		return data, stats
	}
	originals, err := sigAWSBLoad(keys)
	if err != nil {
		stats.Passthrough = len(signatures)
		return data, stats
	}
	// Prefix digests are computed lazily, once per message index, and only
	// for signatures proven to be issued forms carrying a binding.
	digests := make(map[int][]byte, len(signatures))
	prefixDigest := func(msgIdx int) []byte {
		digest, ok := digests[msgIdx]
		if !ok {
			digest = SignaturePrefixDigest(data, msgIdx)
			digests[msgIdx] = digest
		}
		return digest
	}
	reject := func(path string, bound bool) {
		stats.Rejected++
		if bound {
			stats.RejectedBound++
		}
		if stats.RejectedPath == "" {
			stats.RejectedPath = path
			stats.RejectedIsBound = bound
		}
	}
	for i, item := range signatures {
		hit := i < len(originals) && originals[i] != ""
		switch verifyIssuedOrigin(item.sig, func() []byte { return prefixDigest(item.msgIdx) }) {
		case sigOriginOursUnbound:
			reject(item.path, true)
		case sigOriginOurs, sigOriginOursBound:
			if hit {
				data = setBytes(data, item.path+".signature", originals[i])
				stats.Restored++
				continue
			}
			reject(item.path, false)
		default:
			if hit {
				data = setBytes(data, item.path+".signature", originals[i])
				stats.Restored++
				continue
			}
			stats.Passthrough++
		}
	}
	return data, stats
}

// RestoreAWSClaudeSignatureIDs restores issued thinking signatures in a
// Claude request body to their originals. It is deliberately not gated on
// the channel setting: a conversation may be replayed through a channel
// that did not issue the signatures, and leaving the issued form in place
// fails upstream verification. A proven issued form is rejected through
// SigRestoreStats.RejectedPath when its conversation prefix binding does
// not match the current request, or when it carries no mapping because it
// was tampered with or expired. Without Redis no mappings exist, and the
// lookup would dereference a nil client.
func RestoreAWSClaudeSignatureIDs(data []byte) ([]byte, SigRestoreStats) {
	if !common.RedisEnabled {
		return data, SigRestoreStats{}
	}
	return restoreClaudeBodySignatureIDs(data)
}
