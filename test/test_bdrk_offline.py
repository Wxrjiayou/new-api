"""Run: python -B -m unittest discover -s test -p test_bdrk_offline.py"""
import json
import unittest
from copy import deepcopy

import bdrk_offline as audit
import bdrk_synthetic as fx


class OfflineTests(unittest.TestCase):
    def test_plan_is_not_evidence(self):
        rows = list(audit.plan())
        self.assertEqual((104, 1040), (len(rows), sum(r['计划'] for r in rows)))
        self.assertTrue(all(r['尝试'] == 0 and r['状态'] == 'NOT TESTED' for r in rows))
        self.assertEqual(audit.ROLES['B'][0], 'awsbedrockapi.com')
        self.assertEqual(audit.report()['放行'], 'BLOCKED')

    def test_plain_and_stream(self):
        for mode in ('plain', 'sse'):
            row = fx.sample(mode=mode)
            result = audit.inspect(row)
            self.assertEqual([], result['issues'])
            self.assertEqual(fx.USAGE, result['usage'])
            self.assertNotIn(row['sdk']['content'][0]['signature'], json.dumps(result))
            row['history'][0]['content'][0]['citations'] = []
            row['history'][1]['content'][0]['tool_use_id'] = 'unrelated'
            issues = str(audit.inspect(row)['issues'])
            self.assertIn('citations', issues)
            self.assertIn('tool_use_id', issues)

    def test_stream_integrity(self):
        for failure in ('cut', 'error', 'index', 'duplicate', 'lost', 'after_stop', 'tool'):
            with self.subTest(failure=failure):
                row = fx.sample()
                events = row['wire']
                if failure == 'cut':
                    del events[5:]
                elif failure == 'error':
                    events.insert(6, fx.ERROR)
                elif failure == 'index':
                    events[3]['index'] = 1
                elif failure == 'duplicate':
                    events.insert(5, events[3])
                elif failure == 'lost':
                    del events[3]
                elif failure == 'tool':
                    events[15]['delta']['partial_json'] = 'x'
                else:
                    events.append(events[-1])
                self.assertTrue(audit.inspect(row)['issues'])

    def test_cache_details(self):
        row = fx.sample()
        del row['wire'][0]['message']['usage']['cache_creation']['ephemeral_1h_input_tokens']
        self.assertIn('ephemeral_1h_input_tokens', str(audit.inspect(row)['issues']))
        for value in (None, -1, True, 1.2, 31):
            self.assertTrue(audit.cache_issues(dict(fx.USAGE, cache_creation_input_tokens=value)))
        self.assertTrue(audit.cache_issues(dict(fx.USAGE, cache_read_input_tokens=0), 'hit'))

    def test_parameters(self):
        case = fx.parameter()
        self.assertEqual('UPSTREAM_LIMIT', audit.classify(case))
        del case['B']['effect']
        self.assertEqual('BLOCKED', audit.classify(case))
        case = fx.parameter()
        case['outbound'] = case['baseline']
        case['D'] = dict(http=200)
        self.assertEqual('MASKED', audit.classify(case))
        case['C'] = dict(http=200, effect=True)
        self.assertEqual('GATEWAY_DEFECT', audit.classify(case))

    def test_billing_evidence(self):
        self.assertEqual('MATCH', audit.reconcile(fx.BILL)['status'])
        for key in fx.BILL:
            record = deepcopy(fx.BILL)
            del record[key]
            self.assertEqual('BLOCKED', audit.reconcile(record)['status'], key)
        self.assertEqual('BLOCKED', audit.reconcile(dict(fx.BILL, log_request='other'))['status'])
        self.assertEqual('MISMATCH', audit.reconcile(dict(fx.BILL, after=900))['status'])
        self.assertEqual('MISMATCH', audit.reconcile(dict(fx.BILL, attempts=fx.BILL['attempts'] * 2))['status'])


    def test_five_pairs_and_conditions(self):
        rows = {r: fx.sample(r) for r in 'ABCD'}
        rows['B']['sdk']['content'][2]['private.extra'] = None
        rows['A']['wire'][0]['message']['usage']['input_tokens'] = 99
        pairs = audit.compare(rows)
        self.assertEqual(set(pairs), {'D/B', 'D/A', 'C/B', 'D/C', 'A/B'})
        self.assertFalse(pairs['D/A']['wire'])
        self.assertIn('$.content[text:0]["private.extra"]', pairs['D/B']['sdk'])
        self.assertEqual(len(audit.differences([None, 0, '', [], {}], [False, None, [], {}, None, 0])), 6)
        for key in ('session', 'client', 'template', 'wire', 'sdk', 'history'):
            bad = deepcopy(rows)
            del bad['B'][key]
            self.assertEqual('BLOCKED', audit.compare(bad)['D/B'])
        del rows['B']
        self.assertEqual('BLOCKED', audit.compare(rows)['D/B'])

    def test_missing_target_and_opaque_encoding(self):
        sentinel = 'synthetic-only!'
        blocks = [{'type': 'redacted_thinking'}, {'type': 'thinking', 'thinking': ''}]
        blocks.extend(dict(type='thinking', signature=v) for v in (None, '', False, sentinel))
        stats = audit.signature_stats(blocks, {})
        self.assertEqual([b['state'] for b in stats['blocks']], ['missing', 'null', 'empty string', 'bool', 'str'])
        self.assertEqual((5, 1, 1, 1, None), (stats['thinking'], stats['redacted'], stats['nonempty'],
                                             stats['decode_errors'], stats['bytes']))
        self.assertNotIn(sentinel, json.dumps(stats))
        row = fx.sample()
        row['history'][0]['content'][0]['signature'] = sentinel
        row['source_request'] = 'direct-C'
        result = audit.inspect(row)
        self.assertFalse(result['history_equal'])
        self.assertIn('D→C.request', result['issues'])
        self.assertNotIn(sentinel, json.dumps(result))

    def test_multiple_blocks_and_partial_counters(self):
        row = fx.sample()
        extra = deepcopy(row['wire'][1:7])
        for event in extra:
            if 'index' in event:
                event['index'] = 4
        row['wire'][17:17] = extra
        msg, positions = audit.aggregate(row['wire'])
        self.assertEqual(positions, {0: [3, 5], 4: [19, 21]})
        self.assertEqual(msg['usage'], fx.USAGE)
        self.assertEqual(len(msg['content']), 5)
        usage = deepcopy(fx.USAGE)
        audit.merge_counts(usage, {'cache_creation': {audit.LONG: 0}, 'output_tokens': 0})
        self.assertEqual({audit.LONG: 0, audit.SHORT: 10}, usage['cache_creation'])
        self.assertEqual(0, usage['output_tokens'])
        self.assertTrue(audit.cache_issues(usage))

    def test_error_boundaries_and_missing_evidence(self):
        self.assertEqual(audit.classify(fx.stream_error()), 'UPSTREAM_LIMIT')
        for k in ('comparable', 'model', 'baseline', 'variant', 'outbound', 'B', 'C', 'D'):
            case = fx.parameter()
            del case[k]
            self.assertEqual('BLOCKED', audit.classify(case), k)
        for status in (401, 403, 429, 503, None):
            case = fx.parameter()
            case['C']['http'] = status
            self.assertEqual('BLOCKED', audit.classify(case))
        case = fx.parameter()
        case['variant']['top_k'] = 2
        self.assertEqual('BLOCKED', audit.classify(case))
        case = fx.parameter()
        case['D']['body']['error']['param'] = 'unknown'
        self.assertEqual('GATEWAY_DEFECT', audit.classify(case))

    def test_report_is_deterministic_and_synthetic(self):
        result = audit.report(True)
        self.assertEqual([], result['合成异常'])
        self.assertEqual(result, audit.report(True))
        self.assertTrue(all(row['状态'] == 'BLOCKED' for row in result['RELEASE-01']))
        serialized = json.dumps(result)
        for role in audit.ROLES:
            self.assertNotIn(fx.sample(role)['sdk']['content'][0]['signature'], serialized)
