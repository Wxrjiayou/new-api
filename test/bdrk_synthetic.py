"""Fixed, fictional protocol observations. No captured traffic or SDK calls."""
from copy import deepcopy

MODEL = 'claude-opus-5-6'
USAGE = {
    'input_tokens': 12, 'output_tokens': 9,
    'cache_read_input_tokens': 40, 'cache_creation_input_tokens': 30,
    'cache_creation': {'ephemeral_5m_input_tokens': 10, 'ephemeral_1h_input_tokens': 20},
    'output_tokens_details': {'thinking_tokens': 4}, 'service_tier': 'standard',
    'server_tool_use': {'web_search_requests': 0},
}
CITATION = {'type': 'char_location', 'document_index': 0, 'start_char_index': 0, 'end_char_index': 1}


def sample(role='D', mode='sse', model=MODEL):
    # Distinct synthetic values for each independent session; no real signature material.
    marker = {'A': 'YQ==', 'B': 'YmI=', 'C': 'Y2Nj', 'D': 'ZGRkZA=='}[role]
    tool = 'demo-' + role
    blocks = [
        {'type': 'thinking', 'thinking': 'demo', 'signature': marker},
        {'type': 'redacted_thinking', 'data': '<opaque>'},
        {'type': 'text', 'text': 'x', 'citations': [CITATION]},
        {'type': 'tool_use', 'id': tool, 'name': 'echo', 'input': {'x': 1}},
    ]
    meta = dict(id='demo-message-' + role, model=model, type='message', role='assistant', stop_sequence=None)
    sdk = dict(meta, content=blocks, stop_reason='tool_use', usage=USAGE)
    history = [{'role': 'assistant', 'content': blocks}, {'role': 'user', 'content': [
        {'type': 'tool_result', 'tool_use_id': tool, 'content': 'ok'}]}]
    # Wire and expected final counts are intentionally independent.
    initial = dict(input_tokens=12, output_tokens=1, cache_read_input_tokens=40,
                   cache_creation_input_tokens=30, service_tier='standard',
                   cache_creation=dict(ephemeral_5m_input_tokens=10, ephemeral_1h_input_tokens=20),
                   server_tool_use=dict(web_search_requests=0))
    final = dict(output_tokens=9, output_tokens_details=dict(thinking_tokens=4))
    wire = dict(meta, content=blocks, stop_reason='tool_use', usage={**initial, **final})
    if mode == 'sse':
        wire = [
            dict(type='message_start', message=dict(meta, content=[], usage=initial, stop_reason=None)),
            dict(type='content_block_start', index=0, content_block=dict(type='thinking', thinking='')),
            dict(type='content_block_delta', index=0, delta=dict(type='thinking_delta', thinking='demo')),
            dict(type='content_block_delta', index=0, delta=dict(type='signature_delta', signature=marker[:2])),
            dict(type='ping'),
            dict(type='content_block_delta', index=0, delta=dict(type='signature_delta', signature=marker[2:])),
            dict(type='content_block_stop', index=0),
            dict(type='content_block_start', index=1, content_block=blocks[1]),
            dict(type='content_block_stop', index=1),
            dict(type='content_block_start', index=2, content_block=dict(type='text', text='')),
            dict(type='content_block_delta', index=2, delta=dict(type='text_delta', text='x')),
            dict(type='content_block_delta', index=2, delta=dict(type='citations_delta', citation=CITATION)),
            dict(type='content_block_stop', index=2),
            dict(type='content_block_start', index=3, content_block=dict(type='tool_use', id=tool, name='echo', input={})),
            dict(type='content_block_delta', index=3, delta=dict(type='input_json_delta', partial_json='{"x":')),
            dict(type='content_block_delta', index=3, delta=dict(type='input_json_delta', partial_json='1}')),
            dict(type='content_block_stop', index=3),
            dict(type='message_delta', delta={}, usage=dict(output_tokens=5, output_tokens_details=dict(thinking_tokens=4))),
            dict(type='message_delta', delta=dict(stop_reason='tool_use', stop_sequence=None), usage=dict(output_tokens=9)),
            dict(type='message_stop'),
        ]
    return dict(role=role, mode=mode, model=model, client='synthetic-1', template='thinking-tools-v1',
                session='demo-' + role, request='r-' + role, source_request='r-D' if role == 'D' else None,
                config='100' if role == 'D' else None, wire=deepcopy(wire), sdk=deepcopy(sdk),
                history=deepcopy(history), source_usage=deepcopy(USAGE) if role == 'D' else None)


ERROR = {'type': 'error', 'error': {'type': 'invalid_request_error', 'param': 'priority',
                                   'message': 'Synthetic unsupported priority'}}
HEADERS = {'content-type': 'application/json', 'cache-control': 'no-cache', 'request-id': 'demo',
           'x-ratelimit-remaining': '2'}


def parameter():
    baseline = {'max_tokens': 16}
    variant = dict(baseline, priority='demo')
    return dict(name='priority', model=MODEL, baseline=baseline, baseline_effect=True, variant=variant,
                outbound=variant.copy(), comparable=True,
                A=dict(http=200), B=dict(http=200, effect=True),
                C=dict(http=400, body=deepcopy(ERROR), headers=HEADERS.copy()),
                D=dict(http=400, body=deepcopy(ERROR), headers=HEADERS.copy(), sdk_error=True))


# Units are fictional. Recomputed amount is a separate observation, not a price formula.
BILL = dict(request='demo', source_request='demo', settlement_request='demo', log_request='demo',
            model=MODEL, route='demo', isolated=True, settled=True, unit='demo', price_version='demo',
            multiplier=1, rounding='demo', source=deepcopy(USAGE), settlement=deepcopy(USAGE),
            before=1000, after=928, recomputed=72, log_net=72,
            attempts=[dict(id=1, result='rejected', used=False, reserve=12, refund=12, extra=0, due=0),
                      dict(id=2, result='success', used=True, reserve=100, refund=28, extra=0, due=72)])


# scenario, seconds since initial write, read, short creation, long creation
CACHE_TRACE = (
    ('none', 0, 0, 0, 0), ('5m', 0, 0, 15, 0), ('hit', 60, 15, 0, 0),
    ('1h', 0, 0, 0, 30), ('hit', 90, 30, 0, 0), ('mixed', 100, 30, 10, 0),
    ('hit', 130, 40, 0, 0), ('hit', 160, 40, 0, 0),
)


def old_history(model):
    row = sample(model=model)
    row['history'][0]['content'][0]['citations'] = []
    return row


def stream_error():
    case = parameter()
    case['D'] = dict(http=200, headers={**HEADERS, 'content-type': 'text/event-stream'},
                     events=[dict(type='message_start'), deepcopy(ERROR)], sdk_error=True)
    return case
