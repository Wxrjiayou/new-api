package claude

import (
	"encoding/base64"
	"time"

	"github.com/QuantumNous/new-api/common"

	relaycommon "github.com/QuantumNous/new-api/relay/common"
)

// Official first-party signature alignment.
//
// The gateway issues freshly generated thinking signatures whose plaintext
// header matches the official-API-observed shape: header field 1 is 36,
// there is no field 2, field 11 carries the fixed organization UUID (real
// first-party accounts keep it byte-identical across signatures), the
// model name is repeated inside a field 19 container, and the Bedrock-only
// fields (14, 15, 17, 22) are absent. Field 5 has no per-model constant
// in the official capture, so it is copied from the original signature's
// header when present. Like the AWSB issuer, the body fields and payload
// are random bytes sized to the original, and the mapping is stored under
// the hash of the issued form so the request path can restore the
// original.
//
// The viper3 first-party reference (5000-signature-diff-analysis.md)
// shows two further shape tiers the issuer reproduces:
//
//   - Full-header models of the newer issuance partition carry extension
//     segments: field 10 (the plaintext internal codename, opus-5), fields
//     24/27 (the 58-byte config block and the 96-byte prefix-binding
//     block, opus-5/sonnet-5), field 28 (a flag varint, opus-4-6), and a
//     top-level field 1 envelope type (opus-5 → 2, the CAIS prefix).
//   - The 5-5 series and fable-5-1/5-2 sign in a compact envelope: header
//     fields 1 (=36), 3, 7 and 8 only, wrapped in top-level field 1 = 4
//     (the CAQS prefix), with no model name, digest, identity or issuance
//     time. They are issued compact whatever layout the original carries,
//     because the reference shape is keyed by model, not by the upstream
//     partition's choice.
//
// The extension bytes are verbatim from the viper3 reference signatures;
// none of them is validated by anyone - the issued form only ever faces
// the detector, since a replay restores the original before it goes
// upstream and an unmapped issued form is rejected at the gateway.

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
	case info.ChannelSetting.AWSBClaudeSignature || info.ChannelSetting.ForceBedrockFormat:
		return sigProfileAWSB
	default:
		return sigProfileNone
	}
}

// officialSignatureOrgUUID is the identity written into issued header
// field 11. Genuine first-party signatures carry the issuing organization's
// UUID there, byte-identical across every signature of one account (the
// viper3 captures show a single value across fifteen models); a per-
// signature random value there is a gateway fingerprint, so the issuer
// keeps this constant. It is a syntactically valid UUID v4, and being a
// single constant, all official-shape signatures share it until a
// per-upstream-key derivation replaces it.
const officialSignatureOrgUUID = "e7b3c94d-2a61-4f8b-95dc-40c8a6b21f7e"

// officialF24 and officialF27 are the extension segments the viper3
// reference signatures carry, byte-identical across every model of that
// capture (fable-5, opus-5, sonnet-5), decoded verbatim from the
// signatures embedded in 5000-signature-diff-analysis.md. Field 24 is the
// 58-byte config block (f1=4, f2=0, f3=12B, f4=1, f6/f7/f8/f9/f11=4B
// each, f10=0, f12=2, f13=1, f14=0); field 27 is the 96-byte
// prefix-binding block ("prefix_before_block_v1" plus two 32-byte
// digests). They are structurally identical to the Bedrock-captured
// f24Series/f27Series in claude_sig_awsb.go, which stay untouched: the
// official profile emits these viper3 bytes, the AWSB profile its own.
var (
	officialF24, _ = hexBytes("080410001a0c02da8a034f370555120426ad200132041271cf253a043833238a42043833238a4a043833238a50005a04d905e156600268017000")
	officialF27, _ = hexBytes("0a167072656669785f6265666f72655f626c6f636b5f7631122064f2559dd21d99fc40b817c28ca59643d411f03d94e758d17fae0e9c2ac7309822003220c2c013c86a9c92e22f966f3d8617768f8b7a44c902adcc097bfa1e098afb4e1f4809")
)

// officialHeaderExtras carries the viper3 extension fields for one
// full-header model, keyed by the public model name (the table key and
// the original signature's field 6). The zero value adds nothing, so
// models absent from the map issue the base official shape. A map entry
// for a model without a bedrockModelTable entry (fable-5: no Bedrock
// reference captures) makes the official issuer sign it from the viper3
// shape alone, using headerF7 below; the AWSB issuer never consults this
// map and keeps passing such models through.
type officialHeaderExtras struct {
	// headerF7 is the header field 7 value for models known only from the
	// viper3 captures (no Bedrock table entry).
	headerF7 uint64
	// f10 is the plaintext internal model codename; only opus-5 carries
	// one in the viper3 captures (MYCRO_MODEL_HEDGEHOG). Unlike the
	// Bedrock wireF6 codenames this is a first-party field of the newer
	// issuance partition, and the reference shows it alongside the public
	// model name in field 6.
	f10 string
	// f24 and f27 are the new-partition extension segments.
	f24 []byte
	f27 []byte
	// f28 is a flag varint; opus-4-6 carries f28=1.
	f28    uint64
	hasF28 bool
	// outerF1 is the top-level envelope type number; opus-5 carries 2
	// (the CAIS base64 prefix). Models without it start directly with
	// the field 2 envelope (the E base64 prefixes).
	outerF1    uint64
	hasOuterF1 bool
}

