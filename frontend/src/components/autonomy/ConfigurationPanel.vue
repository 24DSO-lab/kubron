<!-- Copyright 2026 The Kubron Authors -->
<!-- SPDX-License-Identifier: Apache-2.0 -->
<template>
  <section class="panel" aria-labelledby="server-configuration">
    <h3 id="server-configuration">{{ $t('remoteServer.configuration.title') }}</h3>
    <p class="hint">{{ $t('remoteServer.configuration.readOnly') }}</p>
    <div class="actions">
      <button class="btn btn-secondary" type="button" :disabled="busy" @click="load">{{ $t('remoteServer.read') }}</button>
    </div>
    <ResultNotice :result="result" :error="error" :stale="stale" :loaded-at="loadedAt" />
    <p v-if="configuration && !hasEntries" class="hint">{{ $t('remoteServer.configuration.empty') }}</p>
    <template v-if="configuration">
      <section v-if="configuration.policies.length" class="config-section">
        <h4>{{ $t('remoteServer.configuration.policies') }}</h4>
        <ul class="rows">
          <li v-for="policy in configuration.policies" :key="policy.id">
            <div class="actions"><strong>{{ policy.id }}</strong><span>{{ enumText('lifecycle', policy.lifecycle) }}</span><span>{{ $t('remoteServer.revision') }} {{ policy.revision }}</span></div>
            <dl>
              <dt>{{ $t('remoteServer.configuration.owner') }}</dt><dd>{{ ownerText(policy.owner) }}</dd>
              <dt>{{ $t('remoteServer.configuration.scope') }}</dt><dd>{{ scopeText(policy.scope) }}</dd>
              <dt>{{ $t('remoteServer.configuration.modeCeiling') }}</dt><dd>{{ enumText('mode', policy.constraints.modeCeiling) }}</dd>
              <dt>{{ $t('remoteServer.configuration.maxRisk') }}</dt><dd>{{ policy.constraints.maxRisk }}</dd>
              <dt>{{ $t('remoteServer.configuration.allowedActions') }}</dt><dd>{{ actionText(policy.constraints.allowedActions) }}</dd>
              <dt>{{ $t('remoteServer.configuration.deniedActions') }}</dt><dd>{{ actionText(policy.constraints.deniedActions) }}</dd>
              <dt>{{ $t('remoteServer.configuration.requiredApprovals') }}</dt><dd>{{ requiredApprovalsText(policy.constraints.requiredApprovals) }}</dd>
              <dt>{{ $t('remoteServer.configuration.verification') }}</dt><dd>{{ enabledText(policy.constraints.requireVerification) }}</dd>
              <dt>{{ $t('remoteServer.configuration.recovery') }}</dt><dd>{{ enabledText(policy.constraints.requireRecovery) }}</dd>
              <dt>{{ $t('remoteServer.configuration.audit') }}</dt><dd>{{ enabledText(policy.constraints.requireAudit) }}</dd>
              <dt>{{ $t('remoteServer.configuration.legacyBudgets') }}</dt><dd>{{ legacyBudgetText(policy.constraints.budgets) }}</dd>
              <dt>{{ $t('remoteServer.configuration.legacyTimeWindows') }}</dt><dd>{{ legacyWindowText(policy.constraints.allowedTimeWindows) }}</dd>
              <dt>{{ $t('remoteServer.configuration.budgetRules') }}</dt><dd>{{ budgetText(policy.constraints.budgetRules) }}</dd>
              <dt>{{ $t('remoteServer.configuration.timeWindowRules') }}</dt><dd>{{ windowText(policy.constraints.timeWindowRules) }}</dd>
              <dt>{{ $t('remoteServer.configuration.fields.createdAt') }}</dt><dd>{{ policy.createdAt }}</dd>
              <dt>{{ $t('remoteServer.configuration.fields.updatedAt') }}</dt><dd>{{ policy.updatedAt }}</dd>
            </dl>
          </li>
        </ul>
      </section>
      <section v-if="configuration.profiles.length" class="config-section">
        <h4>{{ $t('remoteServer.configuration.profiles') }}</h4>
        <ul class="rows">
          <li v-for="profile in configuration.profiles" :key="profile.id">
            <div class="actions"><strong>{{ profile.id }}</strong><span>{{ enumText('lifecycle', profile.lifecycle) }}</span><span>{{ $t('remoteServer.revision') }} {{ profile.revision }}</span></div>
            <dl>
              <dt>{{ $t('remoteServer.configuration.owner') }}</dt><dd>{{ ownerText(profile.owner) }}</dd>
              <dt>{{ $t('remoteServer.configuration.modeCeiling') }}</dt><dd>{{ enumText('mode', profile.constraints.modeCeiling) }}</dd>
              <dt>{{ $t('remoteServer.configuration.maxRisk') }}</dt><dd>{{ profile.constraints.maxRisk }}</dd>
              <dt>{{ $t('remoteServer.configuration.allowedActions') }}</dt><dd>{{ actionText(profile.constraints.allowedActions) }}</dd>
              <dt>{{ $t('remoteServer.configuration.deniedActions') }}</dt><dd>{{ actionText(profile.constraints.deniedActions) }}</dd>
              <dt>{{ $t('remoteServer.configuration.requiredApprovals') }}</dt><dd>{{ requiredApprovalsText(profile.constraints.requiredApprovals) }}</dd>
              <dt>{{ $t('remoteServer.configuration.verification') }}</dt><dd>{{ enabledText(profile.constraints.requireVerification) }}</dd>
              <dt>{{ $t('remoteServer.configuration.recovery') }}</dt><dd>{{ enabledText(profile.constraints.requireRecovery) }}</dd>
              <dt>{{ $t('remoteServer.configuration.audit') }}</dt><dd>{{ enabledText(profile.constraints.requireAudit) }}</dd>
              <dt>{{ $t('remoteServer.configuration.legacyBudgets') }}</dt><dd>{{ legacyBudgetText(profile.constraints.budgets) }}</dd>
              <dt>{{ $t('remoteServer.configuration.legacyTimeWindows') }}</dt><dd>{{ legacyWindowText(profile.constraints.allowedTimeWindows) }}</dd>
              <dt>{{ $t('remoteServer.configuration.budgetRules') }}</dt><dd>{{ budgetText(profile.constraints.budgetRules) }}</dd>
              <dt>{{ $t('remoteServer.configuration.timeWindowRules') }}</dt><dd>{{ windowText(profile.constraints.timeWindowRules) }}</dd>
              <dt>{{ $t('remoteServer.configuration.fields.createdAt') }}</dt><dd>{{ profile.createdAt }}</dd>
              <dt>{{ $t('remoteServer.configuration.fields.updatedAt') }}</dt><dd>{{ profile.updatedAt }}</dd>
            </dl>
          </li>
        </ul>
      </section>
      <section v-if="configuration.bindings.length" class="config-section">
        <h4>{{ $t('remoteServer.configuration.bindings') }}</h4>
        <ul class="rows">
          <li v-for="binding in configuration.bindings" :key="binding.id">
            <strong>{{ binding.id }}</strong> | {{ $t('remoteServer.configuration.profile') }}: {{ binding.profileId }} | {{ $t('remoteServer.configuration.owner') }}: {{ ownerText(binding.owner) }} | {{ $t('remoteServer.configuration.scope') }}: {{ scopeText(binding.scope) }} | {{ $t('remoteServer.revision') }} {{ binding.revision }} | {{ enumText('lifecycle', binding.lifecycle) }} | {{ binding.createdAt }} | {{ binding.updatedAt }}
          </li>
        </ul>
      </section>
    </template>
  </section>
