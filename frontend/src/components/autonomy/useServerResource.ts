// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

import { computed, onBeforeUnmount, ref, shallowRef } from 'vue'
import { errorText } from '../../composables/errorText'
import type { ServerResult } from '../../platform/remoteServer'
import { needsReread } from './outcome'

/**
 * Состояние одного server-owned ресурса. Кэш не авторитетен: неудачное перечитывание помечает
 * показанное устаревшим и закрывает изменения; возврат фокуса в окно перечитывает.
 */
export function useServerResource<T>(read: () => Promise<{ result: ServerResult; data?: T }>, changed: () => void) {
  const data = shallowRef<T>()
  const result = ref<ServerResult>()
  const error = ref('')
  const busy = ref(false)
  const stale = ref(false)
  const loadedAt = ref(0)
  const pendingUnknown = ref(false)
  let generation = 0
  let pendingResolve: (() => Promise<{ result: ServerResult; data?: T }>) | undefined

  /** Ответ на прежний выбор не должен показываться как относящийся к новому */
  function reset() {
    generation++
    data.value = undefined
    result.value = undefined
    error.value = ''
    busy.value = false
    stale.value = false
    pendingUnknown.value = false
    pendingResolve = undefined
  }

  async function run(task: () => Promise<() => void>) {
    const mine = ++generation
    busy.value = true
    error.value = ''
    try {
      const apply = await task()
      if (mine === generation) apply()
    } catch (e) {
      if (mine !== generation) return
      error.value = errorText(e)
      stale.value = data.value !== undefined
    } finally {
      if (mine === generation) {
        busy.value = false
        changed()
      }
    }
  }

  const load = () => run(async () => {
    const reply = await read()
    return () => {
      // A plain resource GET cannot prove the outcome of a specific mutation. Keep the
      // command Unknown until the Go bridge resolves its original idempotency key.
      result.value = pendingUnknown.value ? 'unknown' : reply.result
      if (reply.result === 'ok') {
        data.value = reply.data
        stale.value = pendingUnknown.value
        loadedAt.value = Date.now()
      } else {
        stale.value = pendingUnknown.value || data.value !== undefined
      }
    }
  })

  /** Изменение никогда не повторяется; после Unknown сохраняется только прочитанное с сервера */
  const mutate = (send: () => Promise<{ result: ServerResult; data?: T }>, resolve?: () => Promise<{ result: ServerResult; data?: T }>) => run(async () => {
    let reply: { result: ServerResult; data?: T }
    try {
      reply = await send()
    } catch (e) {
      pendingUnknown.value = true
      pendingResolve = resolve
      result.value = 'unknown'
      stale.value = true
      throw e
    }
    return () => {
      pendingUnknown.value = reply.result === 'unknown'
      pendingResolve = pendingUnknown.value ? resolve : undefined
      result.value = reply.result
      if (reply.data !== undefined) {
        data.value = reply.data
        loadedAt.value = Date.now()
      }
      stale.value = needsReread(reply.result)
    }
  })

  // Re-running this callback asks the native bridge to perform same-key readback. The
  // bridge recognizes the pending command and does not send another mutation.
  const resolvePending = () => pendingResolve && !busy.value ? mutate(pendingResolve, pendingResolve) : Promise.resolve()

  const canMutate = computed(() => data.value !== undefined && !stale.value && !busy.value)

  const refocus = () => { if (data.value !== undefined && !busy.value) void load() }
  if (typeof window !== 'undefined') {
    window.addEventListener('focus', refocus)
    onBeforeUnmount(() => window.removeEventListener('focus', refocus))
  }

  return { data, result, error, busy, stale, loadedAt, canMutate, load, mutate, resolvePending, reset }
}
