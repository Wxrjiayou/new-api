"""Live Claude Messages acceptance probe. No traffic without --live. JSONL contains metadata only."""
import argparse
import base64
import hashlib
from concurrent.futures import ThreadPoolExecutor
import collections
import contextlib
import http.client
import ipaddress
import json
import os
import re
import socket
import subprocess
import time
from urllib.parse import urlsplit

GROUPS = {'A': 'CCOOAPI', 'B': 'NEWAPI', 'C': 'LYYUEQIAN', 'D': 'NEWAPI_OFF'}
CASES = ('plain', 'sse', 'bad_stream', 'conflict', 'zero', 'missing', 'thinking', 'thinking_sse', 'tools', 'journey', 'journey_sse', 'journey_plain', 'cache_5m','cache_1h','tool_error','cancel_sse','sdk_sse','sdk_projected')
PARAMS = {
    'temp0': {'temperature':0}, 'temp1': {'temperature':1}, 'p0':{'top_p':0}, 'p1':{'top_p':1},
    'k0':{'top_k':0}, 'k501':{'top_k':501}, 'stop_seq':{'stop_sequences':['END']},
    'think_off':{'thinking':{'type':'disabled'}}, 'think_adaptive':{'thinking':{'type':'adaptive'}},
    'budget_valid':{'max_tokens':1200,'thinking':{'type':'enabled','budget_tokens':1024}},
    'budget_small':{'max_tokens':1200,'thinking':{'type':'enabled','budget_tokens':1}},
    'budget_equal':{'max_tokens':1024,'thinking':{'type':'enabled','budget_tokens':1024}},
    'budget_over':{'max_tokens':1024,'thinking':{'type':'enabled','budget_tokens':1025}},
    'effort':{'output_config':{'effort':'low'}}, 'priority':{'service_tier':'priority'},
    'geo':{'inference_geo':'us'}, 'metadata':{'metadata':{'user_id':'bdrk-test'}},
    'system':{'system':'Reply only OK.'}, 'disabled_stream':{'stream':False},
    'empty_messages':{'messages':[]}, 'unsupported_tool':{'tools':[{'type':'code_execution_20250825','name':'code_execution'}]},
    'choice_any':{'tool_choice':{'type':'any'}},'choice_named':{'tool_choice':{'type':'tool','name':'echo'}},
    'no_parallel':{'tool_choice':{'type':'auto','disable_parallel_tool_use':True}},
    'think_temperature':{'thinking':{'type':'adaptive'},'temperature':0},
    'think_p':{'thinking':{'type':'adaptive'},'top_p':0},
    'effort_high':{'output_config':{'effort':'high'}}, 'budget_second':{'max_tokens':1616,'thinking':{'type':'enabled','budget_tokens':1280}}, 'think_unknown':{'thinking':{'type':'unsupported'}}, 'force_limit':{'max_tokens':1},
}

CHANNEL_LABELS = {'A': '原始上游基线（直连）', 'B': '待验收的 new-api 网关', 'C': '参考渠道（直连）', 'D': '关闭 BDRK 的对照网关'}
CASE_LABELS = {
    'models': '查询渠道公布的 Claude 模型列表，不调用模型生成内容',
    'plain': '发送普通非流式消息，检查响应字段、停止原因和用量',
    'sse': '发送流式消息，检查 SSE 事件顺序、内容块闭合和正常结束',
    'bad_stream': '流式请求设置越界温度 temperature=2，检查首个事件前的错误状态、响应头和错误体',
    'conflict': '同时设置 temperature=0.5 和 top_p=0.9，比较渠道是否接受',
    'missing': '省略 max_tokens，比较必填参数的校验行为',
    'zero': '设置 max_tokens=0，比较零值的校验行为',
    'thinking': '普通 Thinking 消息与签名续聊', 'thinking_sse': '手写 SSE 客户端的 Thinking 消息与完整内容块回传',
    'sdk_sse': '官方 SDK 聚合流式内容后，按已设置字段完整回传',
    'sdk_projected': '官方 SDK 流式续聊，仅回传对应块类型允许的请求字段，保留原 thinking 和签名',
    'tools': '请求并行调用两次 echo，然后回传工具结果', 'tool_error': '请求并行调用 echo，然后回传标记为失败的工具结果',
    'journey': '普通与 SSE 交替的七轮 Thinking 和工具任务', 'journey_sse': '全程 SSE 的七轮 Thinking 和工具任务',
    'journey_plain': '全程非流式的七轮 Thinking 和工具任务',
    'cache_5m': '5 分钟提示缓存写入与读取', 'cache_1h': '1 小时提示缓存写入与读取',
    'cancel_sse': '客户端收到首个内容增量后主动断开，观察流式取消',
}
PARAM_LABELS = {
    'temperature':'采样温度', 'top_p':'核采样概率', 'top_k':'候选词数量', 'stop_sequences':'自定义停止序列',
    'thinking':'思考模式或预算', 'max_tokens':'输出上限', 'output_config':'推理强度', 'service_tier':'服务优先级',
    'inference_geo':'推理地域', 'metadata':'客户端元数据', 'system':'系统提示', 'stream':'流式开关',
    'messages':'消息列表', 'tools':'服务端工具支持', 'tool_choice':'工具选择及并行策略',
}


