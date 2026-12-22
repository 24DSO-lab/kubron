// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

import { describe, expect, it, vi } from 'vitest'
import type { ServerResult } from '../../platform/remoteServer'
import en from '../../i18n/locales/en/remoteServer.json'
import { messageKey, needsReread, toneOf } from './outcome'
import { useServerResource } from './useServerResource'

vi.mock('../../composables/errorText', () => ({ errorText: (e: unknown) => String(e) }))

const RESULTS: ServerResult[] = [
  'ok', 'sign_in_required', 'rejected', 'forbidden', 'not_found', 'invalid',
  'conflict', 'rate_limited', 'unavailable', 'unknown', 'unverified',
]

describe('исходы сервера', () => {
  it('у каждого исхода есть текст; успехом выглядит только ok', () => {
    expect(Object.keys(en.result).sort()).toEqual([...RESULTS].sort())
    expect(RESULTS.filter(r => toneOf(r) === 'ok')).toEqual(['ok'])
    expect(toneOf('unknown')).toBe('pending')
  })

  it('неизвестный код не считается успехом', () => {
    const odd = 'surprise' as ServerResult
    expect(toneOf(odd)).not.toBe('ok')
    expect(messageKey(odd)).toBe('remoteServer.result.unavailable')
    expect(needsReread(odd)).toBe(true)
  })
})

describe('состояние server-owned ресурса', () => {
  const make = (replies: Array<{ result: ServerResult; data?: number }>) =>
    useServerResource<number>(async () => replies.shift()!, () => {})

  it('неудачное перечитывание помечает данные устаревшими и закрывает изменения', async () => {
    const r = make([{ result: 'ok', data: 1 }, { result: 'unavailable' }])
    await r.load()
    expect(r.canMutate.value).toBe(true)
    await r.load()
    expect([r.data.value, r.stale.value, r.canMutate.value]).toEqual([1, true, false])
  })

  it('обычный GET не разрешает Unknown; readback-only callback does', async () => {
    const r = make([{ result: 'ok', data: 1 }, { result: 'ok', data: 2 }])
    await r.load()
    await r.mutate(async () => ({ result: 'unknown', data: 2 }), async () => ({ result: 'ok', data: 2 }))
    expect([r.result.value, r.data.value, r.canMutate.value]).toEqual(['unknown', 2, false])
    await r.load()
    expect([r.result.value, r.stale.value, r.canMutate.value]).toEqual(['unknown', true, false])
    await r.resolvePending()
    expect([r.result.value, r.stale.value, r.canMutate.value]).toEqual(['ok', false, true])
  })

  it('ответ на прежний выбор отбрасывается', async () => {
    let finish!: (v: { result: ServerResult; data: number }) => void
    const r = useServerResource<number>(() => new Promise(resolve => { finish = resolve }), () => {})
    const pending = r.load()
    r.reset()
    finish({ result: 'ok', data: 7 })
    await pending
    expect(r.data.value).toBeUndefined()
  })
})
