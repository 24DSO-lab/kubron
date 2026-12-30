<!-- Copyright 2026 The Kubron Authors -->
<!-- SPDX-License-Identifier: Apache-2.0 -->
<template>
  <section v-if="desktop" class="processor-panel" :aria-busy="loading || busy">
    <header class="processor-head">
      <div>
        <h3>{{ t('technicalIdentities.processor.title') }}</h3>
        <p class="identity-sub">{{ t('technicalIdentities.processor.hint') }}</p>
      </div>
      <button class="btn btn-secondary" type="button" :disabled="loading || busy" @click="reload">
        {{ t('technicalIdentities.processor.refresh') }}
      </button>
    </header>

    <p v-if="error" class="form-error" role="alert">{{ error }}</p>

    <div v-if="provisioning" class="processor-status">
      <p><strong>{{ t('technicalIdentities.processor.worker') }}:</strong>
        <span class="badge" :class="provisioning.workerRunning ? 'badge-ok' : 'badge-warn'">
          {{ provisioning.workerRunning ? t('technicalIdentities.processor.running') : t('technicalIdentities.processor.stopped') }}
        </span>
      </p>
      <p><strong>{{ t('technicalIdentities.processor.reason') }}:</strong> <code>{{ provisioning.workerReason || 'ready' }}</code> — {{ reasonLabel(provisioning.workerReason) }}</p>
      <p><strong>{{ t('technicalIdentities.processor.configured') }}:</strong> <code>{{ provisioning.configuredProcessorPrincipalId || '—' }}</code></p>
      <p><strong>{{ t('technicalIdentities.processor.active') }}:</strong> <code>{{ provisioning.activeProcessorPrincipalId || '—' }}</code></p>
      <p v-if="provisioning.restartRequired" class="processor-warning" role="status">
        {{ t('technicalIdentities.processor.restartRequired') }}
      </p>
    </div>

    <div class="processor-actions">
      <button class="btn" type="button" :disabled="busy || loading" @click="createProcessor">
        {{ t('technicalIdentities.processor.create') }}
      </button>
      <select v-model="selectedProcessorId" class="form-input" :aria-label="t('technicalIdentities.processor.select')">
        <option value="">{{ t('technicalIdentities.processor.select') }}</option>
        <option v-for="item in processorIdentities" :key="item.id" :value="item.id">
          {{ item.displayName }} · {{ stateLabel(item.state) }} · r{{ item.revision }}
        </option>
      </select>
      <button class="btn" type="button" :disabled="busy || !selectedActive" @click="configureProcessor">
        {{ t('technicalIdentities.processor.configure') }}
      </button>
      <button class="btn btn-secondary" type="button" :disabled="busy || !provisioning?.configuredProcessorPrincipalId" @click="clearProcessor">
        {{ t('technicalIdentities.processor.clear') }}
      </button>
    </div>

    <table v-if="processorIdentities.length" class="identity-table">
      <thead>
        <tr>
          <th>{{ t('technicalIdentities.columns.name') }}</th>
          <th>{{ t('technicalIdentities.columns.state') }}</th>
          <th>{{ t('technicalIdentities.columns.revision') }}</th>
          <th>{{ t('technicalIdentities.processor.actions') }}</th>
        </tr>
      </thead>
      <tbody>
        <tr v-for="item in processorIdentities" :key="item.id">
          <td><code>{{ item.id }}</code></td>
          <td><span class="badge" :class="stateClass(item.state)">{{ stateLabel(item.state) }}</span></td>
          <td>{{ item.revision }}</td>
          <td>
            <button class="btn btn-sm btn-danger" type="button" :disabled="busy || item.state === 'revoked'"
              @click="revokeProcessor(item)">
              {{ t('technicalIdentities.processor.revokeIdentity') }}
            </button>
          </td>
        </tr>
      </tbody>
    </table>
    <p v-else-if="!loading && !error" class="muted">{{ t('technicalIdentities.processor.noIdentities') }}</p>

    <section class="processor-grants">
      <h4>{{ t('technicalIdentities.processor.grantsTitle') }}</h4>
      <p class="identity-sub">{{ t('technicalIdentities.processor.grantsHint') }}</p>
      <div class="processor-actions">
        <select v-model="grantCluster" class="form-input" :aria-label="t('technicalIdentities.cluster')">
          <option value="">{{ t('technicalIdentities.chooseCluster') }}</option>
          <option v-for="cluster in localClusters" :key="cluster.id" :value="cluster.id">{{ cluster.displayName }}</option>
        </select>
        <input v-model="grantExpiry" class="form-input" type="datetime-local" :aria-label="t('technicalIdentities.expires')" />
        <button class="btn" type="button" :disabled="busy || !selectedActive || !grantCluster || !grantExpiry" @click="createGrant">
          {{ t('technicalIdentities.processor.createGrant') }}
        </button>
      </div>
      <table v-if="processingGrants.length" class="identity-table">
        <thead>
          <tr>
            <th>{{ t('technicalIdentities.processor.principal') }}</th>
            <th>{{ t('technicalIdentities.cluster') }}</th>
            <th>{{ t('technicalIdentities.columns.state') }}</th>
            <th>{{ t('technicalIdentities.columns.revision') }}</th>
            <th>{{ t('technicalIdentities.expires') }}</th>
            <th></th>
          </tr>
        </thead>
        <tbody>
          <tr v-for="grant in processingGrants" :key="grant.id">
            <td><code>{{ principalID(grant) }}</code></td>
            <td>{{ clusterName(grantClusterID(grant)) }}</td>
            <td>{{ grantState(grant) }}</td>
            <td>{{ grant.revision }}</td>
            <td>{{ grant.expiresAt }}</td>
            <td>
              <button class="btn btn-sm btn-danger" type="button" :disabled="busy || grant.state === 'revoked'"
                @click="revokeGrant(grant)">
                {{ t('technicalIdentities.revokeGrant') }}
              </button>
            </td>
          </tr>
        </tbody>
      </table>
      <p v-else-if="!loading && !error" class="muted">{{ t('technicalIdentities.processor.noGrants') }}</p>
    </section>
  </section>