def describe_record(row, host):
    case = row['case']
    if case in PARAMS:
        params = PARAMS[case]
        subject = '、'.join(PARAM_LABELS[key] for key in params)
        detail = f'参数兼容性：{subject}；测试设置 ' + json.dumps(params, ensure_ascii=False, separators=(',', ':'))
    else:
        detail = CASE_LABELS[case]
    turn = row.get('turn')
    if case.startswith('journey'):
        detail += '；本轮：' + ('初次计算', '换一种方法复核', '请求单次工具调用', '回传上轮结果并要求说明', '请求两次并行调用', '回传上轮结果并要求说明', '总结计算与工具结果')[turn-1]
    elif case.startswith('cache_'):
        detail += '；本轮：' + ('首次发送缓存前缀，观察写入' if turn == 1 else '重复相同前缀，观察是否命中')
    elif case in ('tools', 'tool_error'):
        detail += '；本轮：' + ('请求工具调用' if turn == 1 else '回传工具结果，检查能否续聊')
    elif case in ('thinking', 'thinking_sse', 'sdk_sse', 'sdk_projected'):
        detail += '；本轮：' + ('发送首轮请求，观察是否返回签名' if turn == 1 else '回传本渠道上一轮内容，检查是否接受续聊')
    return {'测试渠道': f"{row['group']} 组｜{CHANNEL_LABELS[row['group']]}｜{host}", '测试内容': detail, **row}

ID = re.compile(r'[a-zA-Z0-9._:/-]{1,96}\Z')
FIELDS = set('type id model role content container stop_reason stop_sequence stop_details usage context_management input_tokens output_tokens cache_creation_input_tokens cache_read_input_tokens cache_creation ephemeral_5m_input_tokens ephemeral_1h_input_tokens output_tokens_details thinking_tokens service_tier inference_geo server_tool_use iterations speed text thinking signature data name input caller index delta message stop_reason invocationMetrics amazon-bedrock-invocationMetrics inputTokenCount outputTokenCount invocationLatency firstByteLatency cacheReadInputTokenCount cacheWriteInputTokenCount'.split())

def shape(obj):
    if isinstance(obj, dict):
        return {k if k in FIELDS else 'other:'+k if re.fullmatch('[A-Za-z_][-A-Za-z_0-9]{0,40}',k) else 'other':shape(v) for k,v in sorted(obj.items())}
    if isinstance(obj, list): return [shape(v) for v in obj[:4]]
    return type(obj).__name__ if obj is not None else 'null'

