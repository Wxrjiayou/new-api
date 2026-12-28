import {
  fireEvent,
  render,
  screen,
  waitFor,
  cleanup,
} from '@testing-library/react'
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
import { useState } from 'react'
import { afterEach, expect, it, vi } from 'vitest'

import { api } from '@/lib/api'

import {
  buildSettingJSON,
  CHANNEL_FORM_DEFAULT_VALUES,
  type ChannelFormValues,
} from '../../lib/channel-form'
import { RequestMatching, type MatchingRule } from '../request-matching'

vi.mock('@/lib/api', () => ({ api: { get: vi.fn(), post: vi.fn() } }))
vi.mock('react-i18next', () => ({
  useTranslation: () => ({ t: (key: string) => key }),
}))
vi.mock('@/components/json-code-editor', () => ({
  JsonCodeEditor: ({
    value,
    onChange,
  }: {
    value: string
    onChange: (s: string) => void
  }) => (
    <textarea
      aria-label='body'
      value={value}
      onChange={(e) => onChange(e.target.value)}
    />
  ),
}))
const fixture: MatchingRule = {
  version: 1,
  enabled: true,
  scope: { mode: 'all' },
  root: {
    op: 'all',
    children: [
      {
        source: 'body',
        field: 'stream',
        type: 'boolean',
        op: 'eq',
        value: false,
      },
    ],
  },
}
function TestForm() {
  const [rule, setRule] = useState(fixture)
  return <RequestMatching models={['opus']} value={rule} onChange={setRule} />
}
afterEach(() => {
  cleanup()
  vi.clearAllMocks()
})
it('keeps explicit false values in channel settings', () => {
  const saved = JSON.parse(
    buildSettingJSON({
      ...CHANNEL_FORM_DEFAULT_VALUES,
      request_matching: fixture,
    } as ChannelFormValues)
  )
  expect(saved.request_matching).toEqual(fixture)
})
it('tests unsaved conditions and clears the result when input changes', async () => {
  vi.mocked(api.post).mockResolvedValue({
    data: {
      success: true,
      data: { applicable: true, matched: true, steps: [], input_tokens: null },
    },
  })
  render(<TestForm />)
  fireEvent.click(screen.getByText(/Request matching/))
  const input = screen.getByLabelText('body')
  const body = '{"model":"opus","stream":false}'
  fireEvent.change(input, { target: { value: body } })
  fireEvent.click(screen.getByText('Test draft'))
  await waitFor(() => expect(screen.getByText('Matched')).toBeTruthy())
  expect(api.post).toHaveBeenCalledWith('/api/channel/request-matching/test', {
    rule: fixture,
    path: '/v1/messages',
    body,
  })
  fireEvent.change(input, { target: { value: '{}' } })
  expect(screen.queryByText('Matched')).toBeNull()
})

it('retains nested conditions when matching is turned off and back on', () => {
  render(<TestForm />)
  fireEvent.click(screen.getByText(/Request matching/))
  fireEvent.click(screen.getByText('Add group'))
  const toggle = screen.getAllByRole('switch')[0]
  fireEvent.click(toggle)
  expect(screen.getByText(/Request matching - Disabled/)).toBeTruthy()
  fireEvent.click(toggle)
  expect(screen.getByText(/Request matching - Enabled/)).toBeTruthy()
  expect(screen.getAllByLabelText('Value')).toHaveLength(2)
})
