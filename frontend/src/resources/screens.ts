// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

import { defineAsyncComponent } from 'vue'
import type { ScreenDefinition } from './types'

/*
 * Самостоятельные экраны, не вписывающиеся в каркас ресурсов (список + панель деталей):
 *  - overview — дашборд кластера с графиками
 *  - readiness — готовность к обновлению Kubernetes (ADR-0025)
 *  - baseline — baseline конфигурации и проверка дрейфа (ADR-0027)
 *  - helm-repos / helm-catalog / helm-ops — репозитории, каталог и операции Helm
 *  - argo-dashboard — сводка по Argo CD Application (виден, только если в кластере есть Argo CD)
 *  - flux-dashboard — сводка по объектам Flux CD (виден, только если в кластере есть Flux)
 *  - settings — форма настроек кластера
 *  - users, teams, audit — управление (бэкенд сам проверяет права users.manage / audit.read;
 *    teams — только сервисный режим)
 *  - server — подключение к Kubron Server: настройка и наблюдение (ADR-0075), только Desktop
 *  - incidents — расследования Kubron Intelligence (ADR-0024)
 * Все остальные view (k8s-ресурсы, helm-релизы, port forwarding) — data-driven, см. registry.ts.
 *
 * Порядок внутри группы бокового меню — порядок в этом списке (см. navigation.ts).
 */
export const screens: ScreenDefinition[] = [\n  ...(import.meta.env.VITE_TARGET === 'web' ? [{\n    view: 'autonomous',\n    component: defineAsyncComponent(() => import('../components/views/AutonomousView.vue')),\n    sidebar: { slot: 'bottom' as const, label: 'nav.autonomous', testid: 'nav-autonomous' },\n    navigates: true,\n  }] : []),
  {
    view: 'overview',
    component: defineAsyncComponent(() => import('../components/views/OverviewView.vue')),
    clusterScoped: true,
    navigates: true,
    sidebar: { slot: 'top', label: 'nav.overview' },
  },
  {
    view: 'readiness',
    component: defineAsyncComponent(() => import('../components/views/ReadinessView.vue')),
    nav: { group: 'audit-compliance', label: 'nav.views.readiness' },
  },
  {
    view: 'baseline',
    component: defineAsyncComponent(() => import('../components/views/BaselineView.vue')),
    nav: { group: 'audit-compliance', label: 'nav.views.baseline' },
  },
  {
    view: 'helm-repos',
    component: defineAsyncComponent(() => import('../components/views/HelmReposView.vue')),
    nav: { group: 'helm', label: 'nav.views.helmRepos' },
  },
  {
    view: 'helm-catalog',
    component: defineAsyncComponent(() => import('../components/views/HelmCatalogView.vue')),
    nav: { group: 'helm', label: 'nav.views.helmCatalog' },
  },
  {
    view: 'helm-ops',
    component: defineAsyncComponent(() => import('../components/views/HelmOperationsView.vue')),
    nav: { group: 'helm', label: 'nav.views.helmOps' },
  },
  {
    view: 'argo-dashboard',
    component: defineAsyncComponent(() => import('../components/views/ArgoDashboardView.vue')),
    clusterScoped: true,
    navigates: true,
    nav: { group: 'argocd', label: 'nav.views.argoDashboard' },
  },
  {
    view: 'flux-dashboard',
    component: defineAsyncComponent(() => import('../components/views/FluxDashboardView.vue')),
    clusterScoped: true,
    navigates: true,
    nav: { group: 'flux', label: 'nav.views.fluxDashboard' },
  },
  {
    view: 'settings',
    component: defineAsyncComponent(() => import('../components/views/ClusterSettings.vue')),
    clusterScoped: true,
    sidebar: { slot: 'bottom', label: 'nav.settings' },
  },
  {
    view: 'teams',
    component: defineAsyncComponent(() => import('../components/views/TeamsView.vue')),
    sidebar: { slot: 'bottom', label: 'nav.teams', icon: '🧩', requires: 'teams' },
  },
  {
    view: 'incidents',
    component: defineAsyncComponent(() => import('../components/views/IncidentsView.vue')),
    sidebar: { slot: 'bottom', label: 'nav.incidents', testid: 'nav-incidents' },
  },
  // Только Desktop: web-клиент и так работает с сервером (ADR-0075)
  ...(import.meta.env.VITE_TARGET === 'web' ? [] : [{
    view: 'server',
    component: defineAsyncComponent(() => import('../components/views/ServerView.vue')),
    sidebar: { slot: 'bottom' as const, label: 'nav.server', testid: 'nav-server' },
  }]),
  ...(import.meta.env.VITE_TARGET === 'web' ? [{
    view: 'parent-observation',
    component: defineAsyncComponent(() => import('../components/views/ParentObservationView.vue')),
    sidebar: { slot: 'bottom' as const, label: 'parentObservation.title', testid: 'nav-parent-observation' },
  }] : []),
  {
    view: 'users',
    component: defineAsyncComponent(() => import('../components/views/UsersView.vue')),
    sidebar: { slot: 'bottom', label: 'nav.users', requires: 'users.manage' },
  },
  {
    view: 'technical-identities',
    component: defineAsyncComponent(() => import('../components/views/TechnicalIdentitiesView.vue')),
    sidebar: { slot: 'bottom', label: 'nav.technicalIdentities', requires: 'identity.admin' },
  },
  {
    view: 'audit',
    component: defineAsyncComponent(() => import('../components/views/AuditView.vue')),
    sidebar: { slot: 'bottom', label: 'nav.audit', requires: 'audit.read' },
  },
]