</template>

<script lang="ts" setup>
import { computed, onMounted, ref } from 'vue'
import { useI18n } from 'vue-i18n'
import { callApp } from '../../platform/api'
import { askConfirm } from '../../resources/confirm'
import { errorText } from '../../composables/errorText'
import { useNotifications } from '../../composables/useNotifications'
import { useClusters } from '../../composables/useClusters'
import type { ClusterStatus } from '../../types'

interface ProcessorIdentity {
  id: string
  displayName: string
  state: 'active' | 'suspended' | 'revoked'
  revision: number
}
interface ProcessorGrant {
  id: string
  principal: { ID?: string; id?: string }
  targets: { ClusterIDs?: string[]; clusterIds?: string[] }
  state: string
  revision: number
  expiresAt: string
}
interface ProvisioningState {
  configuredProcessorPrincipalId: string
  activeProcessorPrincipalId: string
  restartRequired: boolean
  workerRunning: boolean
  workerReason: string
  processorIdentities: ProcessorIdentity[]
  processingGrants: ProcessorGrant[]
}

const { t } = useI18n()
const notifications = useNotifications()
const { clusters, loadClusters } = useClusters()
const desktop = ref(false)
const loading = ref(false)
const busy = ref(false)
const error = ref('')
const provisioning = ref<ProvisioningState | null>(null)
const selectedProcessorId = ref('')
const grantCluster = ref('')
const grantExpiry = ref(defaultExpiry())

const processorIdentities = computed(() => provisioning.value?.processorIdentities ?? [])
const processingGrants = computed(() => provisioning.value?.processingGrants ?? [])
const localClusters = computed(() => clusters.value.filter((c: ClusterStatus) => !c.teamId))
const selectedActive = computed(() => processorIdentities.value.find(x => x.id === selectedProcessorId.value && x.state === 'active') ?? null)

