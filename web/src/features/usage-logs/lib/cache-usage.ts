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
import type { UsageLog } from '../data/schema'
import type { LogOtherData } from '../types'

export type LogCacheUsage = {
  readTokens: number
  writeTokens: number
  totalInputTokens: number | null
  readRate: number | null
}

/** Interpret recorded usage only; cache writes and prices never count as hits. */
export function getLogCacheUsage(
  log: Pick<UsageLog, 'prompt_tokens'>,
  other: LogOtherData | null
): LogCacheUsage {
  const readTokens = other?.cache_tokens ?? 0
  const writeCounts = [
    other?.cache_write_tokens ?? 0,
    other?.cache_creation_tokens ?? 0,
    other?.cache_creation_tokens_5m ?? 0,
    other?.cache_creation_tokens_1h ?? 0,
    other?.cache_creation_tokens_12h ?? 0,
  ]
  const validRead = Number.isSafeInteger(readTokens) && readTokens >= 0
  const splitWrite =
    (other?.cache_creation_tokens_5m ?? 0) +
    (other?.cache_creation_tokens_1h ?? 0)
  const validWrite = [...writeCounts, splitWrite].every(
    (count) => Number.isSafeInteger(count) && count >= 0
  )
  const writeTokens = validWrite ? Math.max(...writeCounts, splitWrite) : 0
  const result: LogCacheUsage = {
    readTokens: validRead ? readTokens : 0,
    writeTokens,
    totalInputTokens: null,
    readRate: null,
  }
  const path = other?.admin_info?.usage_billing_path
  if (
    !validRead ||
    !validWrite ||
    other?.admin_info?.local_count_tokens ||
    path === 'local' ||
    path?.endsWith('-estimated')
  ) {
    return result
  }

  let totalInputTokens = other?.input_tokens_total
  if (totalInputTokens === undefined) {
    // `claude` describes the final wire protocol, not necessarily the usage
    // semantic after conversion. Older ambiguous logs must stay unknown.
    if (other?.claude && !other.usage_semantic) return result
    totalInputTokens = log.prompt_tokens
    if (other?.usage_semantic === 'anthropic') {
      totalInputTokens += readTokens + writeTokens
    }
  }
  if (
    !Number.isSafeInteger(totalInputTokens) ||
    totalInputTokens <= 0 ||
    readTokens > totalInputTokens
  ) {
    return result
  }
  result.totalInputTokens = totalInputTokens
  // Existing logs write cache_tokens=0 even when upstream omitted the field.
  // Without presence metadata, zero cannot establish a measured cache miss.
  if (readTokens > 0) result.readRate = readTokens / totalInputTokens
  return result
}
