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
import { useTranslation } from 'react-i18next'

export function RequestMatchResult({
  result,
  reason,
}: {
  result: string
  reason?: string
}) {
  const { t } = useTranslation()
  const labels: Record<string, string> = {
    matched: t('Matched'),
    excluded: t('Excluded'),
    invalid_config: t('Invalid request matching rule'),
    skipped: t('Skipped'),
    bound_channel: t('Bound channel'),
    field_missing: t('Field missing'),
    field_present: t('Field present'),
    type_mismatch: t('Unexpected value type'),
    comparison_failed: t('Condition not met'),
    unavailable: t('Input unavailable'),
    short_circuit: t('Group result already known'),
  }
  return (
    <>
      {labels[result] ?? result}
      {reason && (
        <span className='text-muted-foreground'>
          {' '}
          · {labels[reason] ?? reason}
        </span>
      )}
    </>
  )
}
