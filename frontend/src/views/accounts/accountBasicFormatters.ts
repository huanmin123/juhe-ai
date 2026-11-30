import { serverDateTimeTimestamp } from '@/shared/formatters'
import type { AccountClientCompatibility, AccountListItem } from '@/types/domain'
import { accountProtocolFamilyText } from './accountEditFormDisplay'

export function accountProtocolFamilyTextForAccount(account: AccountListItem): string {
  return account.protocolFamily ? accountProtocolFamilyText(account.protocolFamily) : ''
}

function hasAuthorizedAccessType(account: AccountListItem): boolean {
  return account.accessType === 'authorized'
}

export function accountDisplayExpiresAt(account: AccountListItem): string | undefined {
  if (hasAuthorizedAccessType(account) && account.authorizationExpiresAt) {
    return account.authorizationExpiresAt
  }
  return account.accountExpiresAt
}

export function isAccountDisplayExpired(account: AccountListItem): boolean {
  const expiresAt = accountDisplayExpiresAt(account)
  if (!expiresAt) return false
  const time = serverDateTimeTimestamp(expiresAt)
  return time !== undefined && time <= Date.now()
}

export function accountDisplayName(account: AccountListItem): string {
  if (!hasAuthorizedAccessType(account)) return account.name
  const cleaned = account.name.replace(/（授权(?: [^）]+)?）$/, '')
  return cleaned || account.name
}

export function accountClientCompatibilityText(value?: AccountClientCompatibility): string {
  if (value === 'codex_responses') return 'Codex Responses'
  return 'OpenAI-compatible'
}

export function asString(value: unknown): string {
  return typeof value === 'string' ? value : ''
}

export function normalizeKeyword(value: unknown): string {
  return String(value ?? '').trim()
}

export function accountLastUsedAt(account: AccountListItem): string | undefined {
  return account.lastUsedAt
}

export function compareAccountLastUsedAt(left: AccountListItem, right: AccountListItem): number {
  return timestampOf(accountLastUsedAt(left)) - timestampOf(accountLastUsedAt(right))
}

export function compareAccountExpiresAt(left: AccountListItem, right: AccountListItem): number {
  return timestampOf(accountDisplayExpiresAt(left)) - timestampOf(accountDisplayExpiresAt(right))
}

export function compareAccountConcurrency(left: AccountListItem, right: AccountListItem): number {
  return left.concurrencyLimit - right.concurrencyLimit || left.currentConcurrency - right.currentConcurrency || left.name.localeCompare(right.name, 'zh-CN')
}

function timestampOf(value?: string): number {
  if (!value) return 0
  return serverDateTimeTimestamp(value) ?? 0
}