@contextlib.contextmanager
def tunnel(alias, host, port):
    # Authenticate the named SSH host, not a forwarding service or arbitrary jump host.
    conf = subprocess.check_output(['ssh','-G',alias], text=True,stderr=subprocess.DEVNULL)
    if f'hostname {host}' not in conf.splitlines(): raise ValueError('SSH host mismatch')
    with socket.socket() as s:
        s.bind(('127.0.0.1',0)); local=s.getsockname()[1]
    cmd=['ssh','-NT','-o','BatchMode=yes','-o','StrictHostKeyChecking=yes','-o','UpdateHostKeys=no','-o','ForwardAgent=no','-o','ExitOnForwardFailure=yes','-o','ConnectTimeout=10','-L',f'127.0.0.1:{local}:{host}:{port}',alias]
    with subprocess.Popen(cmd,stdin=subprocess.DEVNULL,stdout=subprocess.DEVNULL,stderr=subprocess.DEVNULL) as p:
        try:
            for _ in range(100):
                if p.poll() is not None: raise OSError('SSH forwarding failed')
                try:
                    with socket.create_connection(('127.0.0.1',local),timeout=.2): break
                except OSError: time.sleep(.1)
            else: raise TimeoutError('SSH forwarding unavailable')
            yield local
        finally: p.terminate()


def request(endpoint, path, payload=None, cancel=False):
    url,key,local=endpoint
    conn=(http.client.HTTPConnection('127.0.0.1',local,timeout=45) if local else http.client.HTTPSConnection(url.hostname,url.port or 443,timeout=45))
    start=time.monotonic(); meta={}; events=[]; msg={}
    try:
        headers={'Host':url.netloc,'anthropic-version':'2023-06-01','Content-Type':'application/json'}
        headers['Authorization' if payload is None else 'x-api-key']=('Bearer ' if payload is None else '')+key
        conn.request('GET' if payload is None else 'POST',path,headers=headers,body=None if payload is None else json.dumps(payload).encode())
        r=conn.getresponse(); meta.update(status=r.status,headers_ms=round(1000*(time.monotonic()-start)),headers={k:r.getheader(k) for k in ('Content-Type','Cache-Control','X-Accel-Buffering','Transfer-Encoding')},id_headers=[k for k in ('Request-Id','x-amzn-requestid','Retry-After') if r.getheader(k)])
        first=r.read(1); meta['body_first_ms']=round(1000*(time.monotonic()-start)); blocks={}; fragments={}; mismatches=0; active=set(); errors=[]
        if r.status==200 and payload and payload.get('stream') and 'text/event-stream' in (r.getheader('Content-Type') or ''):
            line=first+r.readline(); event=''; parts=[]; total=0
            while line:
                total+=len(line)
                if total>4000000: raise ValueError('Response size limit')
                line=line.rstrip(b'\r\n')
                if not line and parts:
                    data=b'\n'.join(parts); parts=[]
                    if data==b'[DONE]': events.append('[DONE]')
                    else:
                        d=json.loads(data); typ=d.get('type'); events.append(typ); mismatches+=event!=typ
                        meta.setdefault('event_first_ms',round(1000*(time.monotonic()-start))); i=d.get('index'); delta=d.get('delta',{})
                        if cancel and typ=='content_block_delta':
                            meta['client_cancelled']=True; break
                        if typ=='message_start': msg=d['message']; meta['start_shape']=shape(msg)
                        elif typ=='content_block_start':
                            if i in blocks: errors.append('duplicate_index')
                            blocks[i]=dict(d['content_block']); active.add(i)
                        elif typ=='content_block_delta':
                            if i not in active: errors.append('delta_without_open_block')
                            block=blocks[i]; dt=delta['type']; meta.setdefault('delta_types',[])
                            if dt not in meta['delta_types']: meta['delta_types'].append(dt)
                            for k in ('text','thinking','signature'):
                                if k in delta: block[k]=block.get(k,'')+delta[k]
                            if 'partial_json' in delta: fragments[i]=fragments.get(i,'')+delta['partial_json']
                        elif typ=='content_block_stop':
                            if i not in active: errors.append('stop_without_open_block')
                            active.discard(i)
                            if i in fragments and fragments[i]: blocks[i]['input']=json.loads(fragments[i])
                        elif typ=='message_delta':
                            msg.update(delta); meta['delta_usage']=shape(d.get('usage')); msg.setdefault('usage',{}).update(d.get('usage',{}))
                        elif typ=='message_stop': meta['stop_shape']=shape(d)
                    event=''
                elif line.startswith(b'event:'): event=line[6:].strip().decode()
                elif line.startswith(b'data:'): parts.append(line[5:].lstrip())
                line=r.readline()
            msg['content']=[blocks[i] for i in sorted(blocks)]; meta.update(open_blocks=len(active),event_errors=errors,event_counts=dict(collections.Counter(events)),order=list(dict.fromkeys(events)),terminal=events[-1] if events else None,event_mismatches=mismatches)
        else:
            raw=first+r.read(4000000); obj=json.loads(raw)
            if payload is None and r.status==200: meta['models']=sorted({m['id'] for m in obj.get('data',[]) if isinstance(m,dict) and ID.fullmatch(m.get('id','')) and 'claude' in m['id'].lower()})
            elif obj.get('type')=='message': msg=obj
            else:
                err=obj.get('error',{}); err=err if isinstance(err,dict) else {}; code=str(err.get('type','')); meta['error_type']=code if ID.fullmatch(code) or code=='<nil>' else 'other'; text=str(err.get('message','')); meta['error_tags']=[v for v in ('InvokeModelWithResponseStream','ValidationException','temperature','top_p','max_tokens','signature','thinking','must be','modified','empty','tool_use','tool_result','messages','content','invalid','budget','not supported','quota','channel','model','overloaded','context','timeout','access') if v.lower() in text.lower()]; meta['error_shape']=shape(obj)
        if msg or meta.get('client_cancelled'):
            rid=r.getheader('X-Oneapi-Request-Id')
            if rid: meta['request_ref']=hashlib.sha256(rid.encode()).hexdigest()[:24]
            mid=str(msg.get('id','')); meta['id_family']=next((v for v in ('msg_bdrk_','msg_','bedrock-') if mid.startswith(v)), 'other')
            for b in msg.get('content',[]):
                sig=b.get('signature')
                if isinstance(sig,str) and sig:
                    try: base64.b64decode(sig,validate=True); valid=True
                    except ValueError: valid=False
                    meta.setdefault('base64_valid',[]).append(valid)
            content=msg.get('content',[]); meta.update(message_shape=shape(msg),role=msg.get('role'),stop=msg.get('stop_reason'),types=[b.get('type') for b in content],signature_lengths=[len(b['signature']) for b in content if isinstance(b.get('signature'),str) and b['signature']],usage={k:v for k,v in msg.get('usage',{}).items() if isinstance(v,int)},tools=sum(b.get('type')=='tool_use' for b in content))
    except (ValueError, OSError, http.client.HTTPException, KeyError, TypeError) as e: meta['exception']=type(e).__name__
    finally: conn.close(); meta['total_ms']=round(1000*(time.monotonic()-start))
    return meta,msg


