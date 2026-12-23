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
            <div class="actions"><strong>{{ policy.id }}</strong><span>{{ $t(`remoteServer.configuration.lifecycle.${policy.lifecycle}`) }}</span><span>{{ $t('remoteServer.revision') }} {{ policy.revision }}</span></div>
            <dl>
              <dt>{{ $t('remoteServer.configuration.scope') }}</dt><dd>{{ scopeText(policy.scope) }}</dd>
              <dt>{{ $t('remoteServer.configuration.modeCeiling') }}</dt><dd>{{ $t(`remoteServer.configuration.mode.${policy.constraints.modeCeiling}`) }}</dd>
              <dt>{{ $t('remoteServer.configuration.maxRisk') }}</dt><dd>{{ policy.constraints.maxRisk }}</dd>
              <dt>{{ $t('remoteServer.configuration.allowedActions') }}</dt><dd>{{ actionText(policy.constraints.allowedActions) }}</dd>
              <dt>{{ $t('remoteServer.configuration.deniedActions') }}</dt><dd>{{ actionText(policy.constraints.deniedActions) }}</dd>
              <dt>{{ $t('remoteServer.configuration.budgetRules') }}</dt><dd>{{ budgetText(policy.constraints.budgetRules) }}</dd>
              <dt>{{ $t('remoteServer.configuration.timeWindowRules') }}</dt><dd>{{ windowText(policy.constraints.timeWindowRules) }}</dd>
            </dl>
          </li>
        </ul>
      </section>
      <section v-if="configuration.profiles.length" class="config-section">
        <h4>{{ $t('remoteServer.configuration.profiles') }}</h4>
        <ul class="rows">
          <li v-for="profile in configuration.profiles" :key="profile.id">
            <div class="actions"><strong>{{ profile.id }}</strong><span>{{ $t(`remoteServer.configuration.lifecycle.${profile.lifecycle}`) }}</span><span>{{ $t('remoteServer.revision') }} {{ profile.revision }}</span></div>
            <dl>
              <dt>{{ $t('remoteServer.configuration.modeCeiling') }}</dt><dd>{{ $t(`remoteServer.configuration.mode.${profile.constraints.modeCeiling}`) }}</dd>
              <dt>{{ $t('remoteServer.configuration.maxRisk') }}</dt><dd>{{ profile.constraints.maxRisk }}</dd>
              <dt>{{ $t('remoteServer.configuration.allowedActions') }}</dt><dd>{{ actionText(profile.constraints.allowedActions) }}</dd>
              <dt>{{ $t('remoteServer.configuration.deniedActions') }}</dt><dd>{{ actionText(profile.constraints.deniedActions) }}</dd>
              <dt>{{ $t('remoteServer.configuration.budgetRules') }}</dt><dd>{{ budgetText(profile.constraints.budgetRules) }}</dd>
              <dt>{{ $t('remoteServer.configuration.timeWindowRules') }}</dt><dd>{{ windowText(profile.constraints.timeWindowRules) }}</dd>
            </dl>
          </li>
        </ul>
      </section>
      <section v-if="configuration.bindings.length" class="config-section">
        <h4>{{ $t('remoteServer.configuration.bindings') }}</h4>
        <ul class="rows"><li v-for="binding in configuration.bindings" :key="binding.id">
          <strong>{{ binding.id }}</strong> · {{ binding.profileId }} · {{ scopeText(binding.scope) }} · {{ $t('remoteServer.revision') }} {{ binding.revision }}
        </li></ul>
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

const { t } = useI18n()
const configuration = ref<AutonomyConfigurationReply>()
const result = ref<ServerResult>()
const error = ref('')
const busy = ref(false)
const stale = ref(false)
const loadedAt = ref(0)
const hasEntries = computed(() => !!configuration.value && configuration.value.policies.length + configuration.value.profiles.length + configuration.value.bindings.length > 0)
function scopeText(v: AutonomyScopeView): string { return [v.kind, v.organizationId, v.teamId, v.clusterId, v.namespace, v.workload || v.workloadUid, v.actionId].filter(Boolean).join(' · ') }
function actionText(v: { id: string; version: number }[]): string { return v.length ? v.map(a => `${a.id}@${a.version}`).join(', ') : t('remoteServer.configuration.none') }
function budgetText(v: AutonomyConstraintsView['budgetRules']): string { return v.length ? v.map(r => `${r.dimension}: ${r.limit} (${r.window.kind}${r.window.timeZone ? `, ${r.window.timeZone}` : ''})`).join('; ') : t('remoteServer.configuration.none') }
function windowText(v: AutonomyConstraintsView['timeWindowRules']): string { return v.length ? v.map(r => `${r.timeZone} ${minute(r.startMinute)}–${minute(r.endMinute)} (${r.days.map(d => t(`remoteServer.configuration.days.${d}`)).join(', ')})`).join('; ') : t('remoteServer.configuration.none') }
function minute(v: number): string { return `${Math.floor(v / 60).toString().padStart(2, '0')}:${(v % 60).toString().padStart(2, '0')}` }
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
