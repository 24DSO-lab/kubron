<!-- Copyright 2026 The Kubron Authors -->
<!-- SPDX-License-Identifier: Apache-2.0 -->
<template>
  <section class="panel" aria-labelledby="parent-observation">
    <h3 id="parent-observation">{{ $t('parentObservation.title') }}</h3>
    <button class="btn btn-secondary" :disabled="busy" @click="loadParents()">{{ $t('parentObservation.refresh') }}</button>
    <p v-if="failed" class="notice notice-bad" role="alert">{{ $t('parentObservation.unavailable') }}</p>
    <p v-if="parents && !parents.length">{{ $t('parentObservation.empty') }}</p>
    <ul class="rows">
      <li v-for="p in parents" :key="p.parentId + p.owner.teamId">
        <strong>{{ p.parentId }}</strong> · {{ stateText(p.state) }}
        <button class="btn btn-sm btn-secondary" :disabled="busy" @click="selectParent(p.parentId)">
          {{ $t('parentObservation.children') }}
        </button>
      </li>
    </ul>
    <button v-if="parentCursor" class="btn btn-secondary" :disabled="busy" @click="loadParents(parentCursor)">
      {{ $t('parentObservation.more') }}
    </button>
    <section v-if="selectedParent">
      <h4>{{ $t('parentObservation.parent') }} {{ selectedParent }}</h4>
      <ul class="rows">
        <li v-for="c in children" :key="c.slotId">
          <strong>{{ c.clusterId }}</strong> · {{ $t('parentObservation.wave') }} {{ c.wave }} · {{ stateText(c.state) }}
          <template v-if="c.run">
            <p>{{ $t('parentObservation.run') }} {{ c.run.runId }}</p>
            <p>{{ $t('parentObservation.progress', { done: c.run.succeeded, total: c.run.totalSteps ?? '?',
              failed: c.run.failed, blocked: c.run.blocked, unknown: c.run.unknown }) }}</p>
            <a href="#parent-run-steps" @click.prevent="showSteps(c.run.runId)">
              {{ $t('parentObservation.steps') }}
            </a>
            <a href="#parent-evidence" @click.prevent="showEvidence(c.slotId)">
              {{ $t('parentObservation.evidence') }}
            </a>
          </template>
        </li>
      </ul>
      <button v-if="childCursor" class="btn btn-secondary" :disabled="busy" @click="loadChildren(childCursor)">
        {{ $t('parentObservation.more') }}
      </button>
    </section>
    <section v-if="stepRun" id="parent-run-steps">
      <h4>{{ $t('parentObservation.steps') }} · {{ stepRun }}</h4>
      <ul class="rows">
        <li v-for="s in steps" :key="s.stepId">
          #{{ s.ordinal }} {{ s.actionId }} · {{ $t(`remoteServer.runs.stepState.${s.state}`) }}
        </li>
      </ul>
      <button v-if="stepCursor" class="btn btn-secondary" :disabled="busy" @click="showSteps(stepRun, stepCursor)">
        {{ $t('parentObservation.more') }}
      </button>
    </section>
    <section v-if="evidence" id="parent-evidence" :aria-label="$t('parentObservation.evidence')">
      <h4>{{ $t('parentObservation.evidence') }}</h4>
      <nav>
        <a href="#parent-plan">{{ $t('parentObservation.plan') }}</a> ·
        <a href="#parent-approvals">{{ $t('parentObservation.approval') }}</a> ·
        <a href="#parent-audit">{{ $t('parentObservation.audit') }}</a>
      </nav>
      <dl>
        <dt id="parent-plan">{{ $t('parentObservation.plan') }}</dt><dd>{{ evidence.planId }}</dd>
        <dt>{{ $t('parentObservation.run') }}</dt>
        <dd><a href="#parent-run-steps" @click.prevent="showSteps(evidence.runId)">{{ evidence.runId }}</a></dd>
      </dl>
      <ul id="parent-approvals" class="rows">
        <li v-for="a in evidence.approvals" :key="a.id">
          {{ $t('parentObservation.approval') }} {{ a.id }} · {{ $t(`parentObservation.decision.${a.decision}`) }}
          <p><a href="#parent-audit">{{ $t('parentObservation.audit') }} {{ a.auditId }}</a></p>
        </li>
      </ul>
      <h5 id="parent-audit">{{ $t('parentObservation.audit') }}</h5>
      <ul class="rows">
        <li>{{ evidence.planAuditId }}</li>
        <li v-for="a in evidence.approvals" :key="a.id">{{ a.auditId }}</li>
        <li v-for="(id, index) in evidence.stepAuditIds" :key="index">{{ id }}</li>
      </ul>
      <button v-if="evidence.nextAuditCursor" class="btn btn-secondary" :disabled="busy"
        @click="showEvidence(evidenceSlot, evidence.nextAuditCursor)">{{ $t('parentObservation.more') }}</button>
    </section>
    <p class="hint">{{ $t('parentObservation.unknownHelp') }}</p>
  </section>
