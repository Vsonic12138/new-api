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
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import {
  flexRender,
  getCoreRowModel,
  useReactTable,
} from '@tanstack/react-table'
import { act, render, screen, within, waitFor } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { createInstance } from 'i18next'
import { I18nextProvider } from 'react-i18next'
import { afterEach, expect, test } from 'vitest'

import en from '@/i18n/locales/en.json'
import fr from '@/i18n/locales/fr.json'
import ja from '@/i18n/locales/ja.json'
import ru from '@/i18n/locales/ru.json'
import vi from '@/i18n/locales/vi.json'
import zhTW from '@/i18n/locales/zh-TW.json'
import zh from '@/i18n/locales/zh.json'

import { usageLogSchema, type UsageLog } from '../../data/schema'
import { getLogCacheUsage } from '../../lib/cache-usage'
import type { LogOtherData } from '../../types'
import { useCommonLogsColumns } from '../columns/common-logs-columns'
import { CommonLogMobileCard } from '../common-log-mobile-card'
import { DetailsDialog } from '../dialogs/details-dialog'
import { LogCacheUsage } from '../log-cache-usage'
import { UsageLogsProvider } from '../usage-logs-provider'

test.each<{
  name: string
  input: number
  other: LogOtherData
  total: number
  rate: number
}>([
  {
    name: 'OpenAI input already includes cache reads',
    input: 4223,
    other: { cache_tokens: 4096 },
    total: 4223,
    rate: 4096 / 4223,
  },
  {
    name: 'OpenAI cache writes can overlap reads',
    input: 1000,
    other: { cache_tokens: 800, cache_write_tokens: 500 },
    total: 1000,
    rate: 0.8,
  },
  {
    name: 'Anthropic total includes reads and deduplicated writes',
    input: 100,
    other: {
      usage_semantic: 'anthropic',
      cache_tokens: 800,
      cache_creation_tokens: 100,
      cache_creation_tokens_5m: 40,
      cache_creation_tokens_1h: 60,
    },
    total: 1000,
    rate: 0.8,
  },
  {
    name: 'an incomplete TTL split does not replace the write total',
    input: 100,
    other: {
      usage_semantic: 'anthropic',
      cache_tokens: 700,
      cache_write_tokens: 200,
      cache_creation_tokens_5m: 50,
    },
    total: 1000,
    rate: 0.7,
  },
  {
    name: 'explicit total takes precedence over protocol and prompt fields',
    input: 100,
    other: { claude: true, input_tokens_total: 1000, cache_tokens: 800 },
    total: 1000,
    rate: 0.8,
  },
  {
    name: 'usage semantic takes precedence over wire format',
    input: 1000,
    other: { claude: true, usage_semantic: 'openai', cache_tokens: 800 },
    total: 1000,
    rate: 0.8,
  },
])('$name', ({ input, other, total, rate }) => {
  const usage = getLogCacheUsage({ prompt_tokens: input }, other)
  expect(usage.totalInputTokens).toBe(total)
  expect(usage.readRate).toBe(rate)
})

test.each<{ name: string; input?: number; other: LogOtherData | null }>([
  { name: 'missing usage metadata', other: null },
  {
    name: 'legacy zero cannot prove an upstream cache miss',
    other: { cache_tokens: 0 },
  },
  {
    name: 'cache creation does not prove a cache read report',
    other: { cache_tokens: 0, cache_write_tokens: 100 },
  },
  {
    name: 'legacy Claude protocol without usage semantic',
    other: { claude: true, cache_tokens: 500 },
  },
  { name: 'reads exceed total input', other: { cache_tokens: 1001 } },
  { name: 'zero denominator', input: 0, other: { cache_tokens: 500 } },
  { name: 'negative input', input: -1, other: { cache_tokens: 500 } },
  { name: 'non-finite input', input: Infinity, other: { cache_tokens: 500 } },
  { name: 'negative read', other: { cache_tokens: -1 } },
  {
    name: 'negative TTL detail',
    other: {
      cache_tokens: 500,
      cache_creation_tokens_5m: -1,
      cache_creation_tokens_1h: 2,
    },
  },
  {
    name: 'invalid explicit total is not silently replaced',
    other: { cache_tokens: 500, input_tokens_total: -1 },
  },
  {
    name: 'estimated billing usage',
    other: {
      cache_tokens: 500,
      admin_info: { usage_billing_path: 'billing-usage-openai-estimated' },
    },
  },
  {
    name: 'locally counted usage',
    other: { cache_tokens: 500, admin_info: { local_count_tokens: true } },
  },
])('keeps the rate unknown for $name', ({ input = 1000, other }) => {
  expect(getLogCacheUsage({ prompt_tokens: input }, other).readRate).toBeNull()
})

