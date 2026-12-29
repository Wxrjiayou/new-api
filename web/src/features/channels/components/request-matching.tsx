/*
Copyright (C) 2023-2026 QuantumNous

This program is free software: you can redistribute it and/or modify
it under the terms of the GNU Affero General Public License as
published by the Free Software Foundation, either version 3 of the
License, or (at your option) any later version.

This program is distributed in the hope that it will be useful,
but WITHOUT ANY WARRANTY; without even the implied warranty of
MERCHANTABILITY or FITNESS FOR A PARTICULAR PURPOSE. See the
GNU Affero General Public License for more details.

You should have received a copy of the GNU Affero General Public License
along with this program. If not, see <https://www.gnu.org/licenses/>.

For commercial licensing, please contact support@quantumnous.com
*/
import { useRef, useState } from 'react'
import { useTranslation } from 'react-i18next'

import { ConfirmDialog } from '@/components/confirm-dialog'
import { JsonCodeEditor } from '@/components/json-code-editor'
import { MultiSelect } from '@/components/multi-select'
import { RequestMatchResult } from '@/components/request-match-result'
import { Button } from '@/components/ui/button'
import { Input } from '@/components/ui/input'
import { NativeSelect, NativeSelectOption } from '@/components/ui/native-select'
import { Switch } from '@/components/ui/switch'
import { api } from '@/lib/api'
import { formatNumber } from '@/lib/format'

import awsbFirstTurn from '../lib/awsb-first-turn.json'

