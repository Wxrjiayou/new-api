"""BDRK 下一版：仅回放同目录 bdrk_synthetic.py 中的合成观察，Python 3.10+ 标准库。

在仓库根目录运行：
  python -B test/bdrk_offline.py                 合成回归摘要
  python -B test/bdrk_offline.py --plan          SIG-01 真实计划 JSONL（零尝试）
  python -B test/bdrk_offline.py --details       逐事件、字段差异、回传与对账 JSON
  python -B test/bdrk_offline.py --gate          真实证据门禁，离线固定阻断
  python -B -m unittest discover -s test -p test_bdrk_offline.py

退出码：0 计划生成或合成断言符合预期；1 合成回归异常；2 证据不足或参数错误。
只向 stdout 写报告。新增输入请在夹具中建立独立 wire、sdk、history 观察，SSE
按事件而非 TCP 分包排列。仅用虚构值，不提供环境变量、日志、文件或联网入口。
跨组只比较同模板的外部结构；source_usage 专指同次 D→C，不能用直连 C 填充。
旧批次 A/B/C 分别对应新 C/D/A；无新 B。D-off(000) 是同路由对照，不是第五渠道。
"""
import argparse
import base64
import binascii
import json
import sys
from collections import Counter
from copy import deepcopy
from itertools import product
from math import isfinite
from statistics import median

import bdrk_synthetic as fx

ROLES = {'A': ('api.lyyueqian.tech', '补充参考'), 'B': ('awsbedrockapi.com', '核心参考'),
         'C': ('ccooapi.top', '直连上游'), 'D': ('146.71.99.90:5000', '开发验收对象')}
MODELS = ['claude-' + suffix for suffix in (
    'haiku-4-5', 'haiku-4-5-20251001', 'haiku-5-5', 'opus-4-6', 'opus-4-7', 'opus-4-8',
    'opus-5', 'opus-5-5', 'opus-5-6', 'sonnet-4-6', 'sonnet-5', 'sonnet-5-5', 'sonnet-5-6')]
PAIRS = ('DB', 'DA', 'CB', 'DC', 'AB')
MISSING = object()
SHORT = 'ephemeral_5m_input_tokens'
LONG = 'ephemeral_1h_input_tokens'


def plan():
    for model, mode, role in product(MODELS, ('plain', 'sse'), ROLES):
        host, label = ROLES[role]
        yield {'批次': '下一版-未执行', '需求': '01', '用例': 'SIG-01', '测试目的': '比较思考块签名外部形态',
               '模型': model, '模式': mode, '渠道': role, '渠道角色': label, '入口': host,
               '轮次': 1, '场景': 'Thinking', '配置': '100' if role == 'D' else None,
               '计划': 10, '尝试': 0, '请求成功': 0, '有目标块': 0, '非空签名': 0, '可回传': 0,
               '模型可用性': '未知', '证据号': None, '状态': 'NOT TESTED'}


def kind(value):
    if value is MISSING:
        return 'missing'
    if value is None:
        return 'null'
    if isinstance(value, (dict, list, str)) and not value:
        return {dict: '{}', list: '[]', str: 'empty string'}[type(value)]
    if type(value) in (int, float) and value == 0:
        return type(value).__name__ + ':0'
    return type(value).__name__


def fields(obj, path='$', *, align=False):
    """Keep exact event order. Align content by type and occurrence across sessions only."""
    yield path, obj
    if isinstance(obj, dict):
        for key, val in obj.items():
            suffix = '.' + key if key.replace('-', '_').isidentifier() else '[' + json.dumps(key) + ']'
            yield from fields(val, path + suffix, align=align)
    elif isinstance(obj, list):
        seen = Counter()
        for i, val in enumerate(obj):
            index = i
            if align and path.endswith('.content') and isinstance(val, dict):
                name = val.get('type', '?')
                index = f'{name}:{seen[name]}'
                seen[name] += 1
            yield from fields(val, f'{path}[{index}]', align=align)


