// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

/**
 * Единственное место, где мы обращаемся к бэкенду по имени метода (ADR-0010).
 * Транспорт выбирается при сборке (VITE_TARGET): десктоп — Go-биндинги Wails,
 * веб — POST /api/rpc/{method} (rpc.web.ts).
 *
 * Имя метода и аргументы проверяются по wailsjs/go/main/App.d.ts: опечатка в имени
 * или неверное число/тип аргументов ловится в `vue-tsc`, а не в рантайме.
 * Динамический импорт и проверка наличия функции оставлены на случай устаревших биндингов.
 */
import { ERROR_CODES, hasErrorCode, normalizeError } from './apiError'

type AppApi = typeof import('../../wailsjs/go/main/App')

/** Имена методов Go-приложения, доступные из фронтенда.
 * Биндинг каждой функции принимает один аргумент — массив параметров.
 * Оставляем требование «функция → Promise», не сужаем тип результата,
 * чтобы не выпали методы с Promise<any>/Promise<void> из фильтра. */
export type AppMethod = {
  [K in keyof AppApi]: AppApi[K] extends (...args: any[]) => Promise<unknown> ? K : never
}[keyof AppApi]

/** Методы, для которых «нет сессии» — штатный ответ (до входа), а не признак истёкшей сессии */
const PRE_LOGIN_METHODS = new Set<string>(['AuthStatus', 'SetupAdmin', 'Login', 'LoginSSO', 'CancelSSOLogin', 'Logout', 'CurrentUser'])

let sessionLostHandler: (() => void) | null = null

/** Обработчик потери сессии на стороне бэкенда (автовыход по бездействию и т.п.) */
export function onSessionLost(handler: () => void) {
  sessionLostHandler = handler
}

/**
 * Токен первичной настройки для следующего SetupAdmin (только веб; сервисный режим). В десктопе токена нет.
 * Передаётся заголовком X-Kubron-Setup-Token, поэтому сигнатура SetupAdmin и привязки Wails не меняются.
 */
export async function setSetupToken(token: string): Promise<void> {
  if (import.meta.env.VITE_TARGET !== 'web') return
  const { setSetupToken: set } = await import('./rpc.web')
  set(token)
}

export async function callApp<K extends AppMethod>(
  fn: K,
  ...args: unknown[]
): Promise<Awaited<ReturnType<AppApi[K]>>> {
  try {
    // Сгенерированные биндинги Wails принимают один аргумент — массив параметров
    // (так же, как веб-транспорт шлёт JSON-массив в теле POST /api/rpc/{method}).
    // Упаковываем отдельные аргументы в массив, чтобы не править сотни вызовов.
    return await invoke(String(fn), args) as Awaited<ReturnType<AppApi[K]>>
  } catch (e) {
    // Решения — по коду ошибки, не по тексту (ADR-0059). Десктоп: код приходит в конверте, разбираем его здесь.
    const err = normalizeError(e)
    if (hasErrorCode(err, ERROR_CODES.unauthenticated) && !PRE_LOGIN_METHODS.has(String(fn))) sessionLostHandler?.()
    throw err
  }
}

async function invoke(fn: string, args: unknown[]): Promise<unknown> {
  // VITE_TARGET подставляется при сборке: ветка другой оболочки вырезается из бандла
  if (import.meta.env.VITE_TARGET === 'web') {
    const { rpc } = await import('./rpc.web')
    return rpc(fn, args)
  }
  const app: Record<string, unknown> = await import('../../wailsjs/go/main/App')
  if (typeof app[fn] !== 'function') {
    throw new Error(`${fn} is not available in the Go bindings`)
  }
  // Биндинг ожидает один аргумент — массив параметров
  return (app[fn] as (args: unknown[]) => Promise<unknown>)(args)
}