var officialModelExtras = map[string]officialHeaderExtras{
	"claude-opus-5":   {f10: "MYCRO_MODEL_HEDGEHOG", f24: officialF24, f27: officialF27, outerF1: 2, hasOuterF1: true},
	"claude-sonnet-5": {f24: officialF24, f27: officialF27},
	"claude-opus-4-6": {f28: 1, hasF28: true},
	// fable-5 has no Bedrock reference: the official issuer signs it from
	// the viper3 capture alone (CAIS envelope, f24/f27, field 7 = 1, no
	// field 10). The live 5000 upstream passes its native shape through
	// today: header version 16, a per-signature random nonce in field 11
	// and no f19/f21/f24/f27 - all of which this entry replaces with the
	// reference shape.
	"claude-fable-5": {headerF7: 1, f24: officialF24, f27: officialF27, outerF1: 2, hasOuterF1: true},
}

// buildOfficialHeader assembles the plaintext header for one issued
// signature in the official full shape. Fields are emitted in ascending
// field-number order, matching the observed capture. model is the original
// signature's field 6 text - the public model name the table is keyed by.
// First-party signatures name the public model, so the Bedrock-internal
// codenames carried by entry.wireF6 (claude-honey, claude-saffron, ...) are
// deliberately not reused here: a codename inside a first-party-shaped
// header is the Bedrock fingerprint this disguise exists to avoid. The
// viper3 extension fields ride in ascending order: field 10 between the
// marker and the identity, fields 24/27/28 after the issuance time.
func buildOfficialHeader(entry bedrockModelEntry, extras officialHeaderExtras, model string, headerF5 []byte, timestamp int64) []byte {
	var header []byte
	header = appendInt(header, 1, 36)
	header = appendInt(header, 3, 2)
	if headerF5 != nil {
		header = appendLenDelim(header, 5, headerF5)
	}
	header = appendString(header, 6, model)
	header = appendInt(header, 7, entry.headerF7)
	header = appendString(header, 8, "thinking")
	if extras.f10 != "" {
		header = appendString(header, 10, extras.f10)
	}
	header = appendString(header, 11, officialSignatureOrgUUID)
	header = appendLenDelim(header, 19, appendString(nil, 1, model))
	header = appendInt(header, 21, uint64(timestamp))
	if extras.f24 != nil {
		header = appendLenDelim(header, 24, extras.f24)
	}
	if extras.f27 != nil {
		header = appendLenDelim(header, 27, extras.f27)
	}
	if extras.hasF28 {
		header = appendInt(header, 28, extras.f28)
	}
	return header
}

// officialCompactOuterF1 is the top-level envelope type number the viper3
// captures show on every compact signature (base64 prefix CAQS).
const officialCompactOuterF1 = 4

// buildOfficialCompactHeader assembles the compact plaintext header the
// viper3 reference shows for the 5-5 series and fable-5-1/5-2: version 36,
// fields 3, 7 and 8 only - no model name, digest, identity or issuance
// time. The 146.71.99.90 upstream signs the same models with header
// version 19/20; the reference shape wins.
func buildOfficialCompactHeader(f7 uint64) []byte {
	header := appendInt(nil, 1, 36)
	header = appendInt(header, 3, 2)
	header = appendInt(header, 7, f7)
	header = appendString(header, 8, "thinking")
	return header
}

// officialCompactModels lists the models the 2026-12-23 captures sign in
// the compact envelope - the 5-5 series, the 5-6 series and fable-5-1/5-2.
// Both issuers consult this map: on an official-switch channel their
// signatures are issued in the first-party compact shape (header fields
// 1/3/7/8, top-level field 1 = 4), on an AWSB-switch channel in the Bedrock
// compact shape (the same envelope plus the header field 2 flag the live
// awsb/lyy captures carry), whatever layout the original carries: older
// upstream partitions send a compact header without field 6, the e7b3c94d
// partition sends a full header, and the issued form follows the reference
// either way. The map value is the header field 7 the captures show (1 for
// all of them).
var officialCompactModels = map[string]uint64{
	"claude-opus-5-5":   1,
	"claude-sonnet-5-5": 1,
	"claude-opus-5-6":   1,
	"claude-sonnet-5-6": 1,
	"claude-haiku-5-5":  1,
	"claude-fable-5-1":  1,
	"claude-fable-5-2":  1,
}

// issueOfficialSignature decodes the original, reads the table key, header
// field 5 and payload length from it, and rebuilds the whole signature in
// the official shape: random 12/12/48-byte body fields and a payload of
// the original length carrying the origin tags and the conversation prefix
// binding. Compact-envelope models (officialCompactModels, matched on the
// served model name or the original's field 6) get the compact header and
// the top-level field 1 = 4 envelope. Every other model is keyed by the
// original's field 6, or the served model name when the original header
// carries none: a bedrockModelTable hit signs the base shape with its
// officialModelExtras extensions, and a model known only to
// officialModelExtras (fable-5, no Bedrock reference) signs from the
// viper3 shape alone. Anything matching neither passes through. ok is
// false whenever the input does not fit the expected shape.
func issueOfficialSignature(sig, model string, now time.Time, bindDigest []byte) (string, bool) {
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
		header = buildOfficialCompactHeader(f7)
		outerF1, hasOuterF1 = officialCompactOuterF1, true
	} else {
		name := parts.headerF6
		if !parts.headerF6Seen {
			name = model
		}
		extras, official := officialModelExtras[name]
		entry, found := bedrockModelTable[name]
		if !found {
			if !official {
				return "", false
			}
			entry = bedrockModelEntry{headerF7: extras.headerF7}
		}
		header = buildOfficialHeader(entry, extras, name, parts.headerF5, issuedF21(parts, now))
		outerF1, hasOuterF1 = extras.outerF1, extras.hasOuterF1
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