def differences(left, right, *, cross=False):
    """No raw strings in diagnostics, including signatures, fragments, IDs and text."""
    a = dict(fields(left, align=cross))
    b = dict(fields(right, align=cross))
    result = {}
    for path in dict.fromkeys([*a, *b]):
        x, y = a.get(path, MISSING), b.get(path, MISSING)
        if kind(x) == kind(y):
            if isinstance(x, (list, dict)):
                if not (cross and path.endswith('.content') and isinstance(x, list)):
                    continue
                if [v.get('type') for v in x] == [v.get('type') for v in y]:
                    continue
            elif cross and not path.endswith(('.type', '.role', '.model', '.stop_reason', '.service_tier', '.index')):
                continue
            elif x == y:
                continue
        result[path] = {'left': kind(x), 'right': kind(y), 'equal': False}
        if not cross and path.endswith('_tokens') and all(count(v) for v in (x, y)):
            result[path].update(expected=x, actual=y)
    return result


def signature_stats(blocks, positions):
    observations = []
    chars, sizes = [], []
    for i, block in enumerate(blocks):
        if block.get('type') != 'thinking' and 'signature' not in block:
            continue
        opaque = block.get('signature', MISSING)
        events = positions.get(i, [])
        item = dict(index=i, block=block.get('type'), path=f'$.content[{i}].signature',
                    state=kind(opaque), thinking=kind(block.get('thinking', MISSING)),
                    fragments=len(events), events=events, base64=None)
        if block.get('type') == 'thinking' and isinstance(opaque, str) and opaque:
            chars.append(len(opaque))
            try:
                sizes.append(len(base64.b64decode(opaque, validate=True)))
                item['base64'] = True
            except (ValueError, binascii.Error):
                item['base64'] = False
        observations.append(item)
    summary = {'blocks': observations, 'thinking': sum(b.get('type') == 'thinking' for b in blocks),
               'redacted': sum(b.get('type') == 'redacted_thinking' for b in blocks),
               'nonempty': len(chars), 'decoded': len(sizes), 'decode_errors': len(chars) - len(sizes)}
    for name, values in [('characters', chars), ('bytes', sizes)]:
        summary[name] = dict(n=len(values), min=min(values), median=median(values), max=max(values)) if values else None
    return summary


def merge_counts(usage, update):
    # These synthetic fields are cumulative snapshots. Missing keys retain their prior value.
    for key, val in update.items():
        if isinstance(val, dict) and isinstance(usage.get(key), dict):
            merge_counts(usage[key], val)
        else:
            usage[key] = deepcopy(val)


def aggregate(events):
    """Reassemble one synthetic message, never close incomplete blocks on EOF/error."""
    if not events or events[0]['type'] != 'message_start':
        raise ValueError('message_start')
    message = deepcopy(events[0]['message'])
    blocks = message['content']
    if blocks:
        raise ValueError('message_start.content')
    positions = {}
    active = None
    tail = False
    for n, event in enumerate(events[1:], 1):
        tag = event['type']
        if tag == 'error':
            raise ValueError('stream error')
        if tag == 'ping':
            continue
        if tag == 'message_stop' and tail and n == len(events) - 1:
            return message, positions
        if tag == 'message_delta' and active is None:
            tail = True
            if set(event['delta']) - {'stop_reason', 'stop_sequence', 'stop_details'}:
                raise ValueError('unexpected message delta')
            message.update(event['delta'])
            merge_counts(message.setdefault('usage', {}), event.get('usage', {}))
            continue
        index = event.get('index')
        if tail or type(index) is not int or index != len(blocks):
            raise ValueError('event order')
        if tag == 'content_block_start' and active is None:
            active = deepcopy(event['content_block'])
            partial = []
            continue
        if active is None:
            raise ValueError('unopened block')
        if tag == 'content_block_stop':
            if partial:
                active['input'] = json.loads(''.join(partial))
            blocks.append(active)
            active = None
            continue
        if tag != 'content_block_delta':
            raise ValueError('unexpected event')
        delta = event['delta']
        pair = (active['type'], delta['type'])
        if pair == ('tool_use', 'input_json_delta'):
            partial.append(delta['partial_json'])
        elif pair == ('text', 'citations_delta'):
            active.setdefault('citations', []).append(delta['citation'])
        elif pair in (('thinking', 'signature_delta'), ('thinking', 'thinking_delta'), ('text', 'text_delta')):
            key = delta['type'].removesuffix('_delta')
            if key == 'signature':
                positions.setdefault(index, []).append(n)
            active[key] = active.get(key, '') + delta[key]
        else:
            raise ValueError('wrong delta type')
    raise ValueError('incomplete message')


