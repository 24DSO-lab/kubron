<!-- Copyright 2026 The Kubron Authors -->
<!-- SPDX-License-Identifier: Apache-2.0 -->
<template>
  <div class="ov">
    <header class="ov-header">
      <h1>{{ $t('overview.title') }}</h1>
      <div class="ov-header-right">
        <ClusterHealthChip v-if="data" :health="data.health" />
        <span v-if="data && error" class="ov-stale" :title="error">{{ $t('overview.staleData') }}</span>
        <span v-else-if="updatedAt" class="ov-updated">{{ $t('overview.updated', { time: formatTime(updatedAt) }) }}</span>
        <details class="ov-layout-menu">
          <summary class="ov-btn">{{ $t('overview.layout.button') }}</summary>
          <div class="ov-layout-popover">
            <h2>{{ $t('overview.layout.title') }}</h2>
            <label v-for="card in cardDefinitions" v-show="card.id !== 'expiring-certs' || can(Perm.SecretsRead)" :key="card.id" class="ov-layout-option">
              <input v-model="cardVisibility[card.id]" type="checkbox" />
              <span>{{ $t(card.label) }}</span>
            </label>
          </div>
        </details>
        <button type="button" class="ov-btn" :disabled="refreshing" @click="refresh">
          {{ refreshing ? $t('overview.refreshing') : $t('common.refresh') }}
        </button>
      </div>
    </header>

    <p v-if="loading && !data" class="ov-state">{{ $t('overview.loading') }}</p>

    <div v-else-if="!data" class="ov-state ov-state-error">
      <p>{{ $t('overview.loadFailed') }}</p>
      <p class="ov-state-detail">{{ error }}</p>
      <button type="button" class="ov-btn ov-btn-primary" @click="refresh">{{ $t('common.retry') }}</button>
    </div>

    <template v-else>
      <div v-show="cardVisibility.stats" class="ov-stats">
        <StatCard
          v-for="s in stats"
          :key="s.title"
          :title="s.title"
          :value="s.value"
          :sub="s.sub"
          :tone="s.tone"
          @select="emit('navigate', s.view)"
        />
      </div>

      <div ref="canvas" class="ov-canvas" :style="{ minHeight: `${canvasHeight}px` }">
        <div v-show="cardVisibility['resource-usage']" class="ov-widget" data-overview-card="resource-usage" tabindex="0" :style="widgetStyle('resource-usage')" @pointerdown="startDrag($event, 'resource-usage')" @keydown="onCardKeydown($event, 'resource-usage')">
          <ResourceUsageCard :cluster-name="clusterName" :requests="data.requests" @open-settings="emit('navigate', 'settings')" />
          <span class="ov-resize" aria-hidden="true" @pointerdown.stop="startResize($event, 'resource-usage')" />
        </div>
        <div v-show="cardVisibility['top-pods']" class="ov-widget" data-overview-card="top-pods" tabindex="0" :style="widgetStyle('top-pods')" @pointerdown="startDrag($event, 'top-pods')" @keydown="onCardKeydown($event, 'top-pods')">
          <TopPodsCard :data="hot" :state="hotState" @open="openHotPod" />
          <span class="ov-resize" aria-hidden="true" @pointerdown.stop="startResize($event, 'top-pods')" />
        </div>
        <div v-show="cardVisibility.storage" class="ov-widget" data-overview-card="storage" tabindex="0" :style="widgetStyle('storage')" @pointerdown="startDrag($event, 'storage')" @keydown="onCardKeydown($event, 'storage')">
          <StorageCard :data="hot" :state="hotState" />
          <span class="ov-resize" aria-hidden="true" @pointerdown.stop="startResize($event, 'storage')" />
        </div>
        <div v-show="cardVisibility.workloads" class="ov-widget" data-overview-card="workloads" tabindex="0" :style="widgetStyle('workloads')" @pointerdown="startDrag($event, 'workloads')" @keydown="onCardKeydown($event, 'workloads')">
          <WorkloadsCard :workloads="data.workloads" @open="openWorkload" />
          <span class="ov-resize" aria-hidden="true" @pointerdown.stop="startResize($event, 'workloads')" />
        </div>
        <div v-show="cardVisibility['problem-pods']" class="ov-widget" data-overview-card="problem-pods" tabindex="0" :style="widgetStyle('problem-pods')" @pointerdown="startDrag($event, 'problem-pods')" @keydown="onCardKeydown($event, 'problem-pods')">
          <ProblemPodsCard :pods="data.problemPods ?? []" :total="data.problemPodsTotal" @open="openPod" @view-all="emit('navigate', 'pods')" />
          <span class="ov-resize" aria-hidden="true" @pointerdown.stop="startResize($event, 'problem-pods')" />
        </div>
        <div v-show="cardVisibility.warnings" class="ov-widget" data-overview-card="warnings" tabindex="0" :style="widgetStyle('warnings')" @pointerdown="startDrag($event, 'warnings')" @keydown="onCardKeydown($event, 'warnings')">
          <WarningsCard :reasons="data.warningReasons ?? []" @view-all="emit('navigate', 'events')" />
          <span class="ov-resize" aria-hidden="true" @pointerdown.stop="startResize($event, 'warnings')" />
        </div>
        <div v-show="cardVisibility['recent-changes']" class="ov-widget" data-overview-card="recent-changes" tabindex="0" :style="widgetStyle('recent-changes')" @pointerdown="startDrag($event, 'recent-changes')" @keydown="onCardKeydown($event, 'recent-changes')">
          <RecentChangesCard :changes="changes" :window-minutes="windowMinutes" @update:window-minutes="windowMinutes = $event" @open="openChange" />
          <span class="ov-resize" aria-hidden="true" @pointerdown.stop="startResize($event, 'recent-changes')" />
        </div>
        <div v-show="cardVisibility.capacity" class="ov-widget" data-overview-card="capacity" tabindex="0" :style="widgetStyle('capacity')" @pointerdown="startDrag($event, 'capacity')" @keydown="onCardKeydown($event, 'capacity')">
          <CapacityCard :nodes="risks?.nodes ?? null" />
          <span class="ov-resize" aria-hidden="true" @pointerdown.stop="startResize($event, 'capacity')" />
        </div>
        <div v-show="cardVisibility.blockers" class="ov-widget" data-overview-card="blockers" tabindex="0" :style="widgetStyle('blockers')" @pointerdown="startDrag($event, 'blockers')" @keydown="onCardKeydown($event, 'blockers')">
          <BlockersCard :risks="risks" />
          <span class="ov-resize" aria-hidden="true" @pointerdown.stop="startResize($event, 'blockers')" />
        </div>
        <div v-if="can(Perm.SecretsRead)" v-show="cardVisibility['expiring-certs']" class="ov-widget" data-overview-card="expiring-certs" tabindex="0" :style="widgetStyle('expiring-certs')" @pointerdown="startDrag($event, 'expiring-certs')" @keydown="onCardKeydown($event, 'expiring-certs')">
          <ExpiringCertsCard :scan="certs" />
          <span class="ov-resize" aria-hidden="true" @pointerdown.stop="startResize($event, 'expiring-certs')" />
        </div>
        <div v-show="hasHelmReleases && cardVisibility.helm" class="ov-widget" data-overview-card="helm" tabindex="0" :style="widgetStyle('helm')" @pointerdown="startDrag($event, 'helm')" @keydown="onCardKeydown($event, 'helm')">
          <HelmCard @navigate="emit('navigate', $event)" @visibility="hasHelmReleases = $event" />
          <span class="ov-resize" aria-hidden="true" @pointerdown.stop="startResize($event, 'helm')" />
        </div>
      </div>
    </template>
  </div>
