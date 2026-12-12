// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

import type { K8sMeta } from './types'

/**
 * Ресурсы без Wails-модели: Go-методы (GetRoles, GetClusterRoles ...) возвращают interface{}, поэтому в
 * wailsjs у них тип any. Бэкенд отдаёт сырые объекты client-go (rbacv1.Role и т.п.), здесь описаны только
 * те поля, которые читает приложение. Значение из api.list попадает в эти типы на границе с внешними данными.
 */

/** Общая часть: объект в k8s-формате */
export interface K8sObject {
  metadata?: K8sMeta
}

/** rbacv1.PolicyRule */
export interface RbacRule {
  apiGroups?: string[]
  resources?: string[]
  verbs?: string[]
}

/** rbacv1.Role и rbacv1.ClusterRole */
export interface K8sRole extends K8sObject {
  rules?: RbacRule[]
}

/** rbacv1.RoleBinding и rbacv1.ClusterRoleBinding */
export type K8sRoleBinding = K8sObject

/** corev1.ServiceAccount */
export interface K8sServiceAccount extends K8sObject {
  secrets?: { name?: string }[]
  imagePullSecrets?: { name?: string }[]
}