def count(value):
    return type(value) is int and value >= 0


def cache_issues(usage, scenario='mixed'):
    """Require explicit evidence for this suite's cache assertions, including explicit zeroes."""
    if not isinstance(usage, dict):
        return ['usage']
    required = ['input_tokens', 'output_tokens', 'cache_read_input_tokens', 'cache_creation_input_tokens']
    issues = [k for k in required if not count(usage.get(k))]
    detail = usage.get('cache_creation')
    if not isinstance(detail, dict):
        return issues + ['cache_creation']
    issues.extend('cache_creation.' + k for k in (SHORT, LONG) if not count(detail.get(k)))
    if issues:
        return issues
    read, created = usage['cache_read_input_tokens'], usage['cache_creation_input_tokens']
    if created != detail[SHORT] + detail[LONG]:
        issues.append('cache_creation.sum')
    checks = {'mixed': read and created, 'hit': read and not created, 'none': not read and not created,
              '5m': detail[SHORT] and not detail[LONG] and not read,
              '1h': detail[LONG] and not detail[SHORT] and not read, 'counts': True}
    for path, value in fields(usage):
        if path.endswith('_tokens') and not count(value):
            issues.append(path)
    if not checks.get(scenario):
        issues.append('cache evidence')
    return issues


def rebuild_status(ttl, elapsed, first, reused, rebuilt):
    # Time since the last reuse, not the first write. No real clocks or expiry claims.
    seconds = {'5m': 300, '1h': 3600}.get(ttl)
    if not seconds or not count(elapsed) or elapsed <= seconds:
        return 'BLOCKED'
    if cache_issues(first, ttl) or cache_issues(reused, 'hit') or cache_issues(rebuilt, ttl):
        return 'BLOCKED'
    return 'RECREATED'


def safe_usage(usage):
    # Only known counter paths may carry literal quantities into the report.
    out = {}
    for key, sample in fx.USAGE.items():
        if key not in usage:
            continue
        value = usage[key]
        if isinstance(sample, dict) and isinstance(value, dict):
            out[key] = {k: value[k] for k in sample if count(value.get(k))}
        elif count(value) or (key == 'service_tier' and value == 'standard'):
            out[key] = value
    return out


def inspect(row):
    issues = []
    wire = row.get('wire')
    result = {'issues': issues, 'complete': False, 'history_equal': None, 'sdk_equal': None}
    try:
        if row.get('role') not in ROLES or row.get('mode') not in ('plain', 'sse'):
            issues.append('role/mode')
        if row['mode'] == 'sse':
            result['events'] = [e['type'] for e in wire]
            message, positions = aggregate(wire)
        else:
            message, positions = wire, {}
        blocks = message['content']
        result['signature'] = signature_stats(blocks, positions)
        if not message.get('id') or not isinstance(message.get('id'), str):
            issues.append('id')
        result['complete'] = bool(message.get('stop_reason'))
        if not result['complete']:
            issues.append('stop_reason')
        for key in ('id', 'type', 'role', 'model', 'stop_sequence', 'usage'):
            if key not in message:
                issues.append(key)
        if message.get('model') != row['model'] or message.get('role') != 'assistant' or message.get('type') != 'message':
            issues.append('message identity')
        if not result['signature']['thinking']:
            issues.append('no target block')
        for i, block in enumerate(blocks):
            if block['type'] == 'thinking':
                if 'citations' in block:
                    issues.append(f'content[{i}].thinking.citations')
                if not isinstance(block.get('signature'), str) or not block['signature']:
                    issues.append(f'content[{i}].signature')
            elif 'signature' in block:
                issues.append(f'content[{i}].unexpected signature')
        sdk = row['sdk']
        result['wire_to_sdk'] = differences(message, sdk)
        result['sdk_equal'] = not result['wire_to_sdk']
        issues.extend('sdk' + p for p in result['wire_to_sdk'])
        history = row['history']
        result['sdk_to_history'] = differences(dict(role='assistant', content=sdk['content']), history[0])
        result['history_equal'] = not result['sdk_to_history']
        issues.extend('history' + p for p in result['sdk_to_history'])
        tools = [b['id'] for b in blocks if b['type'] == 'tool_use']
        replies = [b['tool_use_id'] for b in history[1]['content'] if b['type'] == 'tool_result']
        if (history[1]['role'] != 'user' or len(tools) != len(set(tools)) or Counter(tools) != Counter(replies)
                or bool(tools) != (message.get('stop_reason') == 'tool_use')):
            issues.append('tool_use_id')
        usage = message['usage']
        issues.extend(cache_issues(usage, row.get('cache', 'mixed')))
        result['usage'] = safe_usage(usage)
        if row['mode'] == 'sse':
            result['snapshots'] = [{'event': n, 'usage': safe_usage(event.get('message', event)['usage'])}
                                   for n, event in enumerate(wire) if 'usage' in event.get('message', event)]
        if row['role'] == 'D':
            if not row.get('request') or row.get('source_request') != row['request']:
                issues.append('D→C.request')
            result['source_to_wire'] = differences(row.get('source_usage', MISSING), usage)
            issues.extend('D→C.usage' + p for p in result['source_to_wire'])
    except (ValueError, KeyError, IndexError, TypeError, AttributeError):
        issues.append('invalid or incomplete observation')
    return result


