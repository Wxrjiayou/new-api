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
import { describe, expect, test } from 'vitest'

import { usageLogsSearchSchema } from '@/routes/_authenticated/usage-logs/$section'

describe('usage log search schema', () => {
  test('keeps the refusal filter sentinel in the type search param', () => {
    expect(usageLogsSearchSchema.parse({ type: ['-1'] })).toEqual({
      type: ['-1'],
    })
  })

  test('drops a type value that is not a log filter', () => {
    expect(usageLogsSearchSchema.parse({ type: ['99'] })).toEqual({ type: [] })
  })
})
