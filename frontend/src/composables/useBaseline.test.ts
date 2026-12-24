// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

import { beforeEach, describe, expect, it, vi } from 'vitest'

vi.mock('../resources/wails', () => ({ callApp: vi.fn() }))

import { callApp } from '../resources/wails'
import { emptySpec, parseList, previewEmpty, priorityRank, refLabel, sortItems, specReady, statusTone, useBaseline } from './useBaseline'
import type { BaselineItem } from '../types/baseline'

const call = vi.mocked(callApp) as unknown as ReturnType<typeof vi.fn>

const baseline = (id: string, active = 'v1') => ({
  id, name: id, namespaces: ['prod'], selector: '', kinds: [], refs: [], activeVersionId: active, createdBy: 'a', createdAt: '2026-11-12T10:00:00Z',
})

const version = (id: string) => ({
  id, baselineId: 'b1', seq: 1, rulesVersion: 1, source: 'manual', author: 'a', comment: '', createdAt: '2026-11-12T10:00:00Z', objectCount: 1,
})

const exception = (id: string) => ({
  id, scope: 'resource' as const, ref: { version: 'v1', kind: 'ConfigMap', namespace: 'p', name: 'x' }, path: '', comment: '', createdBy: 'a', createdAt: '2026-11-12T10:00:00Z',
})

const checkResult = (id: string) => ({
  id, baselineId: 'b1', versionId: 'v1', rulesVersion: 1, versionRulesVersion: 1, checkedAt: '2026-11-12T10:00:00Z', initiator: 'a',
  summary: { total: 0, matched: 0, changed: 0, missing: 0, unchecked: 0, checked: 0, suppressedChanges: 0 },
  items: [], exceptions: {},
})

/** Страница ответа бэкенда: поля Items/Next (internal/baseline/backend.go, VersionPage/ResultPage) */
const page = <T>(items: T[] = [], next = '') => ({ Items: items, Next: next })

beforeEach(() => call.mockReset())

describe('чистые функции', () => {
  it('parseList: запятые, пробелы, повторы', () => {
    expect(parseList('prod, stage  prod\nqa,')).toEqual(['prod', 'stage', 'qa'])
    expect(parseList('  ')).toEqual([])
  })

  it('specReady: нужны пространства имён или ресурсы', () => {
    expect(specReady(emptySpec())).toBe(false)
    expect(specReady({ ...emptySpec(), namespaces: ['a'] })).toBe(true)
    expect(specReady({ ...emptySpec(), refs: [{ version: 'v1', kind: 'ConfigMap', name: 'x' }] })).toBe(true)
  })

  it('«не проверено» не выглядит как «соответствует»', () => {
    expect(statusTone('match')).toBe('ok')
    expect(statusTone('unchecked')).not.toBe('ok')
    expect(statusTone('missing')).toBe('bad')
  })

  it('sortItems: изменённые и важные выше, соответствующие внизу', () => {
    const mk = (name: string, status: BaselineItem['status'], priority?: BaselineItem['priority']): BaselineItem =>
      ({ ref: { version: 'v1', kind: 'Deployment', namespace: 'p', name }, status, priority })
    const out = sortItems([mk('a', 'match'), mk('b', 'unchecked'), mk('c', 'changed', 'low'), mk('d', 'changed', 'high'), mk('e', 'missing')])
    expect(out.map(i => i.ref.name)).toEqual(['d', 'c', 'e', 'b', 'a'])
  })

  it('refLabel и priorityRank', () => {
    expect(refLabel({ version: 'v1', kind: 'Service', namespace: 'p', name: 's' })).toBe('Service p/s')
    expect(refLabel({ version: 'v1', kind: 'Node', name: 'n1' })).toBe('Node n1')
    expect(priorityRank('high')).toBeGreaterThan(priorityRank('low'))
    expect(priorityRank(undefined)).toBe(0)
  })

  it('previewEmpty: пустой предпросмотр не даёт создать версию', () => {
    expect(previewEmpty(null)).toBe(true)
    expect(previewEmpty({ token: 't', expiresAt: '', objects: 0, hashed: 0, hasPrevious: false, rulesChanged: false, unchanged: 0 })).toBe(true)
    expect(previewEmpty({ token: 't', expiresAt: '', objects: 2, hashed: 0, hasPrevious: false, rulesChanged: false, unchanged: 0 })).toBe(false)
  })
})