def sdk_case(endpoint,model,case):
    # Optional dependency for the SDK-specific replay; ordinary probes use only the standard library.
    import anthropic
    import httpx2
    from importlib.metadata import version
    url,key,port=endpoint
    history=[{'role':'user','content':'Three buses leave at 07:12, 07:26 and 08:03 and repeat every 24, 35 and 42 minutes. Determine whether any two next coincide before noon. Explain how you checked each pair.'}]
    rows=[]; client=anthropic.Anthropic(api_key=key,base_url=f'http://127.0.0.1:{port}' if port else url.geturl(),default_headers={'Host':url.netloc},max_retries=0,timeout=45,http_client=httpx2.Client(trust_env=False,follow_redirects=False,timeout=45))
    with client:
        for turn in (1,2):
            start=time.monotonic(); row={'sdk':version('anthropic'),'turn':turn,'stream':True}; rows.append(row)
            try:
                with client.messages.stream(model=model,max_tokens=1536,thinking={'type':'adaptive'},messages=history) as stream:
                    m=stream.get_final_message(); row['status']=200
                blocks=[b.model_dump(mode='json',exclude_unset=True) for b in m.content]; sigs=[b['signature'] for b in blocks if b.get('signature')]
                row.update(types=[b['type'] for b in blocks],signature_lengths=list(map(len,sigs)),stop=m.stop_reason,block_keys=[sorted(b) for b in blocks]);
                if turn==1 and not sigs: break
                if case=='sdk_projected':
                    keep={'text':('type','text'),'thinking':('type','thinking','signature'),'redacted_thinking':('type','data')}
                    blocks=[{k:v for k,v in b.items() if k in keep.get(b['type'],b.keys())} for b in blocks]
                history.extend([{'role':'assistant','content':blocks},{'role':'user','content':'Check your result another way. Which pair meets first?'}])
            except anthropic.APIError as exc:
                row['status']=getattr(exc,'status_code',None); row['exception']=type(exc).__name__; text=str(exc).lower(); row['error_tags']=[t for t in ('thinking','signature','messages','content','not allowed','extra','invalid','modified','required','tool','budget') if t in text]; break
            finally: row['total_ms']=round(1000*(time.monotonic()-start))
    return rows


