// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

export const OVERVIEW_CARD_GROUPS = {
  top: ['resource-usage', 'top-pods', 'storage'],
  main: ['workloads', 'side'],
  side: ['problem-pods', 'warnings'],
  bottom: ['recent-changes', 'capacity', 'blockers', 'expiring-certs', 'helm'],
} as const

export type OverviewCardGroup = keyof typeof OVERVIEW_CARD_GROUPS
export type OverviewCardOrders = { [K in OverviewCardGroup]: string[] }

const STORAGE_KEY = 'kubron.overview.card-order.v1'

export function normalizeOverviewCardOrders(value: unknown): OverviewCardOrders {
  const source = value && typeof value === 'object' ? value as Record<string, unknown> : {}
  const result = {} as OverviewCardOrders

  for (const group of Object.keys(OVERVIEW_CARD_GROUPS) as OverviewCardGroup[]) {
    const defaults = [...OVERVIEW_CARD_GROUPS[group]]
    const saved = Array.isArray(source[group]) ? source[group] : []
    const valid = saved.filter((id): id is string => typeof id === 'string' && defaults.includes(id as never))
    result[group] = [...new Set(valid), ...defaults.filter(id => !valid.includes(id))]
  }

  return result
}

export function moveOverviewCard(order: readonly string[], from: string, to: string): string[] {
  const fromIndex = order.indexOf(from)
  const toIndex = order.indexOf(to)
  if (fromIndex < 0 || toIndex < 0 || fromIndex === toIndex) return [...order]

  const next = [...order]
  next.splice(fromIndex, 1)
  next.splice(toIndex, 0, from)
  return next
}

export function readOverviewCardOrders(storage?: Pick<Storage, 'getItem'>): OverviewCardOrders {
  try {
    // Resolve browser storage inside the guarded block: its getter can throw in
    // privacy-restricted contexts, and SSR has no localStorage global.
    const target = storage ?? globalThis.localStorage
    const raw = target.getItem(STORAGE_KEY)
    return normalizeOverviewCardOrders(raw ? JSON.parse(raw) : null)
  } catch {
    return normalizeOverviewCardOrders(null)
  }
}

export function writeOverviewCardOrders(
  orders: OverviewCardOrders,
  storage?: Pick<Storage, 'setItem'>,
): void {
  try {
    const target = storage ?? globalThis.localStorage
    target.setItem(STORAGE_KEY, JSON.stringify(normalizeOverviewCardOrders(orders)))
  } catch {
    // Layout preferences are best-effort; storage restrictions must not break Overview.
  }
}