function CacheViews(props: { log: UsageLog }) {
  const table = useReactTable({
    data: [props.log],
    columns: useCommonLogsColumns(false, false),
    getCoreRowModel: getCoreRowModel(),
  })
  const cells = table.getRowModel().rows[0].getAllCells()
  const token = cells.find((cell) => cell.column.id === 'prompt_tokens')
  if (!token) throw new Error('The log must have a token column')
  return (
    <>
      <section aria-label='Desktop tokens'>
        {flexRender(token.column.columnDef.cell, token.getContext())}
      </section>
      <section aria-label='Mobile tokens'>
        <CommonLogMobileCard
          log={props.log}
          cells={new Map([['prompt_tokens', token]])}
        />
      </section>
      <DetailsDialog
        log={props.log}
        isAdmin={false}
        isRoot={false}
        open
        onOpenChange={() => undefined}
      />
    </>
  )
}

const clients: QueryClient[] = []
afterEach(() => {
  for (const client of clients) client.clear()
  clients.length = 0
})

async function renderViews(other: LogOtherData, input = 4154, output = 13) {
  const i18n = createInstance()
  await i18n.init({
    lng: 'en',
    fallbackLng: 'en',
    resources: { en, zhCN: zh, zhTW, fr, ru, ja, vi },
    interpolation: { escapeValue: false },
  })
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false } },
  })
  clients.push(client)
  const updatedAt = Date.now() + 60000
  client.setQueryData(['status'], {}, { updatedAt })
  client.setQueryData(['pricing'], { data: [], vendors: [] }, { updatedAt })
  const log = usageLogSchema.parse({
    id: 1,
    user_id: 1,
    created_at: 1,
    type: 2,
    content: '',
    prompt_tokens: input,
    completion_tokens: output,
    other: JSON.stringify(other),
  })
  render(
    <I18nextProvider i18n={i18n}>
      <QueryClientProvider client={client}>
        <UsageLogsProvider>
          <CacheViews log={log} />
        </UsageLogsProvider>
      </QueryClientProvider>
    </I18nextProvider>
  )
  return i18n
}

test('desktop, mobile and details share the same cache read percentage', async () => {
  await renderViews({ cache_tokens: 3712 })
  expect(
    screen.getAllByRole('button', {
      name: 'Cache read rate: 89.4%',
      hidden: true,
    })
  ).toHaveLength(3)
  expect(
    within(screen.getByLabelText('Desktop tokens')).getByText('Cache ↓ 3,712 ·')
  ).toBeInTheDocument()
  expect(
    within(screen.getByLabelText('Mobile tokens')).getByText('Cache ↓ 3,712 ·')
  ).toBeInTheDocument()
})

test('the shared cache metric explains the denominator on keyboard focus and tap', async () => {
  const user = userEvent.setup()
  render(
    <LogCacheUsage
      usage={getLogCacheUsage({ prompt_tokens: 4154 }, { cache_tokens: 3712 })}
    />
  )
  await user.tab()
  expect(
    screen.getByRole('button', { name: 'Cache read rate: 89.4%' })
  ).toHaveFocus()
  const tooltip = await screen.findByRole('tooltip')
  expect(tooltip).toHaveTextContent('3,712 / 4,154')
  expect(tooltip).toHaveTextContent('This is not the cost savings rate.')
  await user.keyboard('{Escape}')
  await waitFor(() =>
    expect(screen.queryByRole('tooltip')).not.toBeInTheDocument()
  )
  await user.click(
    screen.getByRole('button', { name: 'Cache read rate: 89.4%' })
  )
  expect(await screen.findByRole('tooltip')).toHaveTextContent('3,712 / 4,154')
  expect(
    screen.getByRole('button', { name: 'Cache read rate: 89.4%' })
  ).toHaveAccessibleDescription(
    /Cache read tokens divided by total input tokens/
  )
})

