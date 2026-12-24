<!-- Copyright 2026 The Kubron Authors -->
<!-- SPDX-License-Identifier: Apache-2.0 -->
<template>
  <section class="panel" aria-labelledby="server-configuration">
    <h3 id="server-configuration">{{ $t('remoteServer.configuration.title') }}</h3>
    <p class="hint">{{ $t('remoteServer.configuration.writeNotice') }}</p>
    <div class="actions">
      <button class="btn btn-secondary" type="button" :disabled="busy" @click="load">{{ $t('remoteServer.read') }}</button>
      <button class="btn btn-secondary" type="button" :disabled="busy" @click="startCreate('policy')">{{ $t('remoteServer.configuration.createPolicy') }}</button>
      <button class="btn btn-secondary" type="button" :disabled="busy" @click="startCreate('profile')">{{ $t('remoteServer.configuration.createProfile') }}</button>
      <button class="btn btn-secondary" type="button" :disabled="busy" @click="startCreate('binding')">{{ $t('remoteServer.configuration.createBinding') }}</button>
    </div>
    <ResultNotice :result="result" :error="error" :stale="stale" :loaded-at="loadedAt" />
    <p v-if="configuration && !hasEntries" class="hint">{{ $t('remoteServer.configuration.empty') }}</p>
    <template v-if="configuration">
      <section v-if="configuration.policies.length" class="config-section">
        <h4>{{ $t('remoteServer.configuration.policies') }}</h4>
        <ul class="rows">
          <li v-for="policy in configuration.policies" :key="policy.id">
            <div class="actions"><strong>{{ policy.id }}</strong><span>{{ enumText('lifecycle', policy.lifecycle) }}</span><span>{{ $t('remoteServer.revision') }} {{ policy.revision }}</span><button class="btn btn-secondary" type="button" :disabled="busy" @click="startEdit('policy', policy)">{{ $t('remoteServer.configuration.edit') }}</button><button class="btn btn-secondary" type="button" :disabled="busy || policy.lifecycle !== 'active'" @click="deactivate('policy', policy.id, policy.revision)">{{ $t('remoteServer.configuration.deactivate') }}</button></div>
            <dl>
              <dt>{{ $t('remoteServer.configuration.owner') }}</dt><dd>{{ ownerText(policy.owner) }}</dd>
              <dt>{{ $t('remoteServer.configuration.scope') }}</dt><dd>{{ scopeText(policy.scope) }}</dd>
              <dt>{{ $t('remoteServer.configuration.modeCeiling') }}</dt><dd>{{ enumText('mode', policy.constraints.modeCeiling) }}</dd>
              <dt>{{ $t('remoteServer.configuration.maxRisk') }}</dt><dd>{{ policy.constraints.maxRisk }}</dd>
              <dt>{{ $t('remoteServer.configuration.allowedActions') }}</dt><dd>{{ allowedActionText(policy.constraints.allowedActions) }}</dd>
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
            <div class="actions"><strong>{{ profile.id }}</strong><span>{{ enumText('lifecycle', profile.lifecycle) }}</span><span>{{ $t('remoteServer.revision') }} {{ profile.revision }}</span><button class="btn btn-secondary" type="button" :disabled="busy" @click="startEdit('profile', profile)">{{ $t('remoteServer.configuration.edit') }}</button><button class="btn btn-secondary" type="button" :disabled="busy || profile.lifecycle !== 'active'" @click="deactivate('profile', profile.id, profile.revision)">{{ $t('remoteServer.configuration.deactivate') }}</button></div>
            <dl>
              <dt>{{ $t('remoteServer.configuration.owner') }}</dt><dd>{{ ownerText(profile.owner) }}</dd>
              <dt>{{ $t('remoteServer.configuration.modeCeiling') }}</dt><dd>{{ enumText('mode', profile.constraints.modeCeiling) }}</dd>
              <dt>{{ $t('remoteServer.configuration.maxRisk') }}</dt><dd>{{ profile.constraints.maxRisk }}</dd>
              <dt>{{ $t('remoteServer.configuration.allowedActions') }}</dt><dd>{{ allowedActionText(profile.constraints.allowedActions) }}</dd>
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
            <div class="actions"><button class="btn btn-secondary" type="button" :disabled="busy" @click="startEdit('binding', binding)">{{ $t('remoteServer.configuration.edit') }}</button><button class="btn btn-secondary" type="button" :disabled="busy || binding.lifecycle !== 'active'" @click="deactivate('binding', binding.id, binding.revision)">{{ $t('remoteServer.configuration.deactivate') }}</button></div>
          </li>
        </ul>
      </section>
    </template>
    <section v-if="editor" class="config-editor" aria-live="polite">
      <h4>{{ editor.id ? $t('remoteServer.configuration.editTitle', { resource: editor.resource }) : $t('remoteServer.configuration.createTitle', { resource: editor.resource }) }}</h4>
      <p class="hint">{{ $t('remoteServer.configuration.editorHelp') }}</p>
      <textarea v-model="draft" rows="12" spellcheck="false" :aria-label="$t('remoteServer.configuration.editorLabel')" />
      <div class="actions">
        <button class="btn btn-primary" type="button" :disabled="busy" @click="saveDraft">{{ $t('remoteServer.configuration.save') }}</button>
        <button class="btn btn-secondary" type="button" :disabled="busy" @click="editor = undefined">{{ $t('remoteServer.configuration.cancel') }}</button>
      </div>
      <p v-if="mutationMessage" class="hint" role="status">{{ mutationMessage }}</p>
    </section>
  </section>
