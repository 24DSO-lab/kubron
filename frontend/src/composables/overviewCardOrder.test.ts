// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

import { describe, expect, it } from 'vitest'
import {
  moveOverviewCard,
  normalizeOverviewCardOrders,
  readOverviewCardOrders,
  writeOverviewCardOrders,
} from './overviewCardOrder'

describe('overview card order', () => {
  it('restores missing, unknown and duplicate entries to the supported default order', () => {
    const result = normalizeOverviewCardOrders({
      top: ['storage', 'unknown', 'storage'],
      side: ['warnings'],
    })

    expect(result.top).toEqual(['storage', 'resource-usage', 'top-pods'])
    expect(result.side).toEqual(['warnings', 'problem-pods'])
    expect(result.bottom).toEqual(['recent-changes', 'capacity', 'blockers', 'expiring-certs', 'helm'])
  })

  it('moves a card to the target position without mutating the source', () => {
    const source = ['a', 'b', 'c']
    expect(moveOverviewCard(source, 'a', 'c')).toEqual(['b', 'c', 'a'])
    expect(source).toEqual(['a', 'b', 'c'])
  })

  it('ignores cards that do not belong to the group', () => {
    expect(moveOverviewCard(['a', 'b'], 'missing', 'b')).toEqual(['a', 'b'])
  })

  it('persists and restores a validated layout', () => {
    let saved = ''
    const storage = {
      getItem: () => saved,
      setItem: (_key: string, value: string) => { saved = value },
    }
    const orders = normalizeOverviewCardOrders({ top: ['storage', 'top-pods'] })
    writeOverviewCardOrders(orders, storage)
    expect(readOverviewCardOrders(storage).top).toEqual(['storage', 'top-pods', 'resource-usage'])
  })

  it('handles a browser storage getter that throws', () => {
    const descriptor = Object.getOwnPropertyDescriptor(globalThis, 'localStorage')
    try {
      Object.defineProperty(globalThis, 'localStorage', {
        configurable: true,
        get: () => { throw new Error('storage blocked') },
      })
      expect(readOverviewCardOrders().top).toEqual(['resource-usage', 'top-pods', 'storage'])
      expect(() => writeOverviewCardOrders(normalizeOverviewCardOrders(null))).not.toThrow()
    } finally {
      if (descriptor) Object.defineProperty(globalThis, 'localStorage', descriptor)
      else Reflect.deleteProperty(globalThis, 'localStorage')
    }
  })

  it('handles unavailable or malformed browser storage safely', () => {
    const broken = { getItem: () => '{not json', setItem: () => { throw new Error('blocked') } }
    const orders = readOverviewCardOrders(broken)
    expect(orders.top).toEqual(['resource-usage', 'top-pods', 'storage'])
    expect(() => writeOverviewCardOrders(orders, broken)).not.toThrow()
  })
})
