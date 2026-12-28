<!-- Copyright 2026 The Kubron Authors -->
<!-- SPDX-License-Identifier: Apache-2.0 -->
<template>
  <section class="settings-card desktop-autonomous" :aria-busy="loading">
    <div class="settings-card-header"><div class="settings-card-header-row">
      <div class="settings-card-header-left"><div class="settings-card-icon-wrap purple"><span aria-hidden="true">⚙</span></div>
        <div><h2 class="settings-card-heading">{{ t('settings.desktopAutonomous.title') }}</h2><p class="settings-card-description">{{ t('settings.desktopAutonomous.description') }}</p></div>
      </div>
      <button class="settings-refresh-btn" type="button" :disabled="loading" @click="refresh">{{ t('settings.desktopAutonomous.refresh') }}</button>
    </div></div>
    <div class="settings-card-body">
      <p v-if="error" class="settings-error-box" role="alert">{{ error }}</p>
      <div class="da-status-grid">
        <div><span class="da-label">{{ t('settings.desktopAutonomous.configured') }}</span><code>{{ state?.configuredProcessorPrincipalId || t('settings.desktopAutonomous.none') }}</code></div>
        <div><span class="da-label">{{ t('settings.desktopAutonomous.active') }}</span><code>{{ state?.activeProcessorPrincipalId || t('settings.desktopAutonomous.none') }}</code></div>
        <div><span class="da-label">{{ t('settings.desktopAutonomous.worker') }}</span><strong :class="state?.workerRunning ? 'da-ok' : 'da-warn'">{{ state?.workerRunning ? t('settings.desktopAutonomous.running') : t('settings.desktopAutonomous.stopped') }}</strong><small v-if="state?.workerReason">{{ workerReason }}</small></div>
      </div>
      <p v-if="state?.restartRequired" class="da-warning" role="status">{{ t('settings.desktopAutonomous.restart') }} {{ t('settings.desktopAutonomous.restartHint') }}</p>
      <div class="da-section"><h3>{{ t('settings.desktopAutonomous.processor') }}</h3>
        <div class="da-controls">
          <button class="settings-install-btn" type="button" :disabled="busy" @click="createProcessor">{{ t('settings.desktopAutonomous.createProcessor') }}</button>
          <select v-model="processorID" class="settings-input" :disabled="busy">
            <option value="">{{ t('settings.desktopAutonomous.none') }}</option>
            <option v-for="identity in identities" :key="identity.id" :value="identity.id">{{ identity.displayName }} · {{ identity.state }} · r{{ identity.revision }}</option>
          </select>
          <button class="settings-save-btn" type="button" :disabled="busy || !processorID" @click="saveProcessor">{{ t('settings.desktopAutonomous.saveProcessor') }}</button>
        </div>
        <table v-if="identities.length" class="da-table"><thead><tr><th>ID</th><th>{{ t('settings.desktopAutonomous.state') }}</th><th>{{ t('settings.desktopAutonomous.revision') }}</th><th></th></tr></thead>
          <tbody><tr v-for="identity in identities" :key="identity.id"><td><code>{{ identity.id }}</code></td><td>{{ identity.state }}</td><td>{{ identity.revision }}</td>
            <td><button class="settings-delete-btn" type="button" :disabled="busy || identity.state === 'revoked'" @click="revokeProcessor(identity)">{{ t('settings.desktopAutonomous.revokeProcessor') }}</button></td></tr></tbody>
        </table>
      </div>
      <div class="da-section"><h3>{{ t('settings.desktopAutonomous.grants') }}</h3>
        <div class="da-controls">
          <select v-model="clusterID" class="settings-input" :disabled="busy"><option value="">{{ t('settings.desktopAutonomous.cluster') }}</option>
            <option v-for="cluster in clusters" :key="cluster.id" :value="cluster.id">{{ cluster.displayName }}</option></select>
          <input v-model="expiresAt" class="settings-input" type="datetime-local" :disabled="busy" />
          <button class="settings-install-btn" type="button" :disabled="busy || !processorID || !clusterID || !expiresAt" @click="createGrant">{{ t('settings.desktopAutonomous.createGrant') }}</button>
        </div>
        <p v-if="!grants.length" class="settings-hint">{{ t('settings.desktopAutonomous.noGrants') }}</p>
        <table v-else class="da-table"><thead><tr><th>{{ t('settings.desktopAutonomous.cluster') }}</th><th>{{ t('settings.desktopAutonomous.state') }}</th><th>{{ t('settings.desktopAutonomous.expires') }}</th><th>{{ t('settings.desktopAutonomous.revision') }}</th><th></th></tr></thead>
          <tbody><tr v-for="grant in grants" :key="grant.id"><td>{{ clusterName(grant.targets?.ClusterIDs?.[0] || grant.targets?.clusterIds?.[0] || '') }}</td>
            <td>{{ grantState(grant) }}</td><td>{{ grant.expiresAt }}</td><td>{{ grant.revision }}</td>
            <td><button class="settings-delete-btn" type="button" :disabled="busy || grant.state === 'revoked'" @click="revokeGrant(grant)">{{ t('settings.desktopAutonomous.revokeGrant') }}</button></td></tr></tbody>
        </table>
      </div>
      <div class="da-section da-source"><h3>{{ t('settings.desktopAutonomous.sourceTitle') }}</h3><p class="settings-hint">{{ t('settings.desktopAutonomous.sourceHint') }}</p>
        <button class="settings-save-btn" type="button" @click="emit('navigate', 'identity-admin')">{{ t('settings.desktopAutonomous.openSourceIdentities') }}</button>
      </div>
    </div>
  </section>
