// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

import type { ColumnDef, ItemLike, OwnerRef, PropertyDef } from '../types'
import { ageToMinutes } from '../utils'

// Элементы Role/RoleBinding/... приходят в k8s-формате (metadata.name)
export const nameCol: ColumnDef<ItemLike> = { key: 'metadata.name', label: 'common.name', className: 'resource-name' }
export const nsCol: ColumnDef<ItemLike> = { key: 'metadata.namespace', label: 'common.namespace', className: 'ns-label' }

// Остальные приходят плоскими (name, namespace)
export const flatNameCol: ColumnDef<ItemLike> = { key: 'name', label: 'common.name', className: 'resource-name' }
export const flatNsCol: ColumnDef<ItemLike> = { key: 'namespace', label: 'common.namespace', className: 'ns-label' }

export const ageCol: ColumnDef<ItemLike> = { key: 'age', label: 'common.age', sortValue: r => ageToMinutes(r.age ?? '') }

// ─── Controlled By / Managed by ───
// Бэкенд отдаёт оба поля строкой "Kind/name" (controlledBy — владелец из ownerReferences,
// managedBy — Argo CD / Helm, см. internal/k8s/configmeta.go)

/** Kind -> id ресурса в приложении. Для остальных (CRD: ExternalSecret, Certificate ...) ссылки нет */
const OWNER_IDS: Record<string, string> = {
  ReplicaSet: 'replicaset',
  StatefulSet: 'statefulset',
  DaemonSet: 'daemonset',
  Job: 'job',
  CronJob: 'cronjob',
  Deployment: 'deployment',
  Node: 'node',
  Service: 'service',
  Ingress: 'ingress',
  ConfigMap: 'configmap',
  Secret: 'secret',
}

const splitRef = (ref?: string): [string, string] => {
  if (!ref) return ['', '']
  const i = ref.indexOf('/')
  return i < 0 ? [ref, ''] : [ref.slice(0, i), ref.slice(i + 1)]
}

const metaOf = (r?: ItemLike | null) => ({
  labels: r?.labels ?? r?.metadata?.labels ?? {},
  annotations: r?.annotations ?? r?.metadata?.annotations ?? {},
})

/**
 * Владелец: готовое поле controlledBy от бэкенда, иначе из metadata.ownerReferences
 * (Role, ClusterRole и другие ресурсы приходят в k8s-формате). Берётся controller-владелец.
 */
function controlledByOf(r?: ItemLike | null): string {
  if (r?.controlledBy) return r.controlledBy
  const refs: OwnerRef[] = r?.metadata?.ownerReferences ?? r?.ownerReferences ?? []
  const ref = refs.find(x => x.controller) ?? refs[0]
  return ref ? `${ref.kind}/${ref.name}` : ''
}

/**
 * Кто управляет объектом. Те же правила и та же таблица тестов, что у managedByOf в internal/k8s/configmeta.go:
 * Argo CD (tracking-id или label instance), затем Flux (Kustomization и HelmRelease по labels
 * kustomize.toolkit.fluxcd.io/name и helm.toolkit.fluxcd.io/name), затем Helm. Нужны на фронтенде для ресурсов,
 * которые бэкенд отдаёт без поля managedBy.
 */
export function managedByOf(r?: ItemLike | null): string {
  if (r?.managedBy) return r.managedBy
  const { labels, annotations } = metaOf(r)
  const trackingApp = annotations['argocd.argoproj.io/tracking-id']?.split(':')[0]
  if (trackingApp) return `Application/${trackingApp}`
  if (labels['argocd.argoproj.io/instance']) return `Application/${labels['argocd.argoproj.io/instance']}`
  if (labels['kustomize.toolkit.fluxcd.io/name']) return `Kustomization/${labels['kustomize.toolkit.fluxcd.io/name']}`
  if (labels['helm.toolkit.fluxcd.io/name']) return `HelmRelease/${labels['helm.toolkit.fluxcd.io/name']}`
  if (labels['app.kubernetes.io/managed-by'] === 'Helm' && annotations['meta.helm.sh/release-name']) {
    return `Helm/${annotations['meta.helm.sh/release-name']}`
  }
  return ''
}

/** Свойство «Controlled By»: "Kind name"; имя — ссылка, если kind известен приложению. Пустое скрывается */
export const controlledByProp: PropertyDef<ItemLike> = {
  label: 'defs.props.controlledBy',
  hideEmpty: true,
  value: r => {
    const [kind, name] = splitRef(controlledByOf(r))
    if (!kind) return null
    return OWNER_IDS[kind] && name ? `${kind} ` : `${kind} ${name}`.trim()
  },
  linkLabel: r => splitRef(controlledByOf(r))[1] || null,
  link: r => {
    const [kind, name] = splitRef(controlledByOf(r))
    const id = OWNER_IDS[kind]
    return id && name ? { id, ns: r.namespace ?? r.metadata?.namespace ?? '', name } : null
  },
}

/** Свойство «Managed by»: "Application/name" (Argo CD), "Kustomization/name" или "HelmRelease/name" (Flux), "Helm/release". Ссылок нет: эти ресурсы приложение не открывает */
export const managedByProp: PropertyDef<ItemLike> = {
  label: 'defs.columns.managedBy',
  hideEmpty: true,
  value: r => managedByOf(r) || null,
}