def compare(rows):
    result = {}
    for left, right in PAIRS:
        x, y = rows.get(left), rows.get(right)
        if (not x or not y or x.get('role') != left or y.get('role') != right
                or not x.get('session') or not y.get('session') or x['session'] == y['session']
                or any(not x.get(k) or x[k] != y.get(k) for k in ('model', 'mode', 'template', 'client'))
                or any(not obs.get(k) for obs in (x, y) for k in ('wire', 'sdk', 'history'))):
            result[left + '/' + right] = 'BLOCKED'
            continue
        result[left + '/' + right] = {k: differences(x[k], y[k], cross=True) for k in ('wire', 'sdk', 'history')}
    return result


def classify(case):
    """PARAM-01/02. HTTP success alone is never semantic evidence."""
    if case.get('comparable') is not True or case.get('baseline_effect') is not True:
        return 'BLOCKED'
    base, variant = case.get('baseline'), case.get('variant')
    if not base or not variant or not case.get('outbound'):
        return 'BLOCKED'
    changed = {k for k in base.keys() | variant.keys() if base.get(k, MISSING) != variant.get(k, MISSING)}
    if changed != {case.get('name')}:
        return 'BLOCKED'
    b, c, d = (case.get(k, {}) for k in 'BCD')
    if not case.get('model') or b.get('http') != 200 or b.get('effect') is not True:
        return 'BLOCKED'
    altered = bool(differences(variant, case['outbound']))
    if c.get('http') == 200 and c.get('effect') is True:
        if altered or d.get('http') in (400, 422) or d.get('effect') is False:
            return 'GATEWAY_DEFECT'
        return 'EFFECTIVE' if d.get('http') == 200 and d.get('effect') is True else 'BLOCKED'
    if c.get('http') not in (400, 422) or not c.get('body'):
        return 'BLOCKED'
    error = c['body'].get('error', {})
    if error.get('param') != case['name'] or not error.get('type') or not error.get('message'):
        return 'BLOCKED'
    if altered and d.get('http') == 200 and not d.get('events'):
        return 'MASKED'
    if altered or d.get('sdk_error') is not True:
        return 'BLOCKED'
    for obs in (c, d):
        if not all(obs.get('headers', {}).get(h) for h in fx.HEADERS):
            return 'BLOCKED'
    if d.get('events'):
        events = d['events']
        if (d.get('http') != 200 or d['headers']['content-type'] != 'text/event-stream'
                or events[0].get('type') != 'message_start' or not any(e.get('type') == 'error' for e in events)):
            return 'BLOCKED'
        if events[-1] != c['body'] or any(e.get('type') in ('message_stop', 'error') for e in events[:-1]):
            return 'GATEWAY_DEFECT'
        return 'UPSTREAM_LIMIT'
    if not d.get('body') or type(d.get('http')) is not int or d['http'] in (401, 403, 429) or d['http'] >= 500:
        return 'BLOCKED'
    if d.get('http') == c['http'] and d.get('body') == c['body']:
        return 'UPSTREAM_LIMIT'
    return 'GATEWAY_DEFECT'