type Leaf = {
  source: string
  field: string
  type?: string
  op: string
  value?: string | boolean | number
}
type Group = { op: string; children: (Leaf | Group)[] }
export type MatchingRule = {
  version: 1
  enabled: boolean
  scope: { mode: 'all' | 'selected'; models?: string[] }
  root: Group | null
}
const presets: Record<string, string> = {
  'request.protocol': 'string',
  'request.path': 'string',
  'request.model': 'string',
  'feature.input_tokens': 'integer',
  'feature.user_text_bytes': 'integer',
  'feature.last_user_text_bytes': 'integer',
  'feature.last_user_text_blocks': 'integer',
  'feature.first_turn': 'boolean',
  'feature.has_assistant_history': 'boolean',
  'body.system': 'presence',
  'body.stream': 'boolean',
  'body.max_tokens': 'number',
  'body.temperature': 'number',
  'body.thinking.type': 'string',
  'body.thinking.display': 'string',
  'body.tools': 'presence',
  'body.cache_control': 'presence',
  'body.messages': 'array',
}
const ops: Record<string, string[]> = {
  string: ['eq', 'ne', 'contains', 'not_contains', 'regex'],
  number: ['eq', 'ne', 'gt', 'gte', 'lt', 'lte'],
  integer: ['eq', 'ne', 'gt', 'gte', 'lt', 'lte'],
  boolean: ['eq', 'ne'],
  presence: ['exists', 'absent', 'exists_recursive', 'absent_recursive'],
  array: [
    'empty',
    'not_empty',
    'len_eq',
    'len_gt',
    'len_gte',
    'len_lt',
    'len_lte',
  ],
}
function leaf(
  key = 'body.stream',
  kind = presets[key] || 'string',
  op = ops[kind][0]
): Leaf {
  const source = key.split('.')[0]
  const field = key.slice(source.length + 1)
  let value: Leaf['value']
  if (kind !== 'presence' && !['empty', 'not_empty'].includes(op)) {
    value = 0
    if (kind === 'boolean') value = false
    if (kind === 'string') value = ''
  }
  return {
    source,
    field,
    op,
    type: kind === 'presence' ? undefined : kind,
    value,
  }
}
const group = (): Group => ({ op: 'all', children: [leaf()] })
function Pick({
  options,
  value,
  change,
  label,
}: {
  options: string[]
  value: string
  change: (s: string) => void
  label: string
}) {
  const { t } = useTranslation()
  const labels: Record<string, string> = {
    all: t('Match all'),
    any: t('Match any'),
    string: t('String'),
    number: t('Number'),
    boolean: t('Boolean'),
    integer: t('Integer'),
    array: t('Array'),
    contains: t('Contains'),
    not_contains: t('Does not contain'),
    regex: t('Regular expression'),
    empty: t('Empty'),
    not_empty: t('Not empty'),
    len_eq: `${t('Length')} =`,
    len_gt: `${t('Length')} >`,
    len_gte: `${t('Length')} >=`,
    len_lt: `${t('Length')} <`,
    len_lte: `${t('Length')} <=`,
    'feature.input_tokens': t('Estimated input tokens'),
    'feature.user_text_bytes': t('User text bytes (UTF-8)'),
    'feature.last_user_text_bytes': t('Last user text bytes (UTF-8)'),
    'feature.last_user_text_blocks': t('Last user text blocks'),
    'feature.first_turn': t('Single user turn'),
    'feature.has_assistant_history': t('Contains assistant history'),
    eq: '=',
    ne: '!=',
    gte: '>=',
    lte: '<=',
    gt: '>',
    lt: '<',
    custom: t('Custom field'),
    presence: t('Field presence'),
    absent: t('Absent'),
    exists: t('Exists'),
    absent_recursive: t('Absent at every depth'),
    exists_recursive: t('Exists at any depth'),
  }
  return (
    <NativeSelect
      aria-label={label}
      className='max-w-full'
      value={value}
      onChange={(e) => change(e.target.value)}
    >
      {options.map((x) => (
        <NativeSelectOption key={x} value={x}>
          {labels[x] ?? x}
        </NativeSelectOption>
      ))}
    </NativeSelect>
  )
}
function countConditions(node: Group): number {
  return node.children.reduce(
    (sum, child) => sum + ('children' in child ? countConditions(child) : 1),
    0
  )
}
function Conditions({
  atLimit,
  node,
  depth,
  update,
}: {
  atLimit: boolean
  node: Group
  depth: number
  update: (n: Group) => void
}) {
  const { t } = useTranslation()
  const [customRows, setCustomRows] = useState<number[]>([])
  return (
    <div className='border-border space-y-3 rounded-md border p-3'>
      <div className='flex flex-wrap items-center gap-2'>
        <Pick
          label={t('Match all')}
          options={['all', 'any']}
          value={node.op}
          change={(op) => update({ ...node, op })}
        />
        <Button
          type='button'
          variant='outline'
          size='sm'
          disabled={atLimit}
          onClick={() =>
            update({ ...node, children: [...node.children, leaf()] })
          }
        >
          {t('Add condition')}
        </Button>
        {depth < 4 && (
          <Button
            type='button'
            variant='outline'
            size='sm'
            disabled={atLimit}
            onClick={() =>
              update({ ...node, children: [...node.children, group()] })
            }
          >
            {t('Add group')}
          </Button>
        )}
      </div>
      {node.children.map((child, i) => {
        const rowKey = `condition-${i}`
        const replace = (next: Leaf | Group) =>
          update({
            ...node,
            children: node.children.map((v, j) => (i === j ? next : v)),
          })
        const remove = (
          <Button
            type='button'
            variant='ghost'
            size='sm'
            disabled={node.children.length === 1}
            aria-label={t('Remove')}
            onClick={() => {
              setCustomRows((rows) =>
                rows.filter((x) => x !== i).map((x) => (x > i ? x - 1 : x))
              )
              update({
                ...node,
                children: node.children.filter((_, j) => j !== i),
              })
            }}
          >
            x
          </Button>
        )
        if ('children' in child) {
          return (
            <div key={rowKey} className='flex items-start'>
              <div className='min-w-0 flex-1'>
                <Conditions
                  atLimit={atLimit}
                  depth={depth + 1}
                  node={child}
                  update={replace}
                />
              </div>
              {remove}
            </div>
          )
        }
        const key = `${child.source}.${child.field}`
        const kind = child.type ?? 'presence'
        const custom = !(key in presets) || customRows.includes(i)
        return (
          <div key={rowKey} className='flex flex-wrap items-center gap-2'>
            <Pick
              label={t('Custom field')}
              options={[...Object.keys(presets), 'custom']}
              value={custom ? 'custom' : key}
              change={(v) => {
                setCustomRows((rows) =>
                  v === 'custom' ? [...rows, i] : rows.filter((x) => x !== i)
                )
                replace(leaf(v === 'custom' ? 'body.' : v))
              }}
            />
            {custom && (
              <Input
                className='w-40'
                aria-label={t('Custom field')}
                placeholder='messages.0.role'
                value={child.field}
                onChange={(e) => replace({ ...child, field: e.target.value })}
              />
            )}
            {child.source === 'body' && (
              <Pick
                label={t('Type')}
                options={Object.keys(ops)}
                value={kind}
                change={(k) => replace(leaf(key, k))}
              />
            )}
            <Pick
              label={t('Operator')}
              options={ops[kind] ?? []}
              value={child.op}
              change={(v) => {
                const next = leaf(key, kind, v)
                if (next.value !== undefined && child.value !== undefined) {
                  next.value = child.value
                }
                replace(next)
              }}
            />
            {typeof child.value === 'boolean' ? (
              <Pick
                label={t('Value')}
                options={['true', 'false']}
                value={String(child.value)}
                change={(v) => replace({ ...child, value: v === 'true' })}
              />
            ) : (
              child.value !== undefined && (
                <Input
                  className='w-36'
                  aria-label={t('Value')}
                  type={kind === 'string' ? 'text' : 'number'}
                  value={child.value}
                  onChange={(e) =>
                    replace({
                      ...child,
                      value:
                        kind === 'string' || !e.target.value
                          ? e.target.value
                          : Number(e.target.value),
                    })
                  }
                />
              )
            )}
            {remove}
          </div>
        )
      })}
    </div>
  )
}
type Outcome = {
  applicable: boolean
  matched: boolean
  steps: { path: string; result: string; reason?: string }[]
  input_tokens: number | null
  message_stats?: {
    user_text_bytes?: number
    last_user_text_bytes?: number
    last_user_text_blocks?: number
    first_turn: boolean
    has_assistant_history: boolean
  } | null
}
export function RequestMatching({
  value,
  models,
  onChange,
}: {
  value?: MatchingRule
  models: string[]
  onChange: (r: MatchingRule) => void
}) {
  const { t } = useTranslation()
  const r: MatchingRule = value ?? {
    version: 1,
    enabled: false,
    scope: { mode: 'all' },
    root: null,
  }
  const [templateOpen, setTemplateOpen] = useState(false)
  const [treeRevision, setTreeRevision] = useState(0)
  const [clear, setClear] = useState(false)
  const [source, setSource] = useState('')
  const [path, setPath] = useState('/v1/messages')
  const [body, setBody] = useState('')
  const [out, setOut] = useState<Outcome | null>(null)
  const [error, setError] = useState(false)
  const seq = useRef(0)
  function invalidate() {
    seq.current++
    setOut(null)
    setError(false)
  }
  function edit(patch: Partial<MatchingRule>) {
    invalidate()
    onChange({ ...r, ...patch })
  }
  async function run(copy: boolean) {
    invalidate()
    const id = seq.current
    try {
      if (copy) {
        const res = await api.get<{ success: boolean; data: { root: Group } }>(
          `/api/channel/${encodeURIComponent(source)}/request-matching`
        )
        if (id !== seq.current) return
        if (!res.data.success) throw new Error()
        setTreeRevision((n) => n + 1)
        edit({ root: res.data.data.root })
      } else {
        const res = await api.post<{ success: boolean; data: Outcome }>(
          '/api/channel/request-matching/test',
          { rule: r, path, body }
        )
        if (id !== seq.current) return
        if (!res.data.success) throw new Error()
        setOut(res.data.data)
      }
    } catch {
      if (id === seq.current) setError(true)
    }
  }
  return (
    <details className='space-y-3 rounded-lg border p-4'>
      <summary className='cursor-pointer text-sm font-medium'>
        {t('Request matching')} - {r.enabled ? t('Enabled') : t('Disabled')}
      </summary>
      <label className='flex items-center gap-2 text-sm'>
        <Switch
          checked={r.enabled}
          onCheckedChange={(enabled) =>
            edit({ enabled, root: r.root ?? group() })
          }
        />
        {t('Only allow matching requests')}
      </label>
      <p className='text-muted-foreground text-xs'>
        {t(
          'When disabled or outside the selected models, this channel accepts ordinary traffic.'
        )}
      </p>
      <label className='flex items-center gap-2 text-sm'>
        <Switch
          checked={r.scope.mode === 'selected'}
          onCheckedChange={(v) =>
            edit({
              scope: v ? { mode: 'selected', models: [] } : { mode: 'all' },
            })
          }
        />
        {t('Selected models only')}
      </label>
      {r.scope.mode === 'selected' && (
        <MultiSelect
          allowCreate
          options={models.map((m) => ({ label: m, value: m }))}
          selected={r.scope.models ?? []}
          onChange={(m) => edit({ scope: { mode: 'selected', models: m } })}
        />
      )}
      <Button
        variant='outline'
        type='button'
        onClick={() => setTemplateOpen(true)}
      >
        {t('AWSB first-turn template')}
      </Button>
      <ConfirmDialog
        open={templateOpen}
        onOpenChange={setTemplateOpen}
        title={t('Replace draft conditions?')}
        desc={t(
          'For claude-sonnet-4-6 Messages only. Replaces conditions, keeping the switch and model scope. Save to apply.'
        )}
        confirmText={t('AWSB first-turn template')}
        handleConfirm={() => {
          setTreeRevision((n) => n + 1)
          edit({ root: structuredClone(awsbFirstTurn) })
          setTemplateOpen(false)
        }}
      />
      {r.root ? (
        <Conditions
          key={treeRevision}
          atLimit={countConditions(r.root) >= 32}
          node={r.root}
          depth={1}
          update={(root) => edit({ root })}
        />
      ) : (
        <Button
          type='button'
          variant='outline'
          onClick={() => edit({ root: group() })}
        >
          {t('Add condition')}
        </Button>
      )}
      <div className='flex flex-wrap gap-2'>
        <Input
          className='w-32'
          placeholder={t('Channel ID')}
          aria-label={t('Channel ID')}
          value={source}
          onChange={(e) => {
            invalidate()
            setSource(e.target.value)
          }}
        />
        <Button
          type='button'
          variant='outline'
          disabled={!/^[1-9][0-9]*$/.test(source)}
          onClick={() => run(true)}
        >
          {t('Copy conditions')}
        </Button>
        <Button
          type='button'
          variant='ghost'
          disabled={!r.root}
          onClick={() => setClear(true)}
        >
          {t('Clear conditions')}
        </Button>
      </div>
      <ConfirmDialog
        open={clear}
        onOpenChange={setClear}
        title={t('Clear conditions')}
        desc={t('This disables matching and removes all conditions.')}
        destructive
        handleConfirm={() => {
          edit({ enabled: false, root: null, scope: { mode: 'all' } })
          setClear(false)
        }}
      />
      <Input
        value={path}
        aria-label={t('Request path')}
        onChange={(e) => {
          invalidate()
          setPath(e.target.value)
        }}
      />
      <JsonCodeEditor
        ariaLabel={t('Request body')}
        value={body}
        placeholder='{"model":"claude-opus","stream":false}'
        onChange={(s) => {
          invalidate()
          setBody(s)
        }}
      />
      <Button
        type='button'
        variant='outline'
        disabled={!r.root || !body}
        onClick={() => run(false)}
      >
        {t('Test draft')}
      </Button>
      {error && (
        <p role='alert' className='text-destructive'>
          {t('Check the rule, channel ID and request body.')}
        </p>
      )}
      {out && (
        <div role='status' className='space-y-1 text-sm'>
          <strong>
            {!out.applicable && t('Rule not active for this model')}
            {out.applicable && (out.matched ? t('Matched') : t('Excluded'))}
          </strong>
          {out.input_tokens !== null && (
            <p>
              {t('Estimated input tokens')}: {formatNumber(out.input_tokens)}
            </p>
          )}
          {out.message_stats && (
            <div className='space-y-1 text-xs'>
              <p>
                {t('User text bytes (UTF-8)')}:{' '}
                {out.message_stats.user_text_bytes == null
                  ? t('Input unavailable')
                  : formatNumber(out.message_stats.user_text_bytes)}
              </p>
              <p>
                {t('Last user text bytes (UTF-8)')}:{' '}
                {out.message_stats.last_user_text_bytes == null
                  ? t('Input unavailable')
                  : formatNumber(out.message_stats.last_user_text_bytes)}
              </p>
              <p>
                {t('Last user text blocks')}:{' '}
                {out.message_stats.last_user_text_blocks == null
                  ? t('Input unavailable')
                  : formatNumber(out.message_stats.last_user_text_blocks)}
              </p>
              <p>
                {t('Single user turn')}: {String(out.message_stats.first_turn)}{' '}
                · {t('Contains assistant history')}:{' '}
                {String(out.message_stats.has_assistant_history)}
              </p>
              <p className='text-muted-foreground'>
                {t(
                  'A string counts as one block. Mixed media makes text size unavailable.'
                )}
              </p>
            </div>
          )}
          {out.steps.map((s) => (
            <p key={s.path} className='font-mono text-xs'>
              {s.path}:{' '}
              <RequestMatchResult result={s.result} reason={s.reason} />
            </p>
          ))}
        </div>
      )}
    </details>
  )
}