def run_case(endpoint, model, case):
    if case.startswith('sdk_'): return sdk_case(endpoint,model,case)
    tools=[{'name':'echo','description':'Return the supplied string.','input_schema':{'type':'object','properties':{'value':{'type':'string'}},'required':['value']}}]
    thinking=case.startswith('thinking') or case.startswith('journey'); prompt='Reply only OK.'
    if thinking: prompt='Compute 27*34-19*12. Check independently with another method, then give only the final integer.'
    if case in ('tools','tool_error'): prompt='Call echo twice in parallel, once for A and once for B. Do not answer before both results.'
    history=[{'role':'user','content':prompt}]; p={'model':model,'max_tokens':1536 if thinking else 256 if case in ('tools','tool_error') else 16,'messages':history,'stream':case in ('sse','bad_stream','thinking_sse','cancel_sse')}
    if thinking: p['thinking']={'type':'enabled','budget_tokens':1024} if 'haiku-4-5' in model else {'type':'adaptive'}
    if case in ('tools','tool_error') or case.startswith('journey'): p['tools']=tools
    if case=='bad_stream': p['temperature']=2
    if case=='conflict': p.update(temperature=.5,top_p=.9)
    if case=='zero': p['max_tokens']=0
    if case=='missing': del p['max_tokens']
    if case in ('choice_named','choice_any','no_parallel'): p['tools']=tools
    if case=='cancel_sse':
        p['max_tokens']=96; history[0]['content']='Count from one to twenty in words.'
    if case=='force_limit': history[0]['content']='Count aloud from one to twenty.'
    if case=='stop_seq': history[0]['content']='Output exactly: one END two.'
    p.update(PARAMS.get(case,{}))
    if case.startswith('cache_'):
        ttl=case.split('_')[1]; p['system']=[{'type':'text','text':'Synthetic cache reference '+str(os.getpid())+' '+ttl+'\n'+''.join(f'Reference {i}: blue north.\n' for i in range(1050)), 'cache_control':{'type':'ephemeral','ttl':ttl}}]
    rows=[]
    for turn in range(1,8 if case.startswith('journey') else 3 if thinking or case in ('tools','tool_error') or case.startswith('cache_') else 2):
        if case.startswith('journey'): p['stream']=turn%2==0 if case=='journey' else case=='journey_sse'
        meta,msg=request(endpoint,'/v1/messages',p,cancel=case=='cancel_sse'); rows.append(meta); meta.update(turn=turn,stream=p['stream'])
        if meta.get('exception') or meta.get('status')!=200 or not msg.get('content'): break
        if case.startswith('cache_'): continue
        content=msg['content']; history.append({'role':'assistant','content':content}); used=[b for b in content if b.get('type')=='tool_use']; results=[{'type':'tool_result','tool_use_id':b['id'],'content':'simulated echo returned '+str(b.get('input',{}).get('value',''))[:40]} for b in used]
        if case=='tool_error':
            for b in results: b.update(is_error=True,content='Simulated tool failure')
        if case.startswith('thinking') and not meta.get('signature_lengths'): break
        if case in ('tools','tool_error') and not used: break
        text={1:'Verify the result by a different calculation.',2:'Call echo once with A.',3:'Briefly state the received result.',4:'Now call echo twice in parallel for A and B.',5:'Briefly state both results.',6:'Summarize the calculation and tools.'}.get(turn,'Respond OK.')
        history.append({'role':'user','content':results+[{'type':'text','text':text}] if results else text})
    return rows


