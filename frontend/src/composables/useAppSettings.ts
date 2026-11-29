// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

import { ref, readonly } from 'vue'

/**
 * Личные настройки интерфейса. Хранятся в браузере (localStorage), как тема и язык, и на сервер не отправляются:
 * общий серверный файл настроек позволял любому вошедшему пользователю менять интервал опроса у всех (ADR-0061).
 */
export interface AppSettings {
  /** Интервал автообновления списков, секунды; 0 — выключено */
  autoRefreshInterval: number
}

const STORAGE_KEY = 'kubron.autoRefreshInterval'
export const DEFAULT_REFRESH_INTERVAL = 10 // секунд
export const MAX_REFRESH_INTERVAL = 300 // секунд: совпадает с max поля в настройках

/**
 * Приводит сохранённое или введённое значение к допустимому: целое 0..300. Пусто, не число и отрицательное —
 * значение по умолчанию; выше предела — предел. 0 — осознанное «выключено» и сохраняется.
 */
export function parseRefreshInterval(raw: unknown): number {
  const n = typeof raw === 'string' ? (raw.trim() === '' ? NaN : Number(raw)) : raw
  if (typeof n !== 'number' || !Number.isFinite(n) || n < 0) return DEFAULT_REFRESH_INTERVAL
  return Math.min(Math.trunc(n), MAX_REFRESH_INTERVAL)
}

const settings = ref<AppSettings>({ autoRefreshInterval: DEFAULT_REFRESH_INTERVAL })
const loaded = ref(false)

function readStored(): unknown {
  try {
    return localStorage.getItem(STORAGE_KEY)
  } catch {
    return null // localStorage недоступен (приватный режим, тесты): остаёмся на значении по умолчанию
  }
}

export function useAppSettings() {
  function loadSettings() {
    const stored = readStored()
    settings.value = { autoRefreshInterval: stored === null ? DEFAULT_REFRESH_INTERVAL : parseRefreshInterval(stored) }
    loaded.value = true
  }

  function saveSettings(newSettings: Partial<AppSettings>) {
    const next = { ...settings.value, ...newSettings }
    next.autoRefreshInterval = parseRefreshInterval(next.autoRefreshInterval)
    settings.value = next
    try {
      localStorage.setItem(STORAGE_KEY, String(next.autoRefreshInterval))
    } catch {
      // значение действует до закрытия вкладки
    }
  }

  function getRefreshIntervalMs(): number {
    const sec = settings.value.autoRefreshInterval
    return sec > 0 ? sec * 1000 : 0
  }

  return {
    settings: readonly(settings),
    loaded: readonly(loaded),
    loadSettings,
    saveSettings,
    getRefreshIntervalMs,
  }
}