</template>

<script lang="ts" setup>
import { computed, onMounted, ref, toRef, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import { formatTime } from '../../i18n/format'
import StatCard from '../overview/StatCard.vue'
import ResourceUsageCard from '../overview/ResourceUsageCard.vue'
import TopPodsCard from '../overview/TopPodsCard.vue'
import StorageCard from '../overview/StorageCard.vue'
import WarningsCard from '../overview/WarningsCard.vue'
import WorkloadsCard from '../overview/WorkloadsCard.vue'
import ProblemPodsCard from '../overview/ProblemPodsCard.vue'
import ClusterHealthChip from '../overview/ClusterHealthChip.vue'
import RecentChangesCard from '../overview/RecentChangesCard.vue'
import CapacityCard from '../overview/CapacityCard.vue'
import BlockersCard from '../overview/BlockersCard.vue'
import ExpiringCertsCard from '../overview/ExpiringCertsCard.vue'
import HelmCard from '../overview/HelmCard.vue'
import { useOverview } from '../../composables/useOverview'
import { useHotspots } from '../../composables/useHotspots'
import { useInsights } from '../../composables/useInsights'
import { useViewHotkeys } from '../../composables/useViewHotkeys'
import { can } from '../../composables/useAuth'
import { Perm } from '../../types/auth'
import { resourceActions } from '../../resources/actions'
import type { ProblemPod, WorkloadSummary } from '../../types/overview'
import type { HotPod } from '../../types/hotspots'
import type { ChangeEvent } from '../../types/insights'
import type { CSSProperties } from 'vue'
import '../overview/overview.css'

const props = withDefaults(defineProps<{ clusterName?: string }>(), { clusterName: '' })
const emit = defineEmits<{ (e: 'navigate', view: string): void }>()

const { t } = useI18n()
const clusterRef = toRef(props, 'clusterName')
const { data, loading, refreshing, error, updatedAt, refresh } = useOverview(clusterRef)
const { data: hot, state: hotState } = useHotspots(clusterRef)
const { risks, changes, certs, windowMinutes } = useInsights(clusterRef)

// Alt+P / D / N / E / S: раньше их регистрировала карточка Shortcuts
useViewHotkeys(view => emit('navigate', view))

type WidgetLayout = { x: number; y: number; w: number; h: number }
type WidgetLayouts = Record<string, WidgetLayout>
const cardDefinitions = [
  { id: 'stats', label: 'overview.layout.summary' },
  { id: 'resource-usage', label: 'overview.usage.title' },
  { id: 'top-pods', label: 'overview.topPods.title' },
  { id: 'storage', label: 'overview.storage.title' },
  { id: 'workloads', label: 'overview.workloads.title' },
  { id: 'problem-pods', label: 'overview.problems.title' },
  { id: 'warnings', label: 'overview.warnings.title' },
  { id: 'recent-changes', label: 'overview.changes.title' },
  { id: 'capacity', label: 'overview.capacity.title' },
  { id: 'blockers', label: 'overview.blockers.title' },
  { id: 'expiring-certs', label: 'overview.certs.title' },
  { id: 'helm', label: 'overview.layout.helm' },
] as const
const widgetIds = ['resource-usage', 'top-pods', 'storage', 'workloads', 'problem-pods', 'warnings', 'recent-changes', 'capacity', 'blockers', 'expiring-certs', 'helm']
const defaultLayouts: WidgetLayouts = {
  'resource-usage': { x: 0, y: 0, w: 0.32, h: 330 }, 'top-pods': { x: 0.34, y: 0, w: 0.32, h: 330 }, storage: { x: 0.68, y: 0, w: 0.32, h: 330 },
  workloads: { x: 0, y: 350, w: 0.66, h: 460 }, 'problem-pods': { x: 0.68, y: 350, w: 0.32, h: 250 }, warnings: { x: 0.68, y: 620, w: 0.32, h: 250 },
  'recent-changes': { x: 0, y: 830, w: 0.32, h: 360 }, capacity: { x: 0.34, y: 830, w: 0.32, h: 360 }, blockers: { x: 0.68, y: 890, w: 0.32, h: 360 },
  'expiring-certs': { x: 0, y: 1210, w: 0.32, h: 300 }, helm: { x: 0.34, y: 1210, w: 0.32, h: 300 },
}
const LAYOUT_KEY = 'kubron.overview.free-layout.v1'
const defaultVisibility = Object.fromEntries(cardDefinitions.map(card => [card.id, true])) as Record<string, boolean>
const canvas = ref<HTMLElement | null>(null)
const layouts = ref<WidgetLayouts>({ ...defaultLayouts })
const cardVisibility = ref({ ...defaultVisibility })
const hasHelmReleases = ref(false)
const canvasHeight = computed(() => Math.max(900, ...Object.values(layouts.value).map(item => item.y + item.h + 30)))
let pointerAction: { id: string; type: 'move' | 'resize'; x: number; y: number; initial: WidgetLayout } | null = null

onMounted(() => {
  try {
    const stored = JSON.parse(localStorage.getItem(LAYOUT_KEY) || 'null') as (Partial<WidgetLayouts> & { positions?: Partial<WidgetLayouts>; visibility?: Record<string, unknown> }) | null
    if (!stored) return
    const savedPositions = stored.positions ?? stored
    const next = { ...defaultLayouts }
    for (const id of widgetIds) {
      const item = savedPositions[id]
      if (item && [item.x, item.y, item.w, item.h].every(Number.isFinite)) {
        next[id] = { x: Math.max(0, Math.min(0.99, item.x)), y: Math.max(0, item.y), w: Math.max(0.18, Math.min(1, item.w)), h: Math.max(140, item.h) }
      }
    }
    layouts.value = next
    if (stored.visibility) {
      const visibility = { ...defaultVisibility }
      for (const card of cardDefinitions) {
        if (typeof stored.visibility[card.id] === 'boolean') visibility[card.id] = stored.visibility[card.id] as boolean
      }
      cardVisibility.value = visibility
    }
  } catch { /* Invalid saved layout falls back to defaults. */ }
})
watch([layouts, cardVisibility], ([positions, visibility]) => {
  try { localStorage.setItem(LAYOUT_KEY, JSON.stringify({ positions, visibility })) } catch { /* Layout is a best-effort preference. */ }
}, { deep: true })

function widgetStyle(id: string): CSSProperties {
  const item = layouts.value[id] ?? defaultLayouts[id]
  return { left: `${item.x * 100}%`, top: `${item.y}px`, width: `${item.w * 100}%`, height: `${item.h}px` }
}
function startDrag(event: PointerEvent, id: string) {
  if ((event.target as HTMLElement).closest('button, a, input, select, textarea')) return
  beginPointer(event, id, 'move')
}
function startResize(event: PointerEvent, id: string) { beginPointer(event, id, 'resize') }
function beginPointer(event: PointerEvent, id: string, type: 'move' | 'resize') {
  if (event.button !== 0) return
  event.preventDefault()
  const initial = { ...layouts.value[id] }
  pointerAction = { id, type, x: event.clientX, y: event.clientY, initial }
  window.addEventListener('pointermove', onPointerMove)
  window.addEventListener('pointerup', endPointer, { once: true })
}
function onPointerMove(event: PointerEvent) {
  if (!pointerAction || !canvas.value) return
  const action = pointerAction
  const width = Math.max(1, canvas.value.clientWidth)
  const dx = event.clientX - action.x
  const dy = event.clientY - action.y
  if (action.type === 'move') {
    layouts.value[action.id] = { ...action.initial, x: Math.max(0, Math.min(1 - action.initial.w, action.initial.x + dx / width)), y: Math.max(0, action.initial.y + dy) }
  } else {
    layouts.value[action.id] = { ...action.initial, w: Math.max(0.18, Math.min(1 - action.initial.x, action.initial.w + dx / width)), h: Math.max(140, action.initial.h + dy) }
  }
}
function endPointer() {
  window.removeEventListener('pointermove', onPointerMove)
  pointerAction = null
}
function onCardKeydown(event: KeyboardEvent, id: string) {
  const delta = event.key === 'ArrowLeft' ? [-10, 0] : event.key === 'ArrowRight' ? [10, 0] : event.key === 'ArrowUp' ? [0, -10] : event.key === 'ArrowDown' ? [0, 10] : null
  if (!delta) return
  event.preventDefault()
  const item = layouts.value[id]
  const width = Math.max(1, canvas.value?.clientWidth ?? 1000)
  layouts.value[id] = { ...item, x: Math.max(0, Math.min(1 - item.w, item.x + delta[0] / width)), y: Math.max(0, item.y + delta[1]) }
}

type Tone = 'ok' | 'warn' | 'danger'

const stats = computed(() => {
  const o = data.value
  if (!o) return []

  const nodesTone: Tone = o.totalNodes > 0 && o.readyNodes === 0 ? 'danger' : o.readyNodes < o.totalNodes ? 'warn' : 'ok'
  const podsTone: Tone = o.failedPods > 0 ? 'danger' : o.problemPodsTotal > 0 ? 'warn' : 'ok'
  const podsSub = o.problemPodsTotal > 0 ? t('overview.stats.podsProblems', { problems: o.problemPodsTotal, running: o.runningPods }) : t('overview.stats.podsRunning', { n: o.runningPods })
  const restartsTone: Tone = o.oomKilledLast24h > 0 ? 'danger' : o.restartsLast24h > 0 ? 'warn' : 'ok'
  const topReason = o.warningReasons?.[0]

  return [
    { title: t('overview.stats.nodes'), value: o.totalNodes, sub: t('overview.stats.nodesReady', { n: o.readyNodes }), tone: nodesTone, view: 'nodes' },
    { title: t('overview.stats.pods'), value: o.totalPods, sub: podsSub, tone: podsTone, view: 'pods' },
    {
      title: t('overview.stats.restarts'),
      value: o.restartsLast24h,
      sub: o.oomKilledLast24h > 0
        ? t('overview.stats.oomKilled', { n: o.oomKilledLast24h })
        : o.restartsLast24h > 0 ? t('overview.stats.containersRestarted') : t('overview.stats.noRestarts'),
      tone: restartsTone,
      view: 'pods',
    },
    {
      title: t('overview.stats.warnings'),
      value: o.warningsLastHour,
      sub: topReason ? `${topReason.reason} ×${topReason.count}` : t('overview.stats.noWarnings'),
      tone: (o.warningsLastHour > 0 ? 'warn' : 'ok') as Tone,
      view: 'events',
    },
  ]
})

function openWorkload(w: WorkloadSummary) {
  resourceActions.open(w.kind.toLowerCase(), w.namespace, w.name)
}
function openPod(p: ProblemPod) {
  resourceActions.open('pod', p.namespace, p.name)
}
const openHotPod = (p: HotPod) => resourceActions.open('pod', p.namespace, p.name)
function openChange(c: ChangeEvent) {
  if (c.target) resourceActions.open(c.target, c.namespace, c.name)
}
</script>

<style scoped>
.ov-header { display: flex; align-items: center; justify-content: space-between; gap: 16px; margin-bottom: 18px; }
.ov-header h1 { font-size: 20px; font-weight: 600; margin: 0; }
.ov-header-right { display: flex; align-items: center; gap: 12px; }
.ov-layout-menu { position: relative; }
.ov-layout-menu > summary { display: inline-flex; align-items: center; justify-content: center; list-style: none; user-select: none; }
.ov-layout-menu > summary::-webkit-details-marker { display: none; }
.ov-layout-popover { position: absolute; z-index: 20; top: calc(100% + 8px); right: 0; width: 260px; max-height: min(70vh, 480px); overflow: auto; padding: 14px; background: var(--ov-card); border: 1px solid var(--ov-border); border-radius: 10px; box-shadow: 0 12px 32px #0006; }
.ov-layout-popover h2 { margin: 0 0 10px; font-size: 13px; font-weight: 600; }
.ov-layout-option { display: flex; align-items: center; gap: 9px; padding: 7px 4px; color: var(--ov-text); font-size: 12px; cursor: pointer; }
.ov-layout-option input { width: 15px; height: 15px; margin: 0; accent-color: var(--ov-accent); }
.ov-updated { font-size: 12px; color: var(--ov-muted); }
.ov-stale { font-size: 12px; color: var(--ov-warn); }

.ov-state { padding: 60px 0; text-align: center; font-size: 14px; color: var(--ov-muted); }
.ov-state-error { color: var(--ov-text); }
.ov-state-error p { margin-bottom: 8px; }
.ov-state-detail { font-size: 12px; color: var(--ov-muted); }
.ov-state-error .ov-btn { margin-top: 8px; }

.ov-stats { display: grid; grid-template-columns: repeat(auto-fit, minmax(160px, 1fr)); gap: 14px; margin-bottom: 14px; }
.ov-canvas { position: relative; min-width: 0; }
.ov-widget { position: absolute; min-width: 0; min-height: 140px; overflow: hidden; cursor: grab; touch-action: none; }
.ov-widget:active { cursor: grabbing; }
.ov-widget:focus-visible { outline: 2px solid var(--ov-accent); outline-offset: 3px; border-radius: 12px; }
.ov-widget > :first-child:not(.ov-resize) { width: 100%; height: 100%; min-height: 0; }
.ov-resize {
  position: absolute;
  z-index: 2;
  right: 0;
  bottom: 0;
  display: block;
  width: 20px;
  height: 20px;
  clip-path: polygon(100% 0, 100% 100%, 0 100%);
  background: color-mix(in srgb, var(--ov-accent) 34%, var(--ov-card));
  border-bottom-right-radius: 11px;
  cursor: nwse-resize;
  opacity: .85;
  transition: opacity .15s, background .15s;
}
.ov-widget:hover .ov-resize { opacity: 1; background: color-mix(in srgb, var(--ov-accent) 58%, var(--ov-card)); }
.ov-resize::after {
  content: '';
  position: absolute;
  width: 24px;
  height: 1px;
  left: -2px;
  bottom: 7px;
  transform: rotate(-45deg);
  transform-origin: center;
  background: color-mix(in srgb, var(--ov-accent) 72%, white);
}
</style>