function defaultExpiry() {
  const d = new Date(Date.now() + 24 * 60 * 60 * 1000)
  d.setMinutes(d.getMinutes() - d.getTimezoneOffset())
  return d.toISOString().slice(0, 16)
}
function stateLabel(state: string) {
  if (state === 'active') return t('technicalIdentities.state.active')
  if (state === 'suspended') return t('technicalIdentities.state.suspended')
  return t('technicalIdentities.state.revoked')
}
function stateClass(state: string) { return state === 'active' ? 'badge-ok' : state === 'revoked' ? 'badge-off' : 'badge-warn' }
function reasonLabel(reason: string) {
  switch (reason) {
    case 'processor_not_configured': return t('technicalIdentities.processor.reasons.processor_not_configured')
    case 'processor_configuration_invalid': return t('technicalIdentities.processor.reasons.processor_configuration_invalid')
    case 'processor_configuration_mismatch': return t('technicalIdentities.processor.reasons.processor_configuration_mismatch')
    case 'processor_identity_invalid': return t('technicalIdentities.processor.reasons.processor_identity_invalid')
    case 'processor_identity_audit_unconfirmed': return t('technicalIdentities.processor.reasons.processor_identity_audit_unconfirmed')
    case 'processing_grant_audit_unconfirmed': return t('technicalIdentities.processor.reasons.processing_grant_audit_unconfirmed')
    case 'processor_grant_store_unavailable': return t('technicalIdentities.processor.reasons.processor_grant_store_unavailable')
    case 'processing_grant_unavailable': return t('technicalIdentities.processor.reasons.processing_grant_unavailable')
    case 'processor_dependencies_unavailable': return t('technicalIdentities.processor.reasons.processor_dependencies_unavailable')
    case 'worker_composition_invalid': return t('technicalIdentities.processor.reasons.worker_composition_invalid')
    case 'worker_not_started': return t('technicalIdentities.processor.reasons.worker_not_started')
    case 'restart_required': return t('technicalIdentities.processor.reasons.restart_required')
    case 'run_engine_unavailable': return t('technicalIdentities.processor.reasons.run_engine_unavailable')
    case '': return t('technicalIdentities.processor.reasons.ready')
    default: return t('technicalIdentities.processor.reasons.unknown')
  }
}
function principalID(grant: ProcessorGrant) { return grant.principal?.ID ?? grant.principal?.id ?? '—' }
function grantClusterID(grant: ProcessorGrant) { return grant.targets?.ClusterIDs?.[0] ?? grant.targets?.clusterIds?.[0] ?? '' }
function clusterName(id: string) { return localClusters.value.find(x => x.id === id)?.displayName ?? (id || '—') }
function grantState(grant: ProcessorGrant) {
  if (grant.state === 'active' && Date.parse(grant.expiresAt) <= Date.now()) return t('technicalIdentities.processor.expired')
  return grant.state === 'active' || grant.state === 'revoked' ? stateLabel(grant.state) : grant.state
}
async function reload() {
  loading.value = true
  error.value = ''
  try {
    await loadClusters()
    provisioning.value = await callApp('GetDesktopAutonomousProvisioning') as unknown as ProvisioningState
    if (!selectedProcessorId.value || !processorIdentities.value.some(x => x.id === selectedProcessorId.value)) {
      selectedProcessorId.value = provisioning.value.activeProcessorPrincipalId ||
        provisioning.value.configuredProcessorPrincipalId || processorIdentities.value.find(x => x.state === 'active')?.id || ''
    }
  } catch (e) {
    error.value = errorText(e)
  } finally {
    loading.value = false
  }
}
async function createProcessor() {
  busy.value = true
  try {
    const item = await callApp('CreateDesktopTriggerProcessorPrincipal', crypto.randomUUID()) as unknown as ProcessorIdentity
    selectedProcessorId.value = item.id
    notifications.notifySuccess(t('technicalIdentities.processor.created'))
    await reload()
  } catch (e) { notifications.notifyError(errorText(e)) }
  finally { busy.value = false }
}
async function configureProcessor() {
  if (!selectedActive.value) return
  busy.value = true
  try {
    await callApp('SetDesktopTriggerProcessorPrincipal', selectedProcessorId.value)
    notifications.notifySuccess(t('technicalIdentities.processor.configuredToast'))
    await reload()
  } catch (e) { notifications.notifyError(errorText(e)) }
  finally { busy.value = false }
}
async function clearProcessor() {
  if (!(await askConfirm(t('technicalIdentities.processor.confirmClear')))) return
  busy.value = true
  try {
    await callApp('SetDesktopTriggerProcessorPrincipal', '')
    notifications.notifySuccess(t('technicalIdentities.processor.cleared'))
    await reload()
  } catch (e) { notifications.notifyError(errorText(e)) }
  finally { busy.value = false }
}
async function createGrant() {
  if (!selectedActive.value || !grantCluster.value || !grantExpiry.value) return
  busy.value = true
  try {
    await callApp('CreateDesktopTriggerProcessingGrant', selectedProcessorId.value, grantCluster.value,
      new Date(grantExpiry.value).toISOString(), crypto.randomUUID())
    notifications.notifySuccess(t('technicalIdentities.processor.grantCreated'))
    await reload()
  } catch (e) { notifications.notifyError(errorText(e)) }
  finally { busy.value = false }
}
async function revokeGrant(grant: ProcessorGrant) {
  if (!(await askConfirm(t('technicalIdentities.processor.confirmRevokeGrant')))) return
  busy.value = true
  try {
    await callApp('RevokeDesktopTriggerProcessingGrant', grant.id, grant.revision, crypto.randomUUID())
    notifications.notifySuccess(t('technicalIdentities.processor.grantRevoked'))
    await reload()
  } catch (e) { notifications.notifyError(errorText(e)) }
  finally { busy.value = false }
}
async function revokeProcessor(item: ProcessorIdentity) {
  if (!(await askConfirm(t('technicalIdentities.processor.confirmRevokeIdentity')))) return
  busy.value = true
  try {
    await callApp('RevokeDesktopTriggerProcessorPrincipal', item.id, item.revision, crypto.randomUUID())
    notifications.notifySuccess(t('technicalIdentities.processor.identityRevoked'))
    await reload()
  } catch (e) { notifications.notifyError(errorText(e)) }
  finally { busy.value = false }
}
onMounted(async () => {
  try {
    const caps = await callApp('GetCapabilities') as unknown as { fileDialog?: boolean }
    desktop.value = !!caps?.fileDialog
    if (desktop.value) await reload()
  } catch (e) { error.value = errorText(e) }
})
</script>