def reconcile(record):
    """BILL-01..03: check independent observations in one fictional unit, never infer prices."""
    missing = [k for k in fx.BILL if record.get(k) is None or record[k] == '']
    blocked = {'status': 'BLOCKED', 'missing': missing}
    if missing:
        return blocked
    if not all(record[k] is True for k in ('isolated', 'settled')) or not record['attempts']:
        return dict(blocked, reason='isolation/settlement')
    if any(record[k] != record['request'] for k in ('source_request', 'settlement_request', 'log_request')):
        return dict(blocked, reason='request correlation')
    multiplier = record['multiplier']
    if (any(not count(record[k]) for k in ('before', 'after', 'log_net', 'recomputed'))
            or type(multiplier) not in (int, float) or multiplier <= 0 or not isfinite(multiplier)):
        return dict(blocked, reason='units')
    if any(cache_issues(record[k], 'counts') for k in ('source', 'settlement')):
        return dict(blocked, reason='usage')
    diff = differences(record['source'], record['settlement'])
    seen = set()
    problems = list(diff)
    net = 0
    successes = 0
    for attempt in record['attempts']:
        if (not all(count(attempt.get(k)) for k in ('id', 'reserve', 'extra', 'refund', 'due'))
                or type(attempt.get('used')) is not bool
                or attempt.get('result') not in ('success', 'rejected', 'cancelled', 'interrupted', 'prestream')):
            return dict(blocked, reason='attempt evidence')
        successes += attempt['result'] == 'success'
        charge = attempt['reserve'] + attempt['extra'] - attempt['refund']
        if not attempt['used'] and attempt['due']:
            problems.append('charge without usage')
        if charge != attempt['due'] or attempt['id'] in seen or successes > 1:
            problems.append('attempt settlement')
        seen.add(attempt['id'])
        net += charge
    balance = record['before'] - record['after']
    if not net == balance == record['recomputed'] == record['log_net']:
        problems.append('net charge')
    return dict(status='MISMATCH' if problems else 'MATCH', issues=problems, attempts_net=net,
                balance_net=balance, log_net=record['log_net'], difference=balance - record['recomputed'])


def release_matrix():
    # No live collector exists here: a synthetic match can never supply an evidence ID.
    for model, mode, config in product(MODELS, ('plain', 'sse'), ('100', '000')):
        protocol = ['FIELD-03', 'FIELD-02' if mode == 'sse' else 'FIELD-01']
        signatures = ['SIG-01', 'SIG-02'] + (['MAP-01'] if config == '100' else ['关闭对照'])
        for feature, required in [('签名', signatures), ('协议', protocol),
                                  ('参数', ['PARAM-01', 'PARAM-02']),
                                  ('缓存与费用', ['CACHE-01..04', 'BILL-01..03'])]:
            yield {'模型': model, '模式': mode, '配置': config, '功能': feature, '客户端版本': None,
                   '状态': 'BLOCKED', '证据号': None, '待补': required + ['真实客户端', '路由与隔离证明']}


def regression_cases():
    for model in ('claude-opus-5-6', 'claude-sonnet-5-6'):
        old = inspect(fx.old_history(model))
        yield 'FIELD-03 ' + model, old['issues'], ['history$.content[0].citations']
    for name, end in [('cancel', 4), ('cut', 7), ('no_stop', -1)]:
        row = fx.sample()
        row['wire'] = row['wire'][:end]
        yield 'FIELD-02 ' + name, inspect(row)['complete'], False
    yield 'PARAM-01 stream', classify(fx.stream_error()), 'UPSTREAM_LIMIT'
    case = fx.stream_error()
    case['D']['events'].append({'type': 'message_stop'})
    yield 'PARAM-01 false stop', classify(case), 'GATEWAY_DEFECT'
    case = fx.parameter()
    del case['B']['effect']
    yield 'PARAM-02 no effect', classify(case), 'BLOCKED'
    trace = []
    for i, (scenario, seconds, read, short, long) in enumerate(fx.CACHE_TRACE):
        usage = dict(fx.USAGE, cache_read_input_tokens=read, cache_creation_input_tokens=short + long,
                     cache_creation={SHORT: short, LONG: long})
        trace.append(usage)
        yield f'CACHE {i} {scenario} +{seconds}s', cache_issues(usage, scenario), []
    for ttl, offset, elapsed in [('5m', 1, 301), ('1h', 3, 3601)]:
        first, reused = trace[offset:offset+2]
        yield 'CACHE-03 ' + ttl, rebuild_status(ttl, elapsed, first, reused, first.copy()), 'RECREATED'
        yield 'CACHE-03 early ' + ttl, rebuild_status(ttl, 60, first, reused, first.copy()), 'BLOCKED'
    for outcome, used in [('prestream', False), ('cancelled', True), ('interrupted', True)]:
        bill = deepcopy(fx.BILL)
        attempt = bill['attempts'][-1]
        attempt['result'] = outcome
        if not used:
            attempt.update(used=False, refund=100, due=0)
            bill.update(after=bill['before'], log_net=0, recomputed=0)
            bill['source'] = bill['settlement'] = dict(trace[0], input_tokens=0, output_tokens=0,
                                                       output_tokens_details={'thinking_tokens': 0})
        yield 'BILL-02 ' + outcome, reconcile(bill)['status'], 'MATCH'
    yield 'BILL-01 discrepancy', reconcile(dict(fx.BILL, after=900))['status'], 'MISMATCH'
    yield 'BILL-03 missing', reconcile(dict(fx.BILL, attempts=[]))['status'], 'BLOCKED'