</template>

<script lang="ts" setup>
import { computed, onMounted, onBeforeUnmount, ref } from 'vue'
import { useI18n } from 'vue-i18n'
import { errorText } from '../../composables/errorText'
import { callServer, type AutonomyConstraintsView, type AutonomyScopeView, type AutonomyConfigurationReply, type AutonomyMutationInput, type AutonomyPolicyView, type AutonomyProfileView, type AutonomyBindingView, type ServerResult } from '../../platform/remoteServer'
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
function allowedActionText(v: AutonomyConstraintsView['allowedActions']): string { return v === null ? t('remoteServer.configuration.unrestricted') : actionText(v) }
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
type Resource = AutonomyMutationInput['resource']
const editor = ref<{ resource: Resource; id?: string; revision?: number }>()
const draft = ref('')
const mutationMessage = ref('')
function startCreate(resource: Resource) {
  editor.value = { resource }
  const scope = { kind: 'organization', organizationId: configuration.value?.policies[0]?.owner.organizationId || configuration.value?.profiles[0]?.owner.organizationId || '' }
  const constraints = { modeCeiling: 'observe', allowedActions: null, deniedActions: [], maxRisk: 100, requiredApprovals: [], budgets: [], budgetRules: [], allowedTimeWindows: [], timeWindowRules: [], requireVerification: false, requireRecovery: false, requireAudit: false }
  draft.value = JSON.stringify(resource === 'policy' ? { scope, constraints } : resource === 'profile' ? { constraints } : { scope, profileId: '' }, null, 2)
  mutationMessage.value = ''
}
function startEdit(resource: Resource, value: AutonomyPolicyView | AutonomyProfileView | AutonomyBindingView) {
  editor.value = { resource, id: value.id, revision: value.revision }
  const editable = resource === 'policy' ? { scope: (value as AutonomyPolicyView).scope, constraints: (value as AutonomyPolicyView).constraints } : resource === 'profile' ? { constraints: (value as AutonomyProfileView).constraints } : { scope: (value as AutonomyBindingView).scope, profileId: (value as AutonomyBindingView).profileId }
  draft.value = JSON.stringify(editable, null, 2)
  mutationMessage.value = ''
}
async function submitMutation(input: AutonomyMutationInput) {
  if (busy.value) return
  busy.value = true; mutationMessage.value = ''; error.value = ''
  let refresh = false
  let finalResult: ServerResult | undefined
  try {
    const reply = await callServer('MutateAutonomyConfiguration', input)
    finalResult = reply.result
    result.value = reply.result
    if (reply.result === 'ok') { editor.value = undefined; refresh = true }
    else if (reply.result === 'conflict') { mutationMessage.value = t('remoteServer.configuration.conflict'); refresh = true }
    else if (reply.result === 'unknown' || reply.result === 'unavailable') mutationMessage.value = t('remoteServer.configuration.unknownOutcome')
    else mutationMessage.value = t('remoteServer.configuration.saveFailed')
  } catch (e) { mutationMessage.value = t('remoteServer.configuration.unknownOutcome') + ' ' + errorText(e) } finally { busy.value = false }
  if (refresh) { await load(); result.value = finalResult }
}
async function saveDraft() {
  if (!editor.value) return
  let parsed: Record<string, unknown>
  try { const value: unknown = JSON.parse(draft.value); if (!value || typeof value !== 'object' || Array.isArray(value)) throw new Error('invalid'); parsed = value as Record<string, unknown> } catch { mutationMessage.value = t('remoteServer.configuration.invalidJson'); return }
  const input: AutonomyMutationInput = { operation: editor.value.id ? 'update' : 'create', resource: editor.value.resource, id: editor.value.id, expectedRevision: editor.value.revision, scope: parsed.scope as AutonomyScopeView | undefined, constraints: parsed.constraints as AutonomyConstraintsView | undefined, profileId: parsed.profileId as string | undefined }
  await submitMutation(input)
}
async function deactivate(resource: Resource, id: string, revision: number) {
  if (!window.confirm(t('remoteServer.configuration.confirmDeactivate'))) return
  await submitMutation({ operation: 'deactivate', resource, id, expectedRevision: revision })
}
function refreshOnFocus() { if (document.visibilityState === 'visible') void load() }
onMounted(() => { void load(); window.addEventListener('focus', refreshOnFocus); document.addEventListener('visibilitychange', refreshOnFocus) })
onBeforeUnmount(() => { window.removeEventListener('focus', refreshOnFocus); document.removeEventListener('visibilitychange', refreshOnFocus) })
</script>
<style src="./autonomy.css" scoped></style>
<style scoped>
.config-section { margin-top: 20px; }
.config-editor { display: grid; gap: 10px; margin-top: 20px; }
.config-editor textarea { width: 100%; min-height: 220px; font: 12px/1.5 monospace; }
.config-section h4 { margin: 0 0 8px; font-size: 14px; }
</style>
