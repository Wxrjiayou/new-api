"""Authorized, low-volume probe for third-party Claude thinking signatures.

Live requests require --yes and channel keys from the environment. Captures
contain the complete conversation and response; keep them private and never
commit them. The console report contains metadata and decoded fields only.
Offline structural analysis has no third-party dependencies.
"""

from __future__ import annotations

import argparse
import base64
import copy
from collections import Counter, defaultdict
from datetime import datetime, timezone
import hashlib
import json
import os
from pathlib import Path
import re
import sys
import tempfile
from typing import Any

import requests


DEFAULT_CHANNELS = {
    "awsb": "https://awsbedrockapi.com",
    "lyy": "https://api.lyyueqian.tech",
}
DEFAULT_MODEL = "claude-sonnet-4-6"
QUESTION = "请逐步分析：为什么人类会建立道德规范？请给出简明但完整的回答。"
FOLLOW_UP = "基于上一轮回答，继续分析一个反例。"
TIMESTAMP_RE = re.compile(r"^\d{9,13}$")
DIGITS_12_RE = re.compile(r"^\d{12}$")
UUID_RE = re.compile(
    r"^[0-9a-f]{8}-[0-9a-f]{4}-[1-5][0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$",
    re.IGNORECASE,
)


class WireError(ValueError):
    pass


def read_varint(raw: bytes, pos: int) -> tuple[int, int]:
    value = 0
    for shift in range(0, 70, 7):
        if pos >= len(raw):
            raise WireError("truncated varint")
        byte = raw[pos]
        pos += 1
        value |= (byte & 0x7F) << shift
        if byte < 0x80:
            return value, pos
    raise WireError("oversized varint")


def parse_fields(raw: bytes, depth: int = 0) -> list[dict[str, Any]]:
    """Parse one protobuf message without recursively guessing byte fields."""
    if depth > 32:
        raise WireError("protobuf nesting limit exceeded")
    fields = []
    pos = 0
    while pos < len(raw):
        tag, pos = read_varint(raw, pos)
        number, wire = tag >> 3, tag & 7
        if number == 0:
            raise WireError("invalid field zero")
        field: dict[str, Any] = {"field": number, "wire": wire}
        if wire == 0:
            field["value"], pos = read_varint(raw, pos)
        elif wire == 1:
            end = pos + 8
            if end > len(raw):
                raise WireError("truncated fixed64")
            field["hex"] = raw[pos:end].hex()
            pos = end
        elif wire == 2:
            size, pos = read_varint(raw, pos)
            end = pos + size
            if end > len(raw):
                raise WireError("truncated length-delimited field")
            field["bytes"] = raw[pos:end]
            pos = end
        elif wire == 5:
            end = pos + 4
            if end > len(raw):
                raise WireError("truncated fixed32")
            field["hex"] = raw[pos:end].hex()
            pos = end
        else:
            raise WireError(f"unsupported wire type {wire}")
        fields.append(field)
    return fields


def field_shape(fields: list[dict[str, Any]]) -> list[str]:
    return [f"{item['field']}:{item['wire']}" for item in fields]


def safe_text(raw: bytes) -> str | None:
    try:
        text = raw.decode("utf-8")
    except UnicodeDecodeError:
        return None
    if text and all(char.isprintable() for char in text):
        return text
    return None


def describe_value(value: Any) -> Any:
    if isinstance(value, int):
        result: dict[str, Any] = {"varint": value}
        text = str(value)
        if TIMESTAMP_RE.fullmatch(text):
            try:
                seconds = value if value < 10_000_000_000 else value / 1000
                result["utc_if_timestamp"] = datetime.fromtimestamp(
                    seconds, timezone.utc
                ).isoformat()
            except (OverflowError, OSError, ValueError):
                pass
        return result
    text = safe_text(value)
    if text is not None:
        kind = "utf8"
        if DIGITS_12_RE.fullmatch(text):
            kind = "digits_12"
        elif UUID_RE.fullmatch(text):
            kind = "uuid"
        return {"kind": kind, "text": text, "length": len(value)}
    return {
        "kind": "binary",
        "length": len(value),
        "sha256_16": hashlib.sha256(value).hexdigest()[:16],
        "hex_preview": value[:24].hex(),
    }


