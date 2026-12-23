// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

/**
 * Ошибка вызова бэкенда с машинным кодом (ADR-0059).
 *
 * Решения клиента (потеря сессии, отклонённые учётные данные, токен Argo CD не задан) принимаются по `code`,
 * не по тексту: посторонняя ошибка (реестра контейнеров, git) может содержать ту же фразу, а переформулировка
 * Go-ошибки молча ломала бы клиента. Текст остаётся для показа и перевода (ADR-0014, i18n/backendErrors.ts).
 *
 * Веб: код приходит в ответе сервера ({"error":{"code","message"}}), его кладёт rpc.web.ts.
 * Десктоп: Wails отдаёт ошибку строкой, поэтому Go (apierr.Envelope) кладёт код внутрь строки-конверта
 * `{"v":1,"code":"…","message":"…"}`, а normalizeError разбирает её обратно.
 */

/**
 * Коды, по которым фронтенд принимает решения. Зеркало internal/apierr (Go): соответствие проверяют
 * apierr.test.ts / internal/server/apierr_codes_test.go и apiError.test.ts.
 */
export const ERROR_CODES = {
  unauthenticated: 'unauthenticated',
  credentialRejected: 'credential_rejected',
  challengeExpired: 'challenge_expired',
  grantInvalid: 'grant_invalid',
  answerInvalid: 'answer_invalid',
  authServiceUnavailable: 'auth_service_unavailable',
  argoTokenNotSet: 'argo_token_not_set',
  autonomyUnknownOutcome: 'autonomy_unknown_outcome',
} as const

export type ErrorCode = (typeof ERROR_CODES)[keyof typeof ERROR_CODES]

export class ApiError extends Error {
  constructor(message: string, readonly code: string, readonly status = 0) {
    super(message)
    this.name = 'ApiError'
  }
}

/** Версия конверта десктопа (apierr.envelopeVersion) */
const ENVELOPE_VERSION = 1

function messageOf(e: unknown): string | null {
  if (typeof e === 'string') return e
  if (e instanceof Error) return e.message
  return null
}

/**
 * Приводит ошибку Wails к ApiError, если в ней конверт с кодом. Любую другую ошибку (в том числе уже ApiError,
 * RpcError, обычный Error и строку без конверта) возвращает как есть: поведение «всё остальное» не меняется.
 */
export function normalizeError(e: unknown): unknown {
  if (e instanceof ApiError) return e
  const text = messageOf(e)
  if (text === null || !text.startsWith('{"v":')) return e
  try {
    const o = JSON.parse(text) as { v?: unknown; code?: unknown; message?: unknown }
    if (o.v === ENVELOPE_VERSION && typeof o.code === 'string' && typeof o.message === 'string') {
      return new ApiError(o.message, o.code)
    }
  } catch { /* не конверт: обычный текст, начавшийся с '{"v":' */ }
  return e
}

/** Код ошибки или '' (ошибка без кода: сеть, нет привязки, посторонний текст) */
export const errorCodeOf = (e: unknown): string => (e instanceof ApiError ? e.code : '')

export const hasErrorCode = (e: unknown, code: ErrorCode): boolean => errorCodeOf(e) === code
