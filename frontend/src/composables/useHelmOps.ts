// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

import { ref } from 'vue'
import { t, te } from '../i18n'
import { onEvent } from '../platform/events'
import { callApp } from '../resources/wails'
import { errorText } from './errorText'
import { emptyHelmProgressSummary, mergeHelmProgressSummary } from './helmProgress'
import type { HelmProgressSummary } from './helmProgress'
export { emptyHelmProgressSummary, mergeHelmProgressSummary, summarizeHelmProgress } from './helmProgress'
export type { HelmProgressDiagnostic, HelmProgressResource, HelmProgressSummary } from './helmProgress'

/** Событие бэкенда с прогрессом Helm-операции (internal/k8s/helm_progress.go) */
const HELM_PROGRESS = 'helm:progress'

const MAX_LINES = 1000
const AUTO_DISMISS_MS = 6000

export type HelmOpKind = 'install' | 'upgrade' | 'rollback' | 'uninstall'

export interface HelmOp {
  opId: string
  op: HelmOpKind
  namespace: string
  release: string
  phase: string
  lines: string[]
  progressSummary: HelmProgressSummary
  startedAt: number
  /** Время с момента запуска по данным бэкенда (мс); интерфейс считает своё из startedAt */
  elapsedMs: number
  cancelable: boolean
  done: boolean
  error: string
}

/** Растёт при каждом завершении операции: страница журнала перечитывает историю */
export const helmJournalTick = ref(0)

/** Виды операций Helm в порядке показа в фильтрах */
export const HELM_OPS = ['install', 'upgrade', 'rollback', 'uninstall'] as const

/** Collapse repeated Helm readiness messages while preserving the original error in the details view. */
export function compactHelmError(value: string): string {
  if (!value) return ''
  const pattern = /waiting for resource namespace=\S+ name=\S+ kind=\S+ expectedStatus=\S+ actualStatus=\S+/g
  const matches = value.match(pattern) ?? []
  const prefix = value.replace(pattern, '').replace(/\s+/g, ' ').trim()
  const unique = [...new Set(matches)]
  const repeated = unique.map(line => {
    const count = matches.filter(item => item === line).length
    return count > 1 ? line + ' (×' + count + ')' : line
  })
  return [prefix, ...repeated].filter(Boolean).join('\n')
}

/** Подпись операции на языке интерфейса. Считается при вызове (в рендере), а не при загрузке модуля */
export function helmOpLabel(op: string): string {
  const key = `helm.ops_panel.${op}`
  return te(key) ? t(key) : op
}

/** Resolve backend phase identifiers into localized UI labels. */
export function helmPhaseLabel(phase: string): string {
  if (phase === 'Loading chart…') return t('helm.ops_panel.loadingChart')
  if (phase === 'Installing and waiting for readiness…') return t('helm.ops_panel.installingWait')
  if (phase === 'Applying changes and waiting for readiness…') return t('helm.ops_panel.applyingWait')
  if (phase === 'Uninstalling release…') return t('helm.ops_panel.uninstalling')
  if (phase === 'Canceling…') return t('helm.ops_panel.canceling')
  const rollback = phase.match(/^Rolling back to revision (\d+)…$/)
  if (rollback) return t('helm.ops_panel.rollbackToRevision', { revision: rollback[1] })
  return phase
}

/** Активные и недавно завершённые операции (завершённые без ошибки скрываются сами) */
export const helmOps = ref<HelmOp[]>([])

let off: (() => void) | null = null

/** Идентификатор для бэкенда: [A-Za-z0-9-], 8–64 символа */
export function newOpId(): string {
  const c: Crypto | undefined = globalThis.crypto
  if (c?.randomUUID) return c.randomUUID()
  return `op-${Date.now().toString(36)}-${Math.random().toString(36).slice(2, 10)}`
}

function isHelmOpKind(v: string | undefined): v is HelmOpKind {
  return v === 'install' || v === 'upgrade' || v === 'rollback' || v === 'uninstall'
}

function find(opId: string): HelmOp | undefined {
  return helmOps.value.find(o => o.opId === opId)
}

function scheduleDismiss(opId: string) {
  setTimeout(() => {
    const o = find(opId)
    if (o && o.done && !o.error) dismissHelmOp(opId)
  }, AUTO_DISMISS_MS)
}

function onProgress(p: { opId?: string; op?: string; namespace?: string; release?: string; phase?: string; lines?: string[]; elapsedMs?: number; cancelable?: boolean; done?: boolean; error?: string }) {
  if (!p?.opId) return
  let o = find(p.opId)
  if (!o) {
    // операция запущена не из этого окна (или событие обогнало регистрацию)
    o = {
      opId: p.opId, op: isHelmOpKind(p.op) ? p.op : 'install', namespace: p.namespace ?? '', release: p.release ?? '',
      phase: '', lines: [], progressSummary: emptyHelmProgressSummary(),
      startedAt: Date.now() - (p.elapsedMs || 0), elapsedMs: 0, cancelable: !!p.cancelable, done: false, error: '',
    }
    helmOps.value.push(o)
  }
  if (p.phase) o.phase = p.phase
  if (Array.isArray(p.lines) && p.lines.length) {
    o.progressSummary = mergeHelmProgressSummary(o.progressSummary, p.lines)
    o.lines.push(...p.lines)
    if (o.lines.length > MAX_LINES) o.lines.splice(0, o.lines.length - MAX_LINES)
  }
  o.elapsedMs = p.elapsedMs ?? o.elapsedMs
  o.cancelable = !!p.cancelable
  if (p.done && !o.done) {
    o.done = true
    o.error = p.error || ''
    if (!o.error) scheduleDismiss(o.opId)
    helmJournalTick.value++
  }
}

/** Подписка идемпотентна */
export function startHelmOps() {
  if (off) return
  off = onEvent(HELM_PROGRESS, onProgress)
}

export function dismissHelmOp(opId: string) {
  const i = helmOps.value.findIndex(o => o.opId === opId)
  if (i >= 0) helmOps.value.splice(i, 1)
}

export async function cancelHelmOp(opId: string) {
  try {
    await callApp('CancelHelmOperation', opId)
  } catch {
    // уже завершилась: итоговое событие придёт само
  }
}

interface RunMeta {
  op: HelmOpKind
  namespace: string
  release: string
  cancelable?: boolean
}

/**
 * Запускает блокирующую Helm-операцию с отслеживанием прогресса: регистрирует её в панели до вызова,
 * передаёт opId бэкенду и гарантированно завершает запись, даже если бэкенд отклонил вызов
 * до начала работы (права, валидация) и итогового события нет.
 */
export async function runHelmOp<T>(meta: RunMeta, fn: (opId: string) => Promise<T>, onStart?: (opId: string) => void): Promise<T> {
  startHelmOps()
  const opId = newOpId()
  helmOps.value.push({
    opId, op: meta.op, namespace: meta.namespace, release: meta.release, phase: t('helm.ops_panel.starting'), lines: [], progressSummary: emptyHelmProgressSummary(),
    startedAt: Date.now(), elapsedMs: 0, cancelable: !!meta.cancelable, done: false, error: '',
  })
  onStart?.(opId)
  try {
    const r = await fn(opId)
    const o = find(opId)
    if (o && !o.done) { o.done = true; scheduleDismiss(opId) }
    helmJournalTick.value++
    return r
  } catch (e: unknown) {
    const o = find(opId)
    if (o && !o.done) { o.done = true; o.error = errorText(e) }
    helmJournalTick.value++
    throw e
  }
}
