// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

import { beforeEach, describe, expect, it, vi } from 'vitest'
import { callApp, onSessionLost } from './api'
import { ApiError } from './apiError'

// Десктопная ветка invoke берёт метод из привязок Wails. Подменяем привязки: ADR-0010 разрешает такой доступ
// только из src/platform, а тест лежит рядом.
const bindings: Record<string, (...a: unknown[]) => Promise<unknown>> = {}
vi.mock('../../wailsjs/go/main/App', () => bindings)

// Эти тесты проверяют динамическую маршрутизацию по имени Wails-метода, а не его compile-time контракт.
const call = (method: string) =>
  (callApp as unknown as (fn: string, ...args: unknown[]) => Promise<unknown>)(method)

const envelope = (code: string, message: string) => JSON.stringify({ v: 1, code, message })
const fail = (text: string) => async () => { throw new Error(text) }

const lost = vi.fn()
beforeEach(() => {
  for (const k of Object.keys(bindings)) delete bindings[k]
  lost.mockClear()
  onSessionLost(() => lost())
})

describe('callApp: потеря сессии определяется по коду, не по тексту (ADR-0059)', () => {
  it('ошибка с кодом unauthenticated вызывает обработчик и приходит как ApiError', async () => {
    bindings.ListNodes = fail(envelope('unauthenticated', 'authentication required'))
    const err = await call('ListNodes').catch(e => e)
    expect(lost).toHaveBeenCalledTimes(1)
    if (!(err instanceof ApiError)) {
      throw new Error(`expected ApiError, got ${String(err)}`)
    }
    expect(err.message).toBe('authentication required')
  })

  it('РЕГРЕССИЯ: посторонняя ошибка с подстрокой «authentication required» не выбрасывает из сессии', async () => {
    // Реестры контейнеров и git отвечают именно так; раньше includes() принимал это за потерю сессии.
    const foreign = 'login to registry ghcr.io failed: unauthorized: authentication required'
    bindings.AddHelmRepo = fail(envelope('error', foreign))
    await call('AddHelmRepo').catch(() => {})
    bindings.AddHelmRepo = fail(foreign) // и необёрнутая строка
    await call('AddHelmRepo').catch(() => {})
    expect(lost).not.toHaveBeenCalled()
  })

  it('методы до входа не считают нет-сессии потерей сессии', async () => {
    bindings.CurrentUser = fail(envelope('unauthenticated', 'authentication required'))
    await call('CurrentUser').catch(() => {})
    expect(lost).not.toHaveBeenCalled()
  })

  it('ошибка без конверта пробрасывается как есть', async () => {
    const original = new Error('something else')
    bindings.ListNodes = async () => { throw original }
    expect(await call('ListNodes').catch(e => e)).toBe(original)
  })
})
