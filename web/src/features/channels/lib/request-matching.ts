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
export type Leaf = {
  source: string
  field: string
  type?: string
  op: string
  value?: string | boolean | number | string[]
}
export type Group = { name?: string; op: string; children: (Leaf | Group)[] }
export type MatchingRule = {
  version: 1 | 2
  skip_when_bound?: boolean
  enabled: boolean
  scope: {
    mode: 'all' | 'selected'
    models?: string[]
    method?: string
    path?: string
  }
  root: Group | null
}
export const presets: Record<string, string> = {
  'header.User-Agent': 'string',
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
export const userAgentOps = ['eq', 'in', 'regex']
export const ops: Record<string, string[]> = {
  string: ['eq', 'ne', 'contains', 'not_contains', 'regex', 'in'],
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

ops.object = ops.array
export const methods = [
  'POST',
  'GET',
  'PUT',
  'PATCH',
  'DELETE',
  'HEAD',
  'OPTIONS',
]
export const maxRuleBytes = 16384
const bytes = (value: string) => new TextEncoder().encode(value).length
function fields(
  value: unknown,
  allowed: string[]
): value is Record<string, unknown> {
  return (
    !!value &&
    typeof value === 'object' &&
    !Array.isArray(value) &&
    Object.keys(value).every((key) => allowed.includes(key))
  )
}

// Check raw keys before JSON.parse can silently discard a duplicate.
export function parseRule(text: string): MatchingRule {
  if (bytes(text) > maxRuleBytes) throw new Error('16 KiB')
  const rule: unknown = JSON.parse(text)
  const stack: Set<string>[] = []
  for (const token of text.matchAll(/"(?:[^"\\]|\\.)*"\s*:?|[{}]/g)) {
    const part = token[0]
    if (part === '{') stack.push(new Set())
    if (part === '}') stack.pop()
    if (part.endsWith(':')) {
      const key: string = JSON.parse(part.slice(0, -1))
      const keys = stack.at(-1)
      if (keys?.has(key)) throw new Error(key)
      keys?.add(key)
    }
  }
  const issue = ruleError(rule)
  if (issue) throw new Error(issue)
  return rule as MatchingRule
}

export function ruleError(rule: unknown): string {
  if (
    !fields(rule, ['version', 'enabled', 'scope', 'root', 'skip_when_bound'])
  ) {
    return 'rule'
  }
  const { version, enabled, scope, root, skip_when_bound: skip } = rule
  if (version !== 1 && version !== 2) return 'version'
  if (typeof enabled !== 'boolean') return 'enabled'
  if (skip !== undefined && (version === 1 || typeof skip !== 'boolean')) {
    return 'skip_when_bound'
  }
  if (
    !fields(
      scope,
      version === 1 ? ['mode', 'models'] : ['mode', 'models', 'method', 'path']
    )
  ) {
    return 'scope'
  }
  if (
    scope.method !== undefined &&
    (typeof scope.method !== 'string' || !methods.includes(scope.method))
  ) {
    return 'scope.method'
  }
  if (
    scope.path !== undefined &&
    (typeof scope.path !== 'string' ||
      bytes(scope.path) > 256 ||
      !/^\/[^\s?#]*$/.test(scope.path))
  ) {
    return 'scope.path'
  }
  const models = scope.models === undefined ? [] : scope.models
  if (
    !Array.isArray(models) ||
    !models.every((m) => typeof m === 'string' && m.trim()) ||
    !(scope.mode === 'all'
      ? !models.length
      : scope.mode === 'selected' && models.length)
  ) {
    return 'scope.models'
  }
  let leaves = 0
  function check(node: unknown, path: string, depth: number): string {
    if (
      fields(node, ['name', 'op', 'children']) &&
      (node.op === 'all' || node.op === 'any')
    ) {
      if (
        depth > 4 * Number(version) ||
        !Array.isArray(node.children) ||
        !node.children.length
      ) {
        return path
      }
      if (
        node.name !== undefined &&
        (version === 1 ||
          typeof node.name !== 'string' ||
          bytes(node.name) > 128)
      ) {
        return `${path}.name`
      }
      for (const [i, child] of node.children.entries()) {
        const issue = check(child, `${path}.${i}`, depth + 1)
        if (issue) return issue
      }
      return ''
    }
    if (
      depth === 1 ||
      ++leaves > 32 * Number(version) ||
      !fields(node, ['source', 'field', 'op', 'type', 'value'])
    ) {
      return path
    }
    const { source, field, op, type, value } = node
    if (
      typeof field !== 'string' ||
      bytes(field) > 256 ||
      /[*[\]]/.test(field) ||
      field.split('.').some((part) => !part.trim())
    ) {
      return `${path}.field`
    }
    if (
      typeof op !== 'string' ||
      (type !== undefined && typeof type !== 'string')
    ) {
      return `${path}.op`
    }
    if (source === 'header') {
      if (
        version === 1 ||
        field.toLowerCase() !== 'user-agent' ||
        type !== 'string' ||
        !userAgentOps.includes(op)
      ) {
        return `${path}.field`
      }
    } else if (
      source !== 'body' &&
      (!(source === 'request' || source === 'feature') ||
        !type ||
        presets[`${source}.${field}`] !== type)
    ) {
      return `${path}.source`
    }
    if (
      type === 'presence' ||
      (version === 1 && (type === 'object' || op === 'in')) ||
      !Object.hasOwn(ops, type ?? 'presence') ||
      !ops[type ?? 'presence'].includes(op)
    ) {
      return `${path}.op`
    }
    if (!type || op === 'empty' || op === 'not_empty') {
      return value === undefined &&
        (!op.endsWith('_recursive') || !field.includes('.'))
        ? ''
        : `${path}.value`
    }
    if (op === 'in') {
      return Array.isArray(value) &&
        value.length &&
        value.every((x) => typeof x === 'string' && x.length)
        ? ''
        : `${path}.value`
    }
    if (type === 'string') {
      return typeof value === 'string' &&
        (op !== 'regex' ||
          (bytes(value) <= 512 && (source !== 'header' || value !== '')))
        ? ''
        : `${path}.value`
    }
    if (type === 'boolean') {
      return typeof value === 'boolean' ? '' : `${path}.value`
    }
    return typeof value === 'number' &&
      Number.isFinite(value) &&
      (type === 'number' || (Number.isSafeInteger(value) && value >= 0))
      ? ''
      : `${path}.value`
  }
  const issue = root === null && !enabled ? '' : check(root, 'root', 1)
  return issue || (bytes(JSON.stringify(rule)) > maxRuleBytes ? '16 KiB' : '')
}