</template>

<script lang="ts" setup>
import { computed, onMounted, onBeforeUnmount, ref } from 'vue'
import { useI18n } from 'vue-i18n'
import { errorText } from '../../composables/errorText'
import { callServer, type AutonomyConstraintsView, type AutonomyScopeView, type AutonomyConfigurationReply, type ServerResult } from '../../platform/remoteServer'
import ResultNotice from './ResultNotice.vue'

const { t, te } = useI18n()
const configuration = ref<AutonomyConfigurationReply>()
const result = ref<ServerResult>()
const error = ref('')
const busy = ref(false)
const stale = ref(false)
const loadedAt = ref(0)
const hasEntries = computed(() => !!configuration.value && configuration.value.policies.length + configuration.value.profiles.length + configuration.value.bindings.length > 0)

function enumText(group: string, value: string): string {
  const key = `remoteServer.configuration.${group}.${value}`
  return te(key) ? t(key) : t('remoteServer.configuration.unknown', { value })
}
function scopeText(v: AutonomyScopeView): string {
  const fields: [string, string | number | undefined][] = [
    ['kind', enumText('scopeKind', v.kind)], ['organizationId', v.organizationId], ['teamId', v.teamId],
    ['clusterId', v.clusterId], ['namespace', v.namespace], ['workload', v.workload], ['workloadUid', v.workloadUid],
    ['objectUid', v.objectUid], ['actionId', v.actionId], ['actionVersion', v.actionVersion], ['targetGroupId', v.targetGroupId],
  ]
  return fields.filter(([, value]) => value !== undefined && value !== '').map(([key, value]) => `${t(`remoteServer.configuration.fields.${key}`)}: ${value}`).join(' | ')
}
function ownerText(v: { kind: string; organizationId: string; teamId?: string }): string { return [enumText('ownerKind', v.kind), v.organizationId, v.teamId].filter(Boolean).join(' | ') }
function actionText(v: { id: string; version: number }[]): string { return v.length ? v.map(a => `${a.id}@${a.version}`).join(', ') : t('remoteServer.configuration.none') }
function requiredApprovalsText(v: string[]): string { return v.length ? v.join(', ') : t('remoteServer.configuration.none') }
function enabledText(v: boolean): string { return v ? t('remoteServer.configuration.enabled') : t('remoteServer.configuration.disabled') }
function minute(v: number): string { return `${Math.floor(v / 60).toString().padStart(2, '0')}:${(v % 60).toString().padStart(2, '0')}` }
function legacyBudgetText(v: AutonomyConstraintsView['budgets']): string {
  return v.length ? v.map(b => `${t('remoteServer.configuration.legacyBudgetValue', { executions: b.maxExecutions, seconds: b.period / 1e9, concurrent: b.maxConcurrent })} (${t('remoteServer.configuration.periodNanoseconds')}: ${b.period})`).join('; ') : t('remoteServer.configuration.none')
}
function legacyWindowText(v: AutonomyConstraintsView['allowedTimeWindows']): string {
  return v.length ? v.map(w => `${minute(w.startMinute)}-${minute(w.endMinute)} (${w.days.map(d => enumText('days', String(d))).join(', ')})`).join('; ') : t('remoteServer.configuration.none')
}
function budgetText(v: AutonomyConstraintsView['budgetRules']): string {
  return v.length ? v.map(r => [
    `${t('remoteServer.configuration.fields.id')}: ${r.id}`,
    `${t('remoteServer.configuration.fields.schemaVersion')}: ${r.schemaVersion}`,
    `${t('remoteServer.configuration.owner')}: ${ownerText(r.owner)}`,
    `${t('remoteServer.configuration.scope')}: ${scopeText(r.scope)}`,
    `${t('remoteServer.configuration.fields.dimension')}: ${enumText('budgetDimension', r.dimension)}`,
    `${t('remoteServer.configuration.fields.limit')}: ${r.limit}`,
    `${t('remoteServer.configuration.fields.window')}: ${enumText('budgetWindow', r.window.kind)}, ${t('remoteServer.configuration.fields.durationNanoseconds')}: ${r.window.duration}, ${t('remoteServer.configuration.fields.calendarUnit')}: ${r.window.calendarUnit ? enumText('calendarUnit', r.window.calendarUnit) : t('remoteServer.configuration.none')}, ${t('remoteServer.configuration.fields.timeZone')}: ${r.window.timeZone || t('remoteServer.configuration.none')}`,
    `${t('remoteServer.revision')}: ${r.revision}`,
    `${t('remoteServer.configuration.lifecycleLabel')}: ${enumText('lifecycle', r.lifecycle)}`,
    `${t('remoteServer.configuration.fields.policyReference')}: ${r.policyRef ? `${r.policyRef}@${r.policyRevision}` : t('remoteServer.configuration.none')}`,
    `${t('remoteServer.configuration.fields.profileReference')}: ${r.profileRef ? `${r.profileRef}@${r.profileRevision}` : t('remoteServer.configuration.none')}`,
    `${t('remoteServer.configuration.impactContract')}: ${r.impactActionId ? `${r.impactActionId}@${r.impactActionVersion} rev ${r.impactContractRevision}, ${r.impactContractDigest}, ${r.impactUnit}` : t('remoteServer.configuration.none')}`,
  ].join(' | ')).join('; ') : t('remoteServer.configuration.none')
}
function windowText(v: AutonomyConstraintsView['timeWindowRules']): string {
  return v.length ? v.map(r => [
    `${t('remoteServer.configuration.fields.id')}: ${r.id}`,
    `${t('remoteServer.configuration.fields.schemaVersion')}: ${r.schemaVersion}`,
    `${t('remoteServer.revision')}: ${r.revision}`,
    `${t('remoteServer.configuration.fields.timeZone')}: ${r.timeZone}`,
    `${minute(r.startMinute)}-${minute(r.endMinute)}`,
    `${t('remoteServer.configuration.fields.days')}: ${r.days.map(d => enumText('days', String(d))).join(', ')}`,
    `${t('remoteServer.configuration.crossMidnightLabel')}: ${enumText('crossMidnight', r.crossMidnight)}`,
  ].join(' | ')).join('; ') : t('remoteServer.configuration.none')
}
async function load() {
  if (busy.value) return
  busy.value = true; error.value = ''; stale.value = !!configuration.value
  try {
    const reply = await callServer('GetAutonomyConfiguration', false)
    result.value = reply.result
    if (reply.result === 'ok') { configuration.value = reply; stale.value = false; loadedAt.value = Date.now() }
  } catch (e) { error.value = errorText(e) } finally { busy.value = false }
}
function refreshOnFocus() { if (document.visibilityState === 'visible') void load() }
onMounted(() => { void load(); window.addEventListener('focus', refreshOnFocus); document.addEventListener('visibilitychange', refreshOnFocus) })
onBeforeUnmount(() => { window.removeEventListener('focus', refreshOnFocus); document.removeEventListener('visibilitychange', refreshOnFocus) })
</script>
<style src="./autonomy.css" scoped></style>
<style scoped>
.config-section { margin-top: 20px; }
.config-section h4 { margin: 0 0 8px; font-size: 14px; }
</style>