test('cache-only Anthropic requests remain visible across all views', async () => {
  await renderViews(
    { usage_semantic: 'anthropic', cache_tokens: 800, cache_write_tokens: 200 },
    0,
    0
  )
  expect(
    screen.getAllByRole('button', {
      name: 'Cache read rate: 80.0%',
      hidden: true,
    })
  ).toHaveLength(3)
  expect(
    within(screen.getByLabelText('Desktop tokens')).getByText('Cache ↑ 200')
  ).toBeInTheDocument()
  expect(
    within(screen.getByLabelText('Mobile tokens')).getByText('Cache ↑ 200')
  ).toBeInTheDocument()
})

test('a log without readable cache data shows no rate in the compact views', async () => {
  await renderViews({ cache_tokens: 0 })
  // The compact views drop an unknown rate instead of repeating it on every
  // row; the details dialog still explains the missing value.
  expect(
    within(screen.getByLabelText('Desktop tokens')).queryByRole('button', {
      name: /Cache read rate/,
      hidden: true,
    })
  ).not.toBeInTheDocument()
  expect(
    within(screen.getByLabelText('Mobile tokens')).queryByRole('button', {
      name: /Cache read rate/,
      hidden: true,
    })
  ).not.toBeInTheDocument()
  expect(
    screen.getAllByRole('button', {
      name: 'Cache read rate: Unknown',
      hidden: true,
    })
  ).toHaveLength(1)
  expect(screen.queryByText('0.0%')).not.toBeInTheDocument()
})

test('a log with cache writes but no reads keeps only the write metric', async () => {
  await renderViews({ cache_tokens: 0, cache_write_tokens: 200 })
  for (const label of ['Desktop tokens', 'Mobile tokens']) {
    const section = within(screen.getByLabelText(label))
    expect(section.getByText('Cache ↑ 200')).toBeInTheDocument()
    expect(
      section.queryByRole('button', { name: /Cache read rate/, hidden: true })
    ).not.toBeInTheDocument()
  }
  expect(
    screen.getAllByRole('button', {
      name: 'Cache read rate: Unknown',
      hidden: true,
    })
  ).toHaveLength(1)
})

test('cache percentages and labels update with all interface languages and invalid-locale fallback', async () => {
  const i18n = createInstance()
  await i18n.init({
    lng: 'en',
    fallbackLng: 'en',
    resources: { en, zhCN: zh, zhTW, fr, ru, ja, vi },
  })
  render(
    <I18nextProvider i18n={i18n}>
      <LogCacheUsage
        usage={getLogCacheUsage(
          { prompt_tokens: 4154 },
          { cache_tokens: 3712 }
        )}
      />
    </I18nextProvider>
  )
  const cases = [
    ['zhCN', '缓存读取占比', '89.4%'],
    ['zhTW', '快取讀取占比', '89.4%'],
    ['fr', 'Part des tokens lus en cache', '89,4\u00a0%'],
    ['ru', 'Доля токенов из кэша', '89,4\u00a0%'],
    ['ja', 'キャッシュ読み取り率', '89.4%'],
    ['vi', 'Tỷ lệ token đọc từ bộ nhớ đệm', '89,4%'],
    ['en', 'Cache read rate', '89.4%'],
    ['invalid_locale', 'Cache read rate', '89.4%'],
  ]
  for (const [language, label, rate] of cases) {
    await act(async () => {
      await i18n.changeLanguage(language)
    })
    expect(
      screen.getByRole('button', { name: `${label}: ${rate}` }).textContent
    ).toBe(rate)
  }
})