<style scoped>
.processor-panel { margin: 20px 0 28px; padding: 18px; border: 1px solid var(--border); border-radius: 10px; }
.processor-head { display: flex; align-items: flex-start; justify-content: space-between; gap: 16px; }
.processor-head h3, .processor-grants h4 { margin: 0; }
.processor-status { margin: 16px 0; padding: 12px; background: var(--surface-subtle); border-radius: 8px; }
.processor-status p { margin: 5px 0; overflow-wrap: anywhere; }
.processor-warning { color: var(--warning); font-weight: 600; }
.processor-actions { display: flex; flex-wrap: wrap; gap: 10px; margin: 16px 0; align-items: center; }
.processor-actions select { min-width: 220px; flex: 1; }
.processor-actions input { min-width: 210px; }
.processor-grants { margin-top: 20px; padding-top: 16px; border-top: 1px solid var(--border); }
.processor-grants h4 { font-size: 14px; }
.identity-table { width: 100%; border-collapse: collapse; margin: 16px 0; }
.identity-table th, .identity-table td { padding: 10px 12px; border-bottom: 1px solid var(--border); text-align: left; }
.identity-table th { color: var(--text-muted); font-weight: 600; font-size: 12px; }
@media (max-width: 760px) { .processor-head, .processor-actions { flex-direction: column; align-items: stretch; } }
</style>