def walk_signature(raw: bytes, depth: int = 0) -> dict[str, Any]:
    """Walk the observed envelope: outer 2 -> header 1, payload 5.

    Unknown additional fields stay visible in each shape and scalar summary.
    Arbitrary ciphertext is never recursively parsed as protobuf.
    """
    outer = parse_fields(raw, depth)
    result: dict[str, Any] = {
        "raw_bytes": len(raw),
        "outer_shape": field_shape(outer),
        "fields": {},
        "header": {},
        "payload_bytes": None,
    }
    for index, item in enumerate(outer):
        if item["wire"] == 2:
            result["fields"][f"2[{index}]"] = {
                "length": len(item["bytes"]),
                "sha256_16": hashlib.sha256(item["bytes"]).hexdigest()[:16],
            }
        else:
            value = item.get("value", item.get("hex"))
            result["fields"][f"{item['field']}[{index}]"] = describe_value(value)
    first_inner = next(
        (item for item in outer if item["field"] == 2 and item["wire"] == 2), None
    )
    if first_inner is None:
        result["parse_note"] = "outer field 2 missing; only envelope inspected"
        return result
    inner = parse_fields(first_inner["bytes"], depth + 1)
    result["inner_shape"] = field_shape(inner)
    for index, item in enumerate(inner):
        if item["field"] == 5 and item["wire"] == 2:
            result["payload_bytes"] = len(item["bytes"])
            result["payload_sha256_16"] = hashlib.sha256(item["bytes"]).hexdigest()[:16]
    header = next(
        (item for item in inner if item["field"] == 1 and item["wire"] == 2), None
    )
    if header is None:
        result["parse_note"] = "inner field 1 missing; header not inspected"
        return result
    for index, item in enumerate(parse_fields(header["bytes"], depth + 1)):
        path = f"{item['field']}[{index}]"
        if item["wire"] == 2:
            value = item["bytes"]
            description = describe_value(value)
            description["nested_shape"] = None
            try:
                nested = parse_fields(value, depth + 1)
            except WireError:
                pass
            else:
                if nested:
                    description["nested_shape"] = field_shape(nested)
                    description["nested_fields"] = {
                        f"{part['field']}[{part_index}]": describe_value(
                            part.get("value", part.get("bytes", part.get("hex")))
                        )
                        for part_index, part in enumerate(nested)
                    }
            result["header"][path] = description
        else:
            result["header"][path] = describe_value(item.get("value", item.get("hex")))
    return result


def blackbox_view(raw: bytes) -> dict[str, Any]:
    """Optional readable view; its inferred typedef is never re-encoded."""
    try:
        import blackboxprotobuf

        message, _ = blackboxprotobuf.decode_message(raw)
    except Exception as exc:
        return {"error": f"{type(exc).__name__}: {exc}"}

    def convert(value: Any) -> Any:
        if isinstance(value, dict):
            return {str(key): convert(item) for key, item in value.items()}
        if isinstance(value, list):
            return [convert(item) for item in value]
        if isinstance(value, (bytes, bytearray)):
            return describe_value(bytes(value))
        return value

    return convert(message)


def flatten_scalars(value: Any, prefix: str = "") -> dict[str, str]:
    """Extract exact scalar values for repetition checks, excluding hashes."""
    found = {}
    if isinstance(value, dict):
        if "text" in value and isinstance(value["text"], str):
            found[prefix] = value["text"]
        elif "varint" in value and isinstance(value["varint"], int):
            found[prefix] = str(value["varint"])
        else:
            for key, item in value.items():
                if key in {"nested_fields", "fields", "header"} or not prefix:
                    flatten_into(found, item, f"{prefix}.{key}" if prefix else key)
    return found


