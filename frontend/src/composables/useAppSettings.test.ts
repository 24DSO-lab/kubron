// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { DEFAULT_REFRESH_INTERVAL, MAX_REFRESH_INTERVAL, parseRefreshInterval, useAppSettings } from './useAppSettings'
import { callApp } from '../platform/api'

vi.mock('../platform/api', () => ({ callApp: vi.fn() }))

const KEY = 'kubron.autoRefreshInterval'

let store: Map<string, string>
beforeEach(() => {
  store = new Map()
  vi.stubGlobal('localStorage', {
    getItem: (k: string) => store.get(k) ?? null,
    setItem: (k: string, v: string) => { store.set(k, v) },
  })
})
afterEach(() => { vi.unstubAllGlobals() })

describe('parseRefreshInterval', () => {
  it('принимает целые 0..300', () => {
    expect(parseRefreshInterval(1)).toBe(1)
    expect(parseRefreshInterval(30)).toBe(30)
    expect(parseRefreshInterval('45')).toBe(45)
    expect(parseRefreshInterval(MAX_REFRESH_INTERVAL)).toBe(MAX_REFRESH_INTERVAL)
  })

  it('0 — осознанное «выключено», а не значение по умолчанию', () => {
    expect(parseRefreshInterval(0)).toBe(0)
    expect(parseRefreshInterval('0')).toBe(0)
  })

  it('выше предела — предел, дробное усекается', () => {
    expect(parseRefreshInterval(9999)).toBe(MAX_REFRESH_INTERVAL)
    expect(parseRefreshInterval(12.9)).toBe(12)
  })

  it('мусор и отрицательное — значение по умолчанию', () => {
    for (const bad of [-1, NaN, Infinity, '', '  ', 'abc', null, undefined, {}, []]) {
      expect(parseRefreshInterval(bad)).toBe(DEFAULT_REFRESH_INTERVAL)
    }
  })
})

describe('useAppSettings (хранение в браузере)', () => {
  it('без сохранённого значения — интервал по умолчанию', () => {
    const s = useAppSettings()
    s.loadSettings()
    expect(s.settings.value.autoRefreshInterval).toBe(DEFAULT_REFRESH_INTERVAL)
    expect(s.getRefreshIntervalMs()).toBe(DEFAULT_REFRESH_INTERVAL * 1000)
  })

  it('сохранённое значение переживает перезагрузку, 0 остаётся выключенным', () => {
    const s = useAppSettings()
    s.saveSettings({ autoRefreshInterval: 0 })
    expect(store.get(KEY)).toBe('0')
    s.loadSettings() // «перезагрузка»
    expect(s.settings.value.autoRefreshInterval).toBe(0)
    expect(s.getRefreshIntervalMs()).toBe(0)
  })

  it('сохраняет и применяет проверенное значение', () => {
    const s = useAppSettings()
    s.saveSettings({ autoRefreshInterval: 25 })
    expect(store.get(KEY)).toBe('25')
    expect(s.getRefreshIntervalMs()).toBe(25_000)
    s.saveSettings({ autoRefreshInterval: 99999 })
    expect(s.settings.value.autoRefreshInterval).toBe(MAX_REFRESH_INTERVAL)
    expect(store.get(KEY)).toBe(String(MAX_REFRESH_INTERVAL))
  })

  it('испорченное значение в хранилище заменяется значением по умолчанию', () => {
    store.set(KEY, 'not-a-number')
    const s = useAppSettings()
    s.loadSettings()
    expect(s.settings.value.autoRefreshInterval).toBe(DEFAULT_REFRESH_INTERVAL)
  })

  it('недоступное хранилище не ломает работу: значение действует в сессии', () => {
    vi.stubGlobal('localStorage', {
      getItem: () => { throw new Error('denied') },
      setItem: () => { throw new Error('denied') },
    })
    const s = useAppSettings()
    expect(() => s.loadSettings()).not.toThrow()
    expect(s.settings.value.autoRefreshInterval).toBe(DEFAULT_REFRESH_INTERVAL)
    expect(() => s.saveSettings({ autoRefreshInterval: 20 })).not.toThrow()
    expect(s.getRefreshIntervalMs()).toBe(20_000)
  })

  it('запрос на сервер не отправляется: настройки личные', () => {
    // Раньше saveSettings вызывал callApp('SaveAppSettings') и менял общий файл сервера (ADR-0061).
    const s = useAppSettings()
    s.loadSettings()
    s.saveSettings({ autoRefreshInterval: 5 })
    expect(callApp).not.toHaveBeenCalled()
  })
})
