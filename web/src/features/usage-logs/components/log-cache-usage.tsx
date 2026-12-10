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
import { useId, useState } from 'react'
import { useTranslation } from 'react-i18next'

import { Button } from '@/components/ui/button'
import {
  Tooltip,
  TooltipContent,
  TooltipProvider,
  TooltipTrigger,
} from '@/components/ui/tooltip'
import { toIntlLocale } from '@/i18n/languages'
import { formatNumber } from '@/lib/format'

import type { LogCacheUsage as CacheUsage } from '../lib/cache-usage'

export function CacheReadRate(props: { usage: CacheUsage }) {
  const { t, i18n } = useTranslation()
  const descriptionId = useId()
  const [open, setOpen] = useState(false)
  const locale = toIntlLocale(i18n.resolvedLanguage || i18n.language)
  const rate = props.usage.readRate
  // The shared percent formatter uses two decimals; this compact metric needs
  // a fixed single decimal and must follow the active interface language.
  const text =
    rate === null
      ? t('Unknown')
      : Intl.NumberFormat(locale, {
          style: 'percent',
          minimumFractionDigits: 1,
          maximumFractionDigits: 1,
        }).format(rate)

  return (
    <TooltipProvider>
      <Tooltip open={open} onOpenChange={setOpen}>
        <TooltipTrigger
          closeOnClick={false}
          render={
            <Button
              variant='ghost'
              className='h-auto min-h-0 px-0 py-0 text-[length:inherit] font-medium tabular-nums'
              aria-label={`${t('Cache read rate')}: ${text}`}
              aria-describedby={descriptionId}
              onClick={(event) => {
                event.stopPropagation()
                setOpen(true)
              }}
            />
          }
        >
          {text}
        </TooltipTrigger>
        <TooltipContent id={descriptionId} role='tooltip'>
          <div className='space-y-1'>
            <p>
              {t(
                'Cache read tokens divided by total input tokens for this request. This is not the cost savings rate.'
              )}
            </p>
            {rate === null ? (
              <p>
                {t('This log does not contain reliable cache read rate data.')}
              </p>
            ) : (
              <p className='tabular-nums'>
                {formatNumber(props.usage.readTokens, locale)} /{' '}
                {formatNumber(props.usage.totalInputTokens, locale)}
              </p>
            )}
          </div>
        </TooltipContent>
      </Tooltip>
    </TooltipProvider>
  )
}

/** Shared by the desktop token column and mobile log summary. */
export function LogCacheUsage(props: { usage: CacheUsage }) {
  const { t, i18n } = useTranslation()
  const locale = toIntlLocale(i18n.resolvedLanguage || i18n.language)
  const hasRead = props.usage.readTokens > 0
  const hasWrite = props.usage.writeTokens > 0
  // A log without cache tokens has nothing to show. Repeating "unknown" on
  // every row of the compact views would only add noise; the details dialog
  // still explains a missing rate where the reader looks for it.
  if (!hasRead && !hasWrite) return null
  return (
    <span className='inline-flex max-w-full flex-wrap items-center gap-x-2 gap-y-1'>
      {hasRead && (
        <span className='inline-flex flex-wrap items-center gap-x-1'>
          <span>
            {t('Cache')} ↓ {formatNumber(props.usage.readTokens, locale)}
            {props.usage.readRate !== null && ' ·'}
          </span>
          {props.usage.readRate !== null && (
            <CacheReadRate usage={props.usage} />
          )}
        </span>
      )}
      {hasWrite && (
        <span>
          {t('Cache')} ↑ {formatNumber(props.usage.writeTokens, locale)}
        </span>
      )}
    </span>
  )
}