def flatten_into(found: dict[str, str], value: Any, prefix: str) -> None:
    if isinstance(value, dict):
        if "text" in value and isinstance(value["text"], str):
            found[prefix] = value["text"]
        elif "varint" in value and isinstance(value["varint"], int):
            found[prefix] = str(value["varint"])
        else:
            for key, item in value.items():
                flatten_into(found, item, f"{prefix}.{key}")


def response_summary(response: requests.Response) -> dict[str, Any]:
    result: dict[str, Any] = {
        "status": response.status_code,
        "content_type": response.headers.get("content-type"),
        "request_id": response.headers.get("request-id")
        or response.headers.get("x-request-id"),
        "mismatch_header": response.headers.get("anthropic-thinking-prefix-mismatch"),
    }
    try:
        body = response.json()
    except requests.exceptions.JSONDecodeError:
        result["body_preview"] = response.text[:1000]
        return result
    if isinstance(body, dict) and body.get("type") == "message":
        result.update(
            {
                "message_id": body.get("id"),
                "model": body.get("model"),
                "stop_reason": body.get("stop_reason"),
                "input_transformations": body.get("input_transformations"),
                "block_types": [
                    block.get("type")
                    for block in body.get("content", [])
                    if isinstance(block, dict)
                ],
                "usage": body.get("usage"),
            }
        )
    else:
        result["body_preview"] = body
    return result