describe('useBaseline', () => {
  it('loadList выбирает первый baseline и сбрасывает пропавший', async () => {
    call.mockResolvedValueOnce([baseline('b1'), baseline('b2')])
    const s = useBaseline()
    await s.loadList()
    expect(s.selectedId.value).toBe('b1')
    s.selectedId.value = 'gone'
    call.mockResolvedValueOnce([baseline('b2')])
    await s.loadList()
    expect(s.selectedId.value).toBe('b2')
  })

  it('ошибка бэкенда показывается, состояние не ломается', async () => {
    call.mockRejectedValueOnce('boom')
    const s = useBaseline()
    await s.loadList()
    expect(s.error.value).toBeTruthy()
    expect(s.baselines.value).toEqual([])
  })

  it('create передаёт подтверждение и токен; без ответа — false', async () => {
    const s = useBaseline()
    call.mockRejectedValueOnce('confirmation is required')
    expect(await s.create('n', emptySpec(), 'c', 'tok', false)).toBe(false)
    expect(call).toHaveBeenCalledWith('BaselineCreate', { name: 'n', spec: emptySpec(), comment: 'c', token: 'tok', confirmed: false })
  })

  it('check: результат остаётся после обновления истории', async () => {
    const s = useBaseline()
    s.selectedId.value = 'b1'
    const res = { ...checkResult('r1'), summary: { total: 1, matched: 0, changed: 0, missing: 0, unchecked: 1, checked: 0, suppressedChanges: 0 } }
    call.mockImplementation(async (fn: string) => {
      if (fn === 'DriftCheck') return res
      if (fn === 'BaselineVersions' || fn === 'DriftResults') return page()
      return []
    })
    expect(await s.check()).toBe(true)
    expect(s.result.value).toEqual(res)
    expect(s.checking.value).toBe(false)
  })

  it('removeException убирает исключение из списка после успеха', async () => {
    const s = useBaseline()
    s.selectedId.value = 'b1'
    s.exceptions.value = [exception('e1'), exception('e2')]
    call.mockResolvedValueOnce(undefined)
    expect(await s.removeException('e1')).toBe(true)
    expect(s.exceptions.value.map(e => e.id)).toEqual(['e2'])
  })

  it('смена выбора во время загрузки не затирает новый baseline', async () => {
    const s = useBaseline()
    let release!: (v: unknown) => void
    call.mockImplementation((fn: string) =>
      fn === 'BaselineVersions' ? new Promise(r => { release = r }) : Promise.resolve(fn === 'DriftResults' ? page() : []))
    const p = s.loadDetails('b1')
    s.selectedId.value = 'b2'
    release(page([version('old')]))
    await p
    expect(s.versions.value).toEqual([])
  })

  describe('смена кластера и устаревшие ответы', () => {
    function deferred<T>() {
      let resolve!: (v: T) => void
      const promise = new Promise<T>((res) => { resolve = res })
      return { promise, resolve }
    }

    it('reset очищает всё состояние кластера', async () => {
      call.mockResolvedValueOnce([baseline('b1')])
      const s = useBaseline()
      await s.loadList()
      s.versions.value = [version('v1')]
      s.result.value = checkResult('r1')
      s.error.value = 'old'
      s.reset()
      expect(s.baselines.value).toEqual([])
      expect(s.selectedId.value).toBe('')
      expect(s.versions.value).toEqual([])
      expect(s.result.value).toBeNull()
      expect(s.error.value).toBe('')
    })

    it('ответ списка прежнего кластера после reset не возвращает его baseline', async () => {
      const d = deferred<unknown>()
      call.mockReturnValueOnce(d.promise as never)
      const s = useBaseline()
      const p = s.loadList()
      s.reset()
      d.resolve([baseline('old-cluster')] as unknown as never)
      await p
      expect(s.baselines.value).toEqual([])
      expect(s.selectedId.value).toBe('')
      expect(s.loading.value).toBe(false)
    })

    it('ошибка устаревшего запроса не показывается', async () => {
      const s = useBaseline()
      let fail!: (e: unknown) => void
      call.mockReturnValueOnce(new Promise((_, rej) => { fail = rej }) as never)
      const p = s.loadList()
      s.reset()
      fail('boom')
      await p
      expect(s.error.value).toBe('')
    })

    it('«ещё версий» для прежнего выбора не дописывается в новый', async () => {
      const s = useBaseline()
      s.selectedId.value = 'b1'
      s.versionsNext.value = 'c1'
      const d = deferred<unknown>()
      call.mockReturnValueOnce(d.promise as never)
      const p = s.moreVersions()
      s.selectedId.value = 'b2'
      s.versions.value = []
      d.resolve(page([version('from-b1')]))
      await p
      expect(s.versions.value).toEqual([])
    })

    it('проверка, завершившаяся после reset, не выставляет результат', async () => {
      const s = useBaseline()
      s.selectedId.value = 'b1'
      const d = deferred<unknown>()
      call.mockReturnValueOnce(d.promise as never)
      const p = s.check()
      s.reset()
      d.resolve(checkResult('r1') as unknown as never)
      expect(await p).toBe(false)
      expect(s.result.value).toBeNull()
      expect(s.checking.value).toBe(false)
    })
  })
})
