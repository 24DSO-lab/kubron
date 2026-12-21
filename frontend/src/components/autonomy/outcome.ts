// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

/** Модель показа исходов сервера: чистая логика без DOM, чтобы состояния проверялись тестами. */
import type { ServerResult } from '../../platform/remoteServer'

export type Tone = 'ok' | 'warn' | 'bad' | 'pending'

const TONES: Record<ServerResult, Tone> = {
  ok: 'ok',
  unknown: 'pending',
  conflict: 'warn',
  rate_limited: 'warn',
  unavailable: 'warn',
  sign_in_required: 'warn',
  unverified: 'warn',
  rejected: 'bad',
  forbidden: 'bad',
  not_found: 'bad',
  invalid: 'bad',
}

export const toneOf = (result: ServerResult): Tone => TONES[result] ?? 'warn'

/** Неизвестный код не считается успехом */
export const messageKey = (result: ServerResult) => `remoteServer.result.${result in TONES ? result : 'unavailable'}`

/** После этих исходов изменять можно только заново прочитав состояние сервера */
export const needsReread = (result: ServerResult) => result !== 'ok' && result !== 'invalid'