def ledger(endpoint, rows):
    url,key,port=endpoint
    def get(path):
        c=http.client.HTTPConnection('127.0.0.1',port,timeout=12) if port else http.client.HTTPSConnection(url.hostname,url.port or 443,timeout=12)
        try:
            c.request('GET',path,headers={'Host':url.netloc,'Authorization':'Bearer '+key}); r=c.getresponse()
            if r.status!=200: return None
            return json.loads(r.read(2000000)).get('data')
        finally: c.close()
    # Raw token logs and quota balances never leave memory; emit only matched test rows / deltas.
    try:
        if rows is None:
            d=get('/api/usage/token/') or {}; u=d.get('user_quota') or {}; return (d.get('total_used'),u.get('total_available'))
        refs={r['request_ref']:r for r in rows if r.get('request_ref')}
        for item in get('/api/log/token') or []:
            ref=hashlib.sha256(item.get('request_id','').encode()).hexdigest()[:24]
            if ref in refs and item.get('type')==2:
                refs[ref].setdefault('matched_logs',[]).append({k:item.get(k) for k in ('channel','prompt_tokens','completion_tokens','quota')})
    except (ValueError,TypeError,AttributeError,OSError,http.client.HTTPException): pass
    return (None,None)

def main():
    a=argparse.ArgumentParser(description=__doc__); a.add_argument('--live',action='store_true'); a.add_argument('--ssh-alias'); a.add_argument('--ledger',action='store_true'); a.add_argument('--model',action='append'); a.add_argument('--cases',default=''); a.add_argument('--workers',type=int,choices=(1,2,3),default=1); a.add_argument('--output',type=argparse.FileType('x',encoding='utf8')); args=a.parse_args()
    if not args.live: print('Offline: no requests sent.'); return
    cases=args.cases.split(',') if args.cases else []
    if any(case not in CASES and case not in PARAMS for case in cases): a.error('Unsupported case')
    def emit(row):
        host = eps[row['group']][0].netloc
        print(json.dumps(describe_record(row, host), ensure_ascii=False), file=args.output, flush=True)
    with contextlib.ExitStack() as stack:
        eps={}; lists={}
        for group,prefix in GROUPS.items():
            key=os.getenv(prefix+'_API_KEY'); base=os.getenv(prefix+'_BASE_URL')
            if not key or not base: continue
            url=urlsplit(base); local=None
            if url.username or url.password or url.query or url.fragment or url.path.strip('/'): raise ValueError('Base must be an origin')
            if url.scheme!='https':
                if url.scheme!='http' or group not in ('B','D') or not args.ssh_alias: raise ValueError('Use TLS or a host-verified SSH tunnel')
                ipaddress.ip_address(url.hostname); local=stack.enter_context(tunnel(args.ssh_alias,url.hostname,url.port or 80))
            eps[group]=(url,key,local); meta,_=request(eps[group],'/v1/models'); emit(dict(group=group,case='models',**meta)); lists[group]=set(meta.get('models',[]))
        common=set.intersection(*(lists.get(g,set()) for g in 'ABC')); models=sorted(set(args.model) if args.model else common)
        with ThreadPoolExecutor(args.workers) as pool:
            for model in models:
                for case in cases:
                    before=ledger(eps['B'],None) if args.ledger and 'B' in eps else None
                    jobs={g:pool.submit(run_case,ep,model,case) for g,ep in eps.items() if model in lists[g]}
                    for g,job in jobs.items():
                        rows=job.result()
                        if g=='B' and before:
                            if any(r.get('client_cancelled') for r in rows): time.sleep(2)
                            ledger(eps[g],rows); after=ledger(eps[g],None)
                            for idx,name in enumerate(('token_used_delta','wallet_available_delta')):
                                if all(isinstance(x,int) for x in (before[idx],after[idx])): rows[-1][name]=after[idx]-before[idx]
                        for row in rows: emit(dict(group=g,model=model,case=case,**row))
if __name__=='__main__': main()
