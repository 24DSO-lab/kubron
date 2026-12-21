// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

import { ref, watch, type Ref } from 'vue'
import { useNotifications } from './useNotifications'
import { useActiveView } from './useActiveView'
import { formatCpu, formatMemory, mergePodMetrics } from '../resources/podUsage'

import type {
  NamespaceInfo,
  PodMetricsInfo, PortForwardSession,
} from '../types'
import { callApp } from '../platform/api'
import { resetListFailures } from './useListFailures'
import { normalizeSelection, restoreSelection, sameSelection, saveSelection } from './namespaceSelection'
import { errorText } from './errorText'
import { t } from '../i18n'

/*
 * useK8s: состояние приложения, общее для всех view: выбор namespace, поиск. Активный view — в useActiveView.
 *
 * Данные списков здесь не хранятся: их грузит resources/store.ts.
 *
 * Правила обработки ошибок:
 *  - функции, у которых есть вызывающий с собственным catch, только бросают исключение;
 *  - функции без такого вызывающего показывают тост сами (fail()).
 *  Ошибки подключения к кластеру useClusterConnection показывает тостом сам.
 */

// ─── Уведомления ───

const notifications = useNotifications()
const fail = (prefix: string, e: unknown) => notifications.notifyError(`${prefix}: ${errorText(e)}`)

// ─── State: списки ───

const namespaces = ref<NamespaceInfo[]>([]) // для выбора namespace в Sidebar

const podMetrics = ref<PodMetricsInfo[]>([])
const portForwards = ref<PortForwardSession[]>([])

/** Всё, что надо очистить при отключении от кластера */
const clearableLists: Ref<unknown[]>[] = [
  namespaces,
  podMetrics, portForwards,
]

// ─── State: навигация и выбранное ───

// Выбранные namespace: [] = все, [a] = один, [a, b, ...] = набор.
// Массив всегда заменяется целиком (не мутируется): так срабатывают watch и shallowRef.
const selectedNamespaces = ref<string[]>([])
/** Кластер, под которым сохраняется выбор namespace (пусто — до подключения) */
let namespaceScopeId = ''
const { currentView } = useActiveView()
const search = ref('')
// Поиск относится к списку на экране: при смене view он сбрасывается
watch(currentView, () => { search.value = '' }, { flush: 'sync' })

// ─── Фильтрация по поиску ───
// (списки нового каркаса фильтруются в resources/store.ts)

function disconnect() {
  for (const l of clearableLists) l.value = []
  selectedNamespaces.value = []
  namespaceScopeId = ''
}

async function loadNamespaces() {
  try { namespaces.value = await callApp('GetNamespaces') }
  catch (e) { fail(t('app.errors.loadNamespaces'), e) }
}

/**
 * Выбор пользователя: нормализуется по списку namespace кластера и запоминается для кластера.
 * Открытый список перезагружается по watch в resources/store.ts.
 */
function selectNamespaces(next: string[]) {
  const available = namespaces.value.map(n => n.name)
  const normalized = normalizeSelection(next, available.length ? available : undefined)
  if (sameSelection(normalized, selectedNamespaces.value)) return
  selectedNamespaces.value = normalized
  resetListFailures()
  saveSelection(namespaceScopeId, normalized)
}

/**
 * Восстановление выбора после loadNamespaces() при подключении: сохранённый для кластера,
 * иначе namespace по умолчанию из настроек кластера, иначе «все».
 */
function restoreNamespaces(clusterId: string, defaultNamespace: string) {
  namespaceScopeId = clusterId
  resetListFailures()
  selectedNamespaces.value = restoreSelection(clusterId, namespaces.value.map(n => n.name), defaultNamespace)
}

// ─── YAML ───

/** Бросает исключение; тост и обновление списка делает вызывающий */
async function applyYAML(content: string, kind: string, namespace: string, name: string) {
  await callApp('ApplyYAML', namespace, kind, name, content)
}

/** Создаёт новый объект из манифеста и возвращает его имя */
function createResourceYAML(content: string, kind: string, namespace: string): Promise<string> {
  return callApp('CreateResourceYAML', namespace, kind, content)
}

// ─── Метрики ───

async function loadPodMetrics() {
  try { podMetrics.value = (await callApp('GetPodMetrics', selectedNamespaces.value)) || [] }
  catch { /* оставляем прошлые значения, чтобы таблица не мигала */ }
}

// ─── Port forward ───

async function refreshPortForwards() {
  let next: PortForwardSession[]
  try {
    const data = await callApp('ListPortForwards')
    next = Array.isArray(data) ? data : []
  } catch { next = [] }
  // Не трогаем ref, если ничего не изменилось: иначе refreshOn списка port forward
  // перезагружает список, тот снова вызывает refresh, и так по кругу
  if (JSON.stringify(next) !== JSON.stringify(portForwards.value)) portForwards.value = next
}

// ─── Export ───

export function useK8s() {
  return {
    // State
    namespaces,
    podMetrics, portForwards,
    selectedNamespaces, selectNamespaces, restoreNamespaces, search,

    // Helpers
    formatCpu, formatMemory, mergePodMetrics,

    // Connection
    disconnect, loadNamespaces,

    // YAML
    applyYAML,
    createResourceYAML,

    // Metrics / port forward
    loadPodMetrics,
    refreshPortForwards,
  }
}