</template>
<script setup lang="ts">
import { computed, onMounted, ref } from 'vue'
import { useI18n } from 'vue-i18n'
import { callApp } from '../../platform/api'
import { askConfirm } from '../../resources/confirm'
import { errorText } from '../../composables/errorText'
import { useClusters } from '../../composables/useClusters'
import { useNotifications } from '../../composables/useNotifications'
const emit = defineEmits<{ (e: 'navigate', view: string): void }>()
interface ProcessorIdentity { id: string; displayName: string; state: string; revision: number }
interface ProcessingGrant { id: string; principal: { id: string }; targets: { ClusterIDs?: string[]; clusterIds?: string[] }; state: string; revision: number; expiresAt: string }
interface ProvisioningState { configuredProcessorPrincipalId: string; activeProcessorPrincipalId: string; restartRequired: boolean; workerRunning: boolean; workerReason: string; processorIdentities: ProcessorIdentity[]; processingGrants: ProcessingGrant[] }
const { t } = useI18n()
const notifications = useNotifications()
const { clusters, loadClusters } = useClusters()
const state = ref<ProvisioningState | null>(null)
const loading = ref(false), busy = ref(false), error = ref('')
const processorID = ref(''), clusterID = ref(''), expiresAt = ref(defaultExpiry())
const identities = computed(() => state.value?.processorIdentities ?? [])
const grants = computed(() => (state.value?.processingGrants ?? []).filter(g => !processorID.value || g.principal?.id === processorID.value))
const workerReason = computed(() => t(`settings.desktopAutonomous.reasons.${state.value?.workerReason || 'worker_not_started'}`))
function defaultExpiry() { const d = new Date(Date.now() + 30*24*60*60*1000); d.setMinutes(d.getMinutes()-d.getTimezoneOffset()); return d.toISOString().slice(0,16) }
function clusterName(id: string) { return clusters.value.find(c => c.id === id)?.displayName ?? id }
function grantState(g: ProcessingGrant) { return g.state === 'active' && Date.parse(g.expiresAt) <= Date.now() ? 'expired' : g.state }
async function refresh() { loading.value=true; error.value=''; try { await loadClusters(); state.value=await callApp('GetDesktopAutonomousProvisioning') as unknown as ProvisioningState; if(!processorID.value) processorID.value=state.value.configuredProcessorPrincipalId||''; if(!clusterID.value&&clusters.value.length) clusterID.value=clusters.value[0].id } catch(e) { error.value=errorText(e) } finally { loading.value=false } }
async function createProcessor() { busy.value=true; error.value=''; try { await callApp('CreateDesktopTriggerProcessorPrincipal',crypto.randomUUID()); await refresh(); const created=identities.value.find(x=>x.displayName==='Kubron Desktop Trigger Processor'); if(created) processorID.value=created.id; notifications.notifySuccess(t('common.saved')) } catch(e) { error.value=errorText(e) } finally { busy.value=false } }
async function saveProcessor() { busy.value=true; error.value=''; try { await callApp('SetDesktopTriggerProcessorPrincipal',processorID.value); await refresh() } catch(e) { error.value=errorText(e) } finally { busy.value=false } }
async function createGrant() { if(!processorID.value||!clusterID.value||!expiresAt.value)return; busy.value=true; error.value=''; try { await callApp('CreateDesktopTriggerProcessingGrant',processorID.value,clusterID.value,new Date(expiresAt.value).toISOString(),crypto.randomUUID()); await refresh(); notifications.notifySuccess(t('common.saved')) } catch(e) { error.value=errorText(e) } finally { busy.value=false } }
async function revokeGrant(g: ProcessingGrant) { if(!(await askConfirm(t('settings.desktopAutonomous.confirmRevokeGrant'))))return; busy.value=true; error.value=''; try { await callApp('RevokeDesktopTriggerProcessingGrant',g.id,g.revision,crypto.randomUUID()); await refresh() } catch(e) { error.value=errorText(e) } finally { busy.value=false } }
async function revokeProcessor(p: ProcessorIdentity) { if(!(await askConfirm(t('settings.desktopAutonomous.confirmRevokeProcessor'))))return; busy.value=true; error.value=''; try { await callApp('RevokeDesktopTriggerProcessorPrincipal',p.id,p.revision,crypto.randomUUID()); if(processorID.value===p.id)processorID.value=''; await refresh() } catch(e) { error.value=errorText(e) } finally { busy.value=false } }
onMounted(refresh)
</script>
<style scoped>
.desktop-autonomous .da-status-grid{display:grid;grid-template-columns:repeat(auto-fit,minmax(190px,1fr));gap:12px}.da-status-grid>div{display:flex;flex-direction:column;gap:5px;padding:10px;background:var(--panel-deep);border:1px solid var(--line);border-radius:8px;min-width:0}.da-label{color:var(--text-muted);font-size:12px}.da-status-grid code{overflow-wrap:anywhere;font-size:12px}.da-status-grid small{color:var(--text-muted)}.da-ok{color:var(--success)}.da-warn,.da-warning{color:var(--warning)}.da-warning{margin:14px 0;padding:10px;border:1px solid var(--warning);border-radius:8px}.da-section{margin-top:20px;padding-top:18px;border-top:1px solid var(--line)}.da-section h3{margin:0 0 12px;font-size:14px}.da-controls{display:flex;align-items:center;flex-wrap:wrap;gap:8px}.da-controls>*{flex:1 1 180px}.da-table{width:100%;margin-top:14px;border-collapse:collapse;font-size:12px}.da-table th,.da-table td{padding:8px;text-align:left;border-bottom:1px solid var(--line);overflow-wrap:anywhere}.da-table th{color:var(--text-muted);font-weight:600}.da-source{border-top-style:dashed}@media(max-width:720px){.da-controls{align-items:stretch;flex-direction:column}.da-controls>*{width:100%}.da-table{display:block;overflow-x:auto}}
</style>