def report(details=False):
    failures = []
    output = {'批次': '合成回放', '放行': 'BLOCKED', '真实尝试': 0, '计划格': len(list(plan())),
              '渠道': ROLES, '真实证据缺口': ['四组模型可用性与 B 语义', '真实 SDK 和同次出站恢复',
                                     '实际缓存命中及失效', '价格、结算、日志和隔离余额', 'D-on/off 路由隔离'],
              '06': 'Redis 异常专项暂缓', '合成异常': failures}
    checks = {}
    for name, actual, expected in regression_cases():
        checks[name] = {'expected': expected, 'actual': actual}
        if actual != expected:
            failures.append(name)
    output['合成对照数'] = len(checks)
    if details:
        output['合成对照'] = checks
        output['RELEASE-01'] = list(release_matrix())
    for mode in ('plain', 'sse'):
        rows = {role: fx.sample(role, mode) for role in ROLES}
        results = {k: inspect(row) for k, row in rows.items()}
        pairs = compare(rows)
        for role, item in results.items():
            if item['issues']:
                failures.append([mode, role, item['issues']])
        for pair, changes in pairs.items():
            if changes == 'BLOCKED' or any(changes.values()):
                failures.append([mode, pair, 'unexplained differences'])
        output[mode] = {'合成观察数': len(rows), '比较对': list(pairs), '模型': fx.MODEL,
                        '客户端': 'synthetic-1', 'D 配置': '100'}
        if details:
            output[mode].update(observations=results, differences=pairs)
            output[mode]['fields'] = {
                layer: {role: {path: kind(v) for path, v in fields(row[layer])} for role, row in rows.items()}
                for layer in ('wire', 'sdk', 'history')}
            output[mode]['signature_comparison'] = {
                a + '/' + b: differences(results[a].get('signature'), results[b].get('signature'))
                for a, b in PAIRS}
            output[mode]['signature_note'] = '单样本仅记录外观差异，稳定性、恢复及上游接受均无实测证据'
    if details:
        output['PARAM-01 合成'] = [fx.parameter(), fx.stream_error()]
        output['BILL 观察'] = fx.BILL
        output['CACHE 观察'] = fx.CACHE_TRACE
    output['PARAM-02 合成'] = classify(fx.parameter())
    output['BILL 合成'] = reconcile(fx.BILL)
    if output['PARAM-02 合成'] != 'UPSTREAM_LIMIT' or output['BILL 合成']['status'] != 'MATCH':
        failures.append('PARAM/BILL')
    return output


def main():
    parser = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    options = parser.add_mutually_exclusive_group()
    options.add_argument('--plan', action='store_true')
    options.add_argument('--details', action='store_true')
    options.add_argument('--gate', action='store_true')
    args = parser.parse_args()
    sys.stdout.reconfigure(encoding='utf-8')
    if args.plan:
        for entry in plan():
            print(json.dumps(entry, ensure_ascii=False))
        return 0
    data = report(args.details)
    print(json.dumps(data, ensure_ascii=False, indent=2))
    if data['合成异常']:
        return 1
    return 2 if args.gate else 0


if __name__ == '__main__':
    raise SystemExit(main())