</template>

<script setup lang="ts">
import { onMounted, onBeforeUnmount, ref } from 'vue'
import { useI18n } from 'vue-i18n'
import { parentObservation } from '../../platform/parentObservation'
import type { ParentView, ChildView, StepView, ParentEvidence } from '../../platform/remoteServer'

const { t } = useI18n()
const parents = ref<ParentView[]>()
const children = ref<ChildView[]>([])
const steps = ref<StepView[]>([])
const evidence = ref<ParentEvidence>()
const evidenceSlot = ref('')
const selectedParent = ref('')
const stepRun = ref('')
const parentCursor = ref('')
const childCursor = ref('')
const stepCursor = ref('')
const busy = ref(false)
const failed = ref(false)
let alive = true

function stateText(state?: string) {
  return t(`parentObservation.state.${state || 'restricted'}`)
}
function clearSelection() {
  selectedParent.value = ''
  children.value = []
  childCursor.value = ''
  stepRun.value = ''
  steps.value = []
  stepCursor.value = ''
  evidence.value = undefined
}
async function request(action: () => Promise<void>) {
  if (busy.value) return
  busy.value = true
  failed.value = false
  try { await action() }
  catch {
    parents.value = undefined
    parentCursor.value = ''
    clearSelection()
    failed.value = true
  } finally { busy.value = false }
}
function loadParents(cursor = '') {
  return request(async () => {
    if (!cursor) { parents.value = undefined; clearSelection() }
    const r = await parentObservation.list(cursor)
    if (!alive || r.result !== 'ok') throw new Error()
    parents.value = cursor ? [...(parents.value ?? []), ...r.items] : r.items
    parentCursor.value = r.nextCursor ?? ''
  })
}
function selectParent(id: string) {
  return request(async () => {
    clearSelection()
    const r = await parentObservation.children(id)
    if (!alive || r.result !== 'ok') throw new Error()
    selectedParent.value = id
    children.value = r.items
    childCursor.value = r.nextCursor ?? ''
  })
}
function loadChildren(cursor: string) {
  return request(async () => {
    const r = await parentObservation.children(selectedParent.value, cursor)
    if (!alive || r.result !== 'ok') throw new Error()
    children.value = [...children.value, ...r.items]
    childCursor.value = r.nextCursor ?? ''
  })
}
function showSteps(id: string, cursor = '') {
  return request(async () => {
    const r = await parentObservation.steps(id, cursor)
    if (!alive || r.result !== 'ok') throw new Error()
    stepRun.value = id
    steps.value = cursor ? [...steps.value, ...r.items] : r.items
    stepCursor.value = r.nextCursor ?? ''
    evidence.value = undefined
  })
}
function showEvidence(slot: string, cursor = '') {
  return request(async () => {
    const r = await parentObservation.evidence(selectedParent.value, slot, cursor)
    if (!alive || r.result !== 'ok' || !r.evidence) throw new Error()
    evidence.value = cursor && evidence.value
      ? { ...r.evidence, approvals: [...evidence.value.approvals, ...r.evidence.approvals],
          stepAuditIds: [...evidence.value.stepAuditIds, ...r.evidence.stepAuditIds] }
      : r.evidence
    evidenceSlot.value = slot
    stepRun.value = ''
    steps.value = []
    stepCursor.value = ''
  })
}
function onFocus() {
  if (document.visibilityState === 'visible' && !busy.value) void loadParents()
}
onMounted(() => {
  void loadParents()
  window.addEventListener('focus', onFocus)
  document.addEventListener('visibilitychange', onFocus)
})
onBeforeUnmount(() => {
  alive = false
  window.removeEventListener('focus', onFocus)
  document.removeEventListener('visibilitychange', onFocus)
})
</script>
<style src="./autonomy.css" scoped></style>
