// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

import { ref, type Ref } from 'vue'
import { useNotifications } from './useNotifications'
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
 * useK8s: состояние приложения, общее для всех view: активный view, выбор namespace, поиск.
 *
 * Данные списков здесь не хранятся: их грузит resources/store.ts. Какой компонент рисует view,
 * решает реестр (resources/registry.ts, resolveView), см. components/ActiveView.vue.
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
const clearableLists: Ref<any[]>[] = [
  namespaces,
  podMetrics, portForwards,
]

// ─── State: навигация и выбранное ───

// Выбранные namespace: [] = все, [a] = один, [a, b, ...] = набор.
// Массив всегда заменяется целиком (не мутируется): так срабатывают watch и shallowRef.
const selectedNamespaces = ref<string[]>([])
/** Кластер, под которым сохраняется выбор namespace (пусто — до подключения) */
let namespaceScopeId = ''
const currentView = ref('overview')
const search = ref('')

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

// ─── Навигация ───

function switchView(view: string) {
  search.value = ''
  currentView.value = view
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
    selectedNamespaces, selectNamespaces, restoreNamespaces, currentView, search,

    // Helpers
    formatCpu, formatMemory, mergePodMetrics,

    // Connection / navigation
    disconnect, loadNamespaces,
    switchView,

    // YAML
    applyYAML,
    createResourceYAML,

    // Metrics / port forward
    loadPodMetrics,
    refreshPortForwards,
  }
}