class Probe:
    def __init__(self, args: argparse.Namespace, output: Path):
        self.args = args
        self.output = output
        self.channels = {
            "awsb": {"url": args.awsb_url, "key": os.environ.get("AWSB_API_KEY", "")},
            "lyy": {"url": args.lyy_url, "key": os.environ.get("LYY_API_KEY", "")},
        }
        self.model = args.model
        self.thinking = (
            {"type": "enabled", "budget_tokens": args.budget_tokens}
            if args.thinking == "enabled"
            else {"type": "adaptive"}
        )
        self.records: dict[str, dict[str, Any]] = {}
        self.events: list[dict[str, Any]] = []

    def request(self, name: str, channel_name: str, messages: list[dict[str, Any]]) -> dict[str, Any]:
        channel = self.channels[channel_name]
        if not channel["key"]:
            raise RuntimeError(f"{channel_name}: API key environment variable is missing")
        payload = {
            "model": self.model,
            "max_tokens": self.args.max_tokens,
            "thinking": copy.deepcopy(self.thinking),
            "stream": False,
            "messages": messages,
        }
        headers = {
            "x-api-key": channel["key"],
            "anthropic-version": "2023-06-01",
            "content-type": "application/json",
            "user-agent": "claude-signature-authorized-probe/1.0",
        }
        if self.args.binding_controls:
            headers["anthropic-beta"] = "thinking-binding-controls-2026-08-01"
            payload["thinking"]["block_binding"] = {
                "prefix_mismatch_behavior": self.args.mismatch_behavior
            }
        try:
            response = requests.post(
                channel["url"].rstrip("/") + "/v1/messages",
                headers=headers,
                json=payload,
                timeout=(15, self.args.timeout),
                allow_redirects=False,
            )
            summary = response_summary(response)
            raw_body = response.text
        except requests.RequestException as exc:
            summary = {"transport_error": f"{type(exc).__name__}: {exc}"}
            raw_body = ""
            response = None
        event = {"name": name, "channel": channel_name, "response": summary}
        self.events.append(event)
        if response is not None:
            with open(self.output / f"{len(self.events):02d}-{name}-headers.json", "w", encoding="utf-8") as handle:
                json.dump(
                    {key: value for key, value in response.headers.items() if key.lower() != "set-cookie"},
                    handle,
                    ensure_ascii=False,
                    indent=2,
                )
        safe_payload = copy.deepcopy(payload)
        (self.output / f"{len(self.events):02d}-{name}.json").write_text(
            json.dumps(
                {"request": safe_payload, "response_metadata": summary, "response_raw": raw_body},
                ensure_ascii=False,
                indent=2,
            ),
            encoding="utf-8",
        )
        print(json.dumps(event, ensure_ascii=False, default=str))
        if response is None or response.status_code != 200:
            return {}
        try:
            body = response.json()
        except requests.exceptions.JSONDecodeError:
            return {}
        if body.get("type") != "message":
            return {}
        return body

    def mint(self, name: str, channel_name: str) -> dict[str, Any]:
        body = self.request(
            name, channel_name, [{"role": "user", "content": QUESTION}]
        )
        content = body.get("content", [])
        if any(
            isinstance(block, dict)
            and block.get("type") == "thinking"
            and block.get("signature")
            for block in content
        ):
            self.records[name] = {"channel": channel_name, "content": content}
        else:
            print(f"NO_SIGNATURE {name} {channel_name}")
        return self.records.get(name, {})

    def replay(self, name: str, source: dict[str, Any], target: str, mutation: str) -> None:
        if not source:
            print(f"SKIP {name}: missing source signature")
            return
        content = copy.deepcopy(source["content"])
        if mutation.startswith("foreign_"):
            source_path = self.args.source_capture or self.args.replay_capture
            capture = json.loads(source_path.read_text(encoding="utf-8"))
            foreign_body = json.loads(capture["response_raw"])
            foreign_content = copy.deepcopy(foreign_body.get("content", []))
            signature = next(
                block["signature"] for block in foreign_content
                if block.get("type") == "thinking" and block.get("signature")
            )
            if mutation == "foreign_header":
                raw = base64.b64decode(signature)
                outer = parse_fields(raw)
                inner = next(item for item in outer if item["field"] == 2)
                header = next(item for item in parse_fields(inner["bytes"]) if item["field"] == 1)
                replacement = parse_fields(header["bytes"])
                original_model = next(item for item in replacement if item["field"] == 6)
                # Keep all protobuf tags and lengths unchanged: alter only
                # the final model-name byte, never a coincidental ciphertext slice.
                changed_model = original_model["bytes"][:-1] + b"7"
                changed_header = bytearray(header["bytes"])
                offset = header["bytes"].index(original_model["bytes"])
                changed_header[offset:offset + len(original_model["bytes"])] = changed_model
                changed_inner = inner["bytes"].replace(header["bytes"], bytes(changed_header))
                changed_raw = raw.replace(inner["bytes"], changed_inner)
                signature = base64.b64encode(changed_raw).decode("ascii")
                content = copy.deepcopy(source["content"])
                for block in content:
                    if block.get("type") == "thinking" and block.get("signature"):
                        block["signature"] = signature
            else:
                content = foreign_content
                for block in content:
                    if block.get("type") == "thinking" and block.get("signature"):
                        block["signature"] = signature
        else:
            content = copy.deepcopy(source["content"])
        if mutation in {"signature_byte", "thinking_byte"}:
            changed = 0
            for block in content:
                if block.get("type") != "thinking":
                    continue
                if mutation == "thinking_byte":
                    thinking = block.get("thinking", "")
                    if not thinking:
                        continue
                    block["thinking"] = (" " if thinking[0] != " " else "X") + thinking[1:]
                    changed += 1
                    continue
                if not block.get("signature"):
                    continue
                raw = bytearray(base64.b64decode(block["signature"]))
                if not raw:
                    continue
                raw[len(raw) // 2] ^= 1
                block["signature"] = base64.b64encode(raw).decode("ascii")
                changed += 1
            if not changed:
                raise RuntimeError(f"no content available for {mutation}")
        elif mutation == "strip_thinking":
            content = [block for block in content if block.get("type") != "thinking"]
        elif mutation in {"exact", "foreign_exact", "foreign_header"}:
            pass
        else:
            raise ValueError(mutation)
        self.request(
            name,
            target,
            [
                {"role": "user", "content": QUESTION},
                {"role": "assistant", "content": content},
                {"role": "user", "content": FOLLOW_UP},
            ],
        )

    def run(self) -> None:
        for index in range(self.args.samples):
            self.mint(f"awsb_fresh_{index + 1}", "awsb")
        if not self.args.controls:
            return
        self.mint("lyy_fresh", "lyy")
        awsb = self.records.get("awsb_fresh_1")
        lyy = self.records.get("lyy_fresh")
        self.replay("awsb_exact", awsb, "awsb", "exact")
        self.replay("awsb_tampered", awsb, "awsb", "signature_byte")
        self.replay("awsb_thinking_tampered", awsb, "awsb", "thinking_byte")
        self.replay("awsb_stripped", awsb, "awsb", "strip_thinking")
        self.replay("lyy_exact", lyy, "lyy", "exact")
        self.replay("lyy_tampered", lyy, "lyy", "signature_byte")
        self.replay("lyy_stripped", lyy, "lyy", "strip_thinking")
        self.replay("awsb_to_lyy", awsb, "lyy", "exact")
        self.replay("lyy_to_awsb", lyy, "awsb", "exact")


def analyze_captures(root: Path) -> dict[str, Any]:
    samples = []
    seen_captures: set[Path] = set()
    scalar_values: dict[str, list[str]] = defaultdict(list)
    for path in sorted(root.rglob("*.json")):
        if path.name.endswith("-headers.json") or path in seen_captures:
            continue
        if path.name == "signature-analysis.json":
            print("WARNING: excluding the previous analysis report from this run")
            continue
        seen_captures.add(path)
        try:
            capture = json.loads(path.read_text(encoding="utf-8"))
            if "response_raw" not in capture:
                continue
            body = json.loads(capture["response_raw"])
        except (OSError, ValueError, KeyError, TypeError):
            continue
        if not isinstance(body, dict) or body.get("type") != "message":
            continue
        for block_index, block in enumerate(body.get("content", [])):
            if not isinstance(block, dict) or block.get("type") != "thinking":
                continue
            signature = block.get("signature", "")
            try:
                raw = base64.b64decode(signature, validate=True)
                structure = walk_signature(raw)
            except (ValueError, WireError, RecursionError) as exc:
                structure = {"parse_error": f"{type(exc).__name__}: {exc}"}
            sample = {
                "capture": path.name,
                "block_index": block_index,
                "signature_b64_bytes": len(signature),
                "signature_sha256": hashlib.sha256(raw).hexdigest(),
                "structure": structure,
                "blackbox": blackbox_view(raw),
            }
            samples.append(sample)
            for field_path, value in flatten_scalars(structure).items():
                scalar_values[field_path].append(value)
    duplicates = {
        path: dict(Counter(values))
        for path, values in scalar_values.items()
        if len(values) > 1 and len(set(values)) < len(values)
    }
    return {
        "sample_count": len(samples),
        "unique_signature_count": len({sample["signature_sha256"] for sample in samples}),
        "repeated_scalar_values": duplicates,
        "samples": samples,
    }


def self_test() -> None:
    inner = b"\x0a\x04\x08\x01\x20\x02\x2a\x03abc"
    raw = b"\x08\x24\x12" + bytes([len(inner)]) + inner + b"\x18\x01"
    parsed = parse_fields(raw)
    assert field_shape(parsed) == ["1:0", "2:2", "3:0"]
    walked = walk_signature(raw)
    assert walked["fields"]["1[0]"]["varint"] == 36
    assert walked["payload_bytes"] == 3
    assert walked["header"]["1[0]"]["varint"] == 1
    assert walked["header"]["4[1]"]["varint"] == 2
    assert DIGITS_12_RE.fullmatch("012345678901")
    assert not DIGITS_12_RE.fullmatch("123")
    report = analyze_captures(Path("__no_such_capture_directory__"))
    assert report["sample_count"] == 0
    try:
        parse_fields(b"\x12\x02x")
    except WireError:
        pass
    else:
        raise AssertionError("truncated field was accepted")
    print("SELF_TEST_OK: wire parsing, header/payload walking, and truncation rejection")
    synthetic_dir = Path(tempfile.mkdtemp(prefix="signature-analysis-self-test-"))
    signature = base64.b64encode(raw).decode("ascii")
    capture = {
        "request": {"model": "synthetic"},
        "response_metadata": {},
        "response_raw": json.dumps({
            "type": "message",
            "content": [{"type": "thinking", "thinking": "synthetic", "signature": signature}],
        }),
    }
    for index in range(2):
        (synthetic_dir / f"sample-{index}.json").write_text(json.dumps(capture), encoding="utf-8")
    synthetic_report = analyze_captures(synthetic_dir)
    assert synthetic_report["sample_count"] == 2
    assert synthetic_report["unique_signature_count"] == 1
    assert synthetic_report["repeated_scalar_values"]["header.1[0]"] == {"1": 2}
    assert synthetic_report["samples"][0]["blackbox"]["1"] == 36
    assert synthetic_report["samples"][0]["blackbox"]["2"]["5"] == {
        "kind": "utf8", "text": "abc", "length": 3
    }
    print("SELF_TEST_OK: blackbox _msg view, structural parsing, and repeated-field reporting")
    inner = b"\x0a\x04\x08\x01\x20\x02\x2a\x03abc"
    raw = b"\x08\x24\x12" + bytes([len(inner)]) + inner + b"\x18\x01"
    model_header = b"\x08\x24\x32\x03abc"
    model_inner = b"\x0a" + bytes([len(model_header)]) + model_header + b"\x2a\x03abc"
    model_raw = b"\x12" + bytes([len(model_inner)]) + model_inner + b"\x18\x01"
    model_signature = base64.b64encode(model_raw).decode("ascii")
    model_capture = {
        "request": {"model": "synthetic"},
        "response_metadata": {},
        "response_raw": json.dumps({
            "type": "message",
            "content": [{"type": "thinking", "thinking": "synthetic", "signature": model_signature}],
        }),
    }
    (synthetic_dir / "model-sample.json").write_text(json.dumps(model_capture), encoding="utf-8")
    args = parse_args([
        "--output", str(synthetic_dir),
        "--replay-capture", str(synthetic_dir / "model-sample.json"),
        "--cases", "awsb_foreign_header",
    ])
    class RecordingProbe(Probe):
        def request(self, name, channel_name, messages):
            self.last_messages = messages
            return {}

    probe = RecordingProbe(args, synthetic_dir)
    source = {"channel": "awsb", "content": [
        {"type": "thinking", "thinking": "synthetic", "signature": model_signature}
    ]}
    probe.replay("mutation_test", source, "awsb", "foreign_header")
    assert probe.last_messages[1]["content"][0]["signature"] != signature
    mutated_raw = base64.b64decode(probe.last_messages[1]["content"][0]["signature"])
    mutated_outer = parse_fields(mutated_raw)
    mutated_inner = next(item for item in mutated_outer if item["field"] == 2)
    mutated_header = next(item for item in parse_fields(mutated_inner["bytes"]) if item["field"] == 1)
    mutated_model = next(item for item in parse_fields(mutated_header["bytes"]) if item["field"] == 6)
    assert mutated_model["bytes"] == b"abc"[:-1] + b"7"
    probe.replay("foreign_test", source, "awsb", "foreign_exact")
    foreign_block = probe.last_messages[1]["content"][0]
    assert foreign_block["thinking"] == "synthetic"
    assert foreign_block["signature"] == model_signature
    print("SELF_TEST_OK: foreign replay and same-length model mutation")
    replay_dir = Path(tempfile.mkdtemp(prefix="signature-replay-self-test-"))
    replay_args = parse_args([
        "--output", str(replay_dir),
        "--replay-capture", str(replay_dir / "replay.json"),
    ])
    (replay_dir / "replay.json").write_text(json.dumps(model_capture), encoding="utf-8")
    replay_probe = RecordingProbe(replay_args, replay_dir)
    replay_probe.replay("foreign_test", source, "awsb", "foreign_exact")
    replayed_block = replay_probe.last_messages[1]["content"][0]
    assert replayed_block["type"] == "thinking"
    assert replayed_block["signature"] == model_signature
    print("SELF_TEST_OK: foreign capture selection preserves independent source blocks")


def parse_args(argv: list[str]) -> argparse.Namespace:
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--output", type=Path, required=True, help="Private capture directory")
    parser.add_argument("--analyze", action="store_true", help="Only analyze existing captures")
    parser.add_argument("--self-test", action="store_true")
    parser.add_argument("--yes", action="store_true", help="Authorize billed live requests")
    parser.add_argument("--samples", type=int, default=3, help="Fresh AWSB conversations")
    parser.add_argument("--controls", action="store_true", help="Add own-channel and cross-channel controls")
    parser.add_argument("--replay-capture", type=Path, help="Replay a saved response; request only the named cases")
    parser.add_argument("--source-capture", type=Path, help="Optional separate source response for foreign-signature controls")
    parser.add_argument("--cases", default="", help="Comma-separated replay case names")
    parser.add_argument("--model", default=DEFAULT_MODEL)
    parser.add_argument("--thinking", choices=["enabled", "adaptive"], default="enabled")
    parser.add_argument("--budget-tokens", type=int, default=2048)
    parser.add_argument("--max-tokens", type=int, default=4096)
    parser.add_argument("--timeout", type=int, default=300)
    parser.add_argument("--awsb-url", default=os.environ.get("AWSB_BASE_URL", DEFAULT_CHANNELS["awsb"]))
    parser.add_argument("--lyy-url", default=os.environ.get("LYY_BASE_URL", DEFAULT_CHANNELS["lyy"]))
    parser.add_argument("--binding-controls", action="store_true")
    parser.add_argument("--mismatch-behavior", choices=["error", "drop_block"], default="error")
    return parser.parse_args(argv)


def main(argv: list[str]) -> int:
    args = parse_args(argv)
    if args.self_test:
        self_test()
        return 0
    if not 1 <= args.samples <= 5:
        raise SystemExit("--samples must be between 1 and 5")
    output = args.output.expanduser().resolve()
    output.mkdir(parents=True, exist_ok=True)
    if args.analyze:
        report = analyze_captures(output)
    elif args.yes:
        probe = Probe(args, output)
        if args.replay_capture:
            capture = json.loads(args.replay_capture.read_text(encoding="utf-8"))
            body = json.loads(capture["response_raw"])
            source_path = args.source_capture or args.replay_capture
            source_capture = json.loads(source_path.read_text(encoding="utf-8"))
            source_body = json.loads(source_capture["response_raw"])
            source = {"channel": "awsb", "content": source_body.get("content", [])}
            cases = {name.strip() for name in args.cases.split(",") if name.strip()}
            targets = {
                "awsb_exact": ("awsb", "exact"),
                "awsb_tampered": ("awsb", "signature_byte"),
                "awsb_thinking_tampered": ("awsb", "thinking_byte"),
                "awsb_stripped": ("awsb", "strip_thinking"),
                "awsb_foreign_exact": ("awsb", "foreign_exact"),
                "awsb_foreign_header": ("awsb", "foreign_header"),
                "awsb_to_lyy": ("lyy", "exact"),
            }
            for name, (target, mutation) in targets.items():
                if not cases or name in cases:
                    probe.replay(name, source, target, mutation)
        else:
            probe.run()
        report = analyze_captures(output)
    else:
        print("DRY RUN: no request sent. Add --yes to authorize billed live requests.")
        print(f"Fresh AWSB conversations: {args.samples}; controls: {args.controls}")
        print(f"Model: {args.model}; thinking: {args.thinking}; max_tokens: {args.max_tokens}")
        print(f"Private captures: {output}")
        return 0
    report_path = output / "signature-analysis.json"
    report_path.write_text(json.dumps(report, ensure_ascii=False, indent=2), encoding="utf-8")
    brief = {key: value for key, value in report.items() if key != "samples"}
    print(json.dumps(brief, ensure_ascii=False, indent=2))
    print(f"ANALYSIS_WRITTEN {report_path}")
    return 0


if __name__ == "__main__":
    raise SystemExit(main(sys.argv[1:]))
