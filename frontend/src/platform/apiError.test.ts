// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

import { describe, expect, it } from 'vitest'
import { ApiError, ERROR_CODES, errorCodeOf, hasErrorCode, normalizeError } from './apiError'
import { RpcError } from './rpc.web'

const envelope = (code: string, message: string) => JSON.stringify({ v: 1, code, message })

describe('normalizeError (конверт десктопа)', () => {
  it('Error с конвертом → ApiError с кодом и исходным текстом', () => {
    const e = normalizeError(new Error(envelope('unauthenticated', 'authentication required')))
    expect(e).toBeInstanceOf(ApiError)
    expect((e as ApiError).code).toBe('unauthenticated')
    expect((e as ApiError).message).toBe('authentication required')
  })

  it('строка с конвертом (так Wails отдаёт ошибку) → ApiError', () => {
    const e = normalizeError(envelope('credential_rejected', 'the credentials were rejected'))
    expect(hasErrorCode(e, ERROR_CODES.credentialRejected)).toBe(true)
  })

  it('текст с кавычками, юникодом и переводами строк сохраняется', () => {
    const msg = 'bad "quote"\nline2 <tag> é 中'
    expect((normalizeError(new Error(envelope('error', msg))) as ApiError).message).toBe(msg)
  })

  it('обычные ошибки возвращаются как есть, без кода', () => {
    const plain = new Error('authentication required')
    expect(normalizeError(plain)).toBe(plain)
    expect(errorCodeOf(plain)).toBe('')
    expect(normalizeError('boom')).toBe('boom')
    expect(normalizeError(undefined)).toBeUndefined()
  })

  it('битый или чужой JSON не считается конвертом', () => {
    for (const text of ['{"v":1,"code":', '{"v":2,"code":"x","message":"m"}', '{"v":1,"code":5,"message":"m"}', '{"v":1,"code":"x"}']) {
      const e = new Error(text)
      expect(normalizeError(e)).toBe(e)
    }
  })

  it('уже ApiError и RpcError проходят без изменений', () => {
    const a = new ApiError('m', 'forbidden')
    expect(normalizeError(a)).toBe(a)
    const r = new RpcError('m', 'unauthenticated', 401)
    expect(normalizeError(r)).toBe(r)
    expect(hasErrorCode(r, ERROR_CODES.unauthenticated)).toBe(true)
  })
})

describe('коды зеркалируют Go (internal/apierr)', () => {
  it('набор кодов совпадает с apierr.Codes', () => {
    // Список ниже — копия apierr.Codes; тест Go (internal/server/apierr_codes_test.go) требует, чтобы каждый код
    // имел сентинел, а этот — чтобы TS знал ровно тот же набор. Меняя код, меняйте обе стороны.
    expect(Object.values(ERROR_CODES).sort()).toEqual([
      'answer_invalid',
      'argo_token_not_set',
      'autonomy_unknown_outcome',
      'auth_service_unavailable',
      'challenge_expired',
      'credential_rejected',
      'grant_invalid',
      'unauthenticated',
    ])
  })
})
