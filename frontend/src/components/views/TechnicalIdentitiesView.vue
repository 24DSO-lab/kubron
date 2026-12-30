<!-- Copyright 2026 The Kubron Authors -->
<!-- SPDX-License-Identifier: Apache-2.0 -->
<template>
  <div class="identity-admin" :aria-busy="loading">
    <header class="identity-head">
      <div>
        <h2>{{ t('technicalIdentities.title') }}</h2>
        <p class="identity-sub">{{ t('technicalIdentities.subtitle') }}</p>
      </div>
      <button v-if="selectedOwner" class="btn" type="button" @click="openCreate">
        {{ t('technicalIdentities.create') }}
      </button>
    </header>

    <DesktopProcessorProvisioningPanel />

    <p v-if="loadError" class="form-error" role="alert">{{ loadError }}</p>

    <label v-if="owners.length" class="identity-scope">
      <span>{{ t('technicalIdentities.ownerScope') }}</span>
      <select class="form-input" :value="selectedOwnerKey" @change="selectOwner(($event.target as HTMLSelectElement).value)">
        <option v-for="owner in owners" :key="ownerKey(owner)" :value="ownerKey(owner)">
          {{ ownerLabel(owner) }}
        </option>
      </select>
    </label>

    <p v-if="!loading && !owners.length && !loadError" class="muted">{{ t('technicalIdentities.noScopes') }}</p>

    <table v-if="identities.length" class="identity-table">
      <thead>
        <tr>
          <th>{{ t('technicalIdentities.columns.name') }}</th>
          <th>{{ t('technicalIdentities.columns.kind') }}</th>
          <th>{{ t('technicalIdentities.columns.role') }}</th>
          <th>{{ t('technicalIdentities.columns.state') }}</th>
          <th>{{ t('technicalIdentities.columns.revision') }}</th>
          <th class="col-actions">{{ t('technicalIdentities.columns.actions') }}</th>
        </tr>
      </thead>
      <tbody>
        <tr v-for="item in identities" :key="item.id" :class="{ selected: selected?.id === item.id }">
          <td><button class="identity-name" type="button" @click="selectIdentity(item)">{{ item.displayName }}</button></td>
          <td>{{ kindLabel(item.kind) }}</td>
          <td><span class="badge" :class="{ 'badge-warn': roleKey(item) === 'processor' }">{{ t(`technicalIdentities.role.${roleKey(item)}`) }}</span></td>
          <td><span class="badge" :class="stateClass(item.state)">{{ stateLabel(item.state) }}</span></td>
          <td>{{ item.revision }}</td>
          <td class="col-actions">
            <template v-if="processorProvisioningLoaded && !isProcessorIdentity(item)">
              <button class="btn btn-sm btn-secondary" type="button" :disabled="busyId === item.id" @click="openRename(item)">
                {{ t('common.edit') }}
              </button>
              <button v-if="item.state === 'active'" class="btn btn-sm btn-secondary" type="button"
                :disabled="busyId === item.id" @click="transition(item, 'suspend')">
                {{ t('technicalIdentities.suspend') }}
              </button>
              <button v-else-if="item.state === 'suspended'" class="btn btn-sm btn-secondary" type="button"
                :disabled="busyId === item.id" @click="transition(item, 'resume')">
                {{ t('technicalIdentities.resume') }}
              </button>
              <button v-if="item.state !== 'revoked'" class="btn btn-sm btn-danger" type="button"
                :disabled="busyId === item.id" @click="transition(item, 'revoke')">
                {{ t('technicalIdentities.revoke') }}
              </button>
            </template>
          </td>
        </tr>
      </tbody>
    </table>
    <p v-else-if="!loading && selectedOwner && !loadError" class="muted">{{ t('technicalIdentities.empty') }}</p>

    <section v-if="selected" class="identity-role" :class="{ 'identity-role-processor': selectedIsProcessor }">
      <strong>{{ t(`technicalIdentities.role.${selectedRole}`) }}</strong>
      <p v-if="selectedIsProcessor" class="identity-sub">{{ t('technicalIdentities.processorManagedHint') }}</p>
      <p v-else-if="selectedIsSource" class="identity-sub">{{ t('technicalIdentities.sourceIdentityHint') }}</p>
    </section>
    <section v-if="selected && !selectedIsProcessor" class="identity-bindings">
      <header class="identity-bindings-head">
        <div>
          <h3>{{ t('technicalIdentities.bindingsTitle', { name: selected.displayName }) }}</h3>
          <p class="identity-sub">{{ t('technicalIdentities.bindingsHint') }}</p>
        </div>
      </header>
      <div class="identity-assign">
        <select v-model="clusterToAssign" class="form-input" :aria-label="t('technicalIdentities.cluster')">
          <option value="">{{ t('technicalIdentities.chooseCluster') }}</option>
          <option v-for="cluster in eligibleClusters" :key="cluster.id" :value="cluster.id">{{ cluster.displayName }}</option>
        </select>
        <button class="btn" type="button" :disabled="!clusterToAssign || assigning" @click="assignCluster">
          {{ assigning ? t('common.loading') : t('technicalIdentities.assignCluster') }}
        </button>
      </div>
      <table v-if="bindings.length" class="identity-table">
        <thead>
          <tr>
            <th>{{ t('technicalIdentities.cluster') }}</th>
            <th>{{ t('technicalIdentities.columns.state') }}</th>
            <th>{{ t('technicalIdentities.columns.revision') }}</th>
            <th class="col-actions">{{ t('technicalIdentities.columns.actions') }}</th>
          </tr>
        </thead>
        <tbody>
          <tr v-for="binding in bindings" :key="binding.id">
            <td>{{ clusterName(binding.clusterId) }}</td>
            <td><span class="badge" :class="stateClass(binding.state)">{{ bindingStateLabel(binding.state) }}</span></td>
            <td>{{ binding.revision }}</td>
            <td class="col-actions">
              <button v-if="binding.state !== 'revoked'" class="btn btn-sm btn-danger" type="button"
                :disabled="busyId === binding.id" @click="revokeBinding(binding)">
                {{ t('technicalIdentities.revokeBinding') }}
              </button>
            </td>
          </tr>
        </tbody>
      </table>
      <p v-else-if="!bindingsLoading" class="muted">{{ t('technicalIdentities.noBindings') }}</p>

      <CredentialProvisioningPanel v-if="selected && selectedIsSource && isDesktop" :principal="identityRef(selected)" :bindings="bindings" @changed="loadBindings" />

      <section v-if="isDesktop && selectedIsSource" class="identity-grants">
        <h3>{{ t('technicalIdentities.sourceGrantsTitle') }}</h3>
        <p class="identity-sub">{{ t('technicalIdentities.sourceGrantsHint') }}</p>
        <div class="identity-assign">
          <select v-model="grantCluster" class="form-input" :aria-label="t('technicalIdentities.cluster')">
            <option value="">{{ t('technicalIdentities.chooseCluster') }}</option>
            <option v-for="cluster in eligibleClusters" :key="cluster.id" :value="cluster.id">{{ cluster.displayName }}</option>
          </select>
          <input v-model="grantExpiry" class="form-input" type="datetime-local" />
          <button class="btn" type="button" :disabled="!grantCluster || grantBusy || !selected"
                  :title="grantDisabledReason || undefined" @click="createSourceGrant">
            {{ t('technicalIdentities.createScaleGrant') }}
          </button>
        </div>
        <table v-if="grants.length" class="identity-table">
          <thead><tr><th>{{ t('technicalIdentities.action') }}</th><th>{{ t('technicalIdentities.cluster') }}</th><th>{{ t('technicalIdentities.columns.state') }}</th><th>{{ t('technicalIdentities.columns.revision') }}</th><th>{{ t('technicalIdentities.expires') }}</th><th></th></tr></thead>
          <tbody><tr v-for="grant in grants" :key="grant.id">
            <td>{{ t('technicalIdentities.actionScale') }}</td><td>{{ clusterName(grant.targets?.ClusterIDs?.[0] || grant.targets?.clusterIds?.[0] || '') }}</td>
            <td>{{ grantState(grant) }}</td><td>{{ grant.revision }}</td><td>{{ grant.expiresAt }}</td>
            <td><button class="btn btn-sm btn-danger" type="button" :disabled="grantBusy || grant.state === 'revoked'" @click="revokeSourceGrant(grant)">{{ t('technicalIdentities.revokeGrant') }}</button></td>
          </tr></tbody>
        </table>
        <p v-else-if="!grantsLoading" class="muted">{{ t('technicalIdentities.noGrants') }}</p>
      </section>

      <section v-if="isDesktop && selectedIsSource" class="identity-grants">
        <h3>{{ t('technicalIdentities.localOperateTitle') }}</h3>
        <p class="identity-sub">{{ t('technicalIdentities.localOperateHint') }}</p>
        <div class="identity-assign">
          <select v-model="localPermissionCluster" class="form-input" :aria-label="t('technicalIdentities.cluster')">
            <option value="">{{ t('technicalIdentities.chooseCluster') }}</option>
            <option v-for="cluster in eligibleClusters" :key="cluster.id" :value="cluster.id">{{ cluster.displayName }}</option>
          </select>
          <input v-model="localPermissionExpiry" class="form-input" type="datetime-local" />
          <button class="btn" type="button" :disabled="!localPermissionCluster || localPermissionBusy" @click="createLocalOperate">
            {{ t('technicalIdentities.createLocalOperate') }}
          </button>
        </div>
        <table v-if="localPermissions.length" class="identity-table">
          <thead><tr><th>{{ t('technicalIdentities.cluster') }}</th><th>{{ t('technicalIdentities.permission') }}</th><th>{{ t('technicalIdentities.columns.state') }}</th><th>{{ t('technicalIdentities.columns.revision') }}</th><th>{{ t('technicalIdentities.expires') }}</th><th></th></tr></thead>
          <tbody><tr v-for="grant in localPermissions" :key="grant.id">
            <td>{{ clusterName(grant.clusterId) }}</td><td>{{ grant.permission }}</td><td>{{ grantState(grant) }}</td><td>{{ grant.revision }}</td><td>{{ grant.expiresAt }}</td>
            <td><button class="btn btn-sm btn-danger" type="button" :disabled="localPermissionBusy || grant.state === 'revoked'" @click="revokeLocalOperate(grant)">{{ t('technicalIdentities.revokeGrant') }}</button></td>
          </tr></tbody>
        </table>
        <p v-else-if="!localPermissionsLoading" class="muted">{{ t('technicalIdentities.noLocalOperate') }}</p>
      </section>
    </section>

    <div v-if="dialog" class="dlg-overlay" @click.self="closeDialog">
      <form class="dlg" autocomplete="off" @submit.prevent="submitDialog">
        <h3>{{ dialog === 'create' ? t('technicalIdentities.createTitle') : t('technicalIdentities.renameTitle') }}</h3>
        <label class="auth-field">
          <span>{{ t('technicalIdentities.columns.name') }}</span>
          <input ref="firstInput" v-model="displayName" maxlength="128" :disabled="saving" required @input="pendingDialogMutationID = ''" />
        </label>
        <p v-if="dialogError" class="auth-error" role="alert">{{ dialogError }}</p>
        <div class="auth-actions">
          <button class="auth-link" type="button" :disabled="saving" @click="closeDialog">{{ t('common.cancel') }}</button>
          <button class="auth-submit" type="submit" :disabled="saving || !displayName.trim()">
            {{ saving ? t('common.loading') : t('common.save') }}
          </button>
        </div>
      </form>
    </div>
  </div>
</template>

<script lang="ts" setup>
import { computed, nextTick, onMounted, ref } from 'vue'
import { useI18n } from 'vue-i18n'
import { callApp } from '../../platform/api'
import { askConfirm } from '../../resources/confirm'
import { errorText } from '../../composables/errorText'
import { useNotifications } from '../../composables/useNotifications'
import { useClusters } from '../../composables/useClusters'
import { useCapabilities } from '../../composables/useCapabilities'
import CredentialProvisioningPanel from '../credential/CredentialProvisioningPanel.vue'
import DesktopProcessorProvisioningPanel from '../credential/DesktopProcessorProvisioningPanel.vue'
import type { ClusterStatus } from '../../types'
import { isDesktopProcessorIdentity, isDesktopSourceIdentity, technicalIdentityRole } from './technicalIdentityRole'

interface OwnerScope {
  kind: 'organization' | 'team'
  orgId: string
  teamId?: string
}
interface TechnicalIdentity {
  kind: 'team' | 'service'
  id: string
  orgId: string
  teamId?: string
  displayName: string
  state: 'active' | 'suspended' | 'revoked'
  revision: number
}
interface TechnicalIdentityRef {
  Kind: string
  ID: string
  OrgID: string
  TeamID: string
}
interface Binding {
  id: string
  clusterId: string
  state: 'pending' | 'active' | 'revoked'
  revision: number
}
interface SourceGrant {
  id: string
  actions: Array<{ OperationID?: string; ActionID?: string; operationId?: string; actionId?: string }>
  targets: { ClusterIDs?: string[]; clusterIds?: string[] }
  state: string
  revision: number
  expiresAt: string
}
interface LocalPermissionGrant {
  id: string
  clusterId: string
  permission: string
  state: string
  revision: number
  expiresAt: string
}

const { t } = useI18n()
const notifications = useNotifications()
const { clusters, loadClusters } = useClusters()
const { capabilities, loaded: capabilitiesLoaded, loadCapabilities } = useCapabilities()
const isDesktop = computed(() => capabilitiesLoaded.value && capabilities.value.fileDialog)
const owners = ref<OwnerScope[]>([])
const selectedOwnerKey = ref('')
const identities = ref<TechnicalIdentity[]>([])
const selected = ref<TechnicalIdentity | null>(null)
const bindings = ref<Binding[]>([])
const grants = ref<SourceGrant[]>([])
const localPermissions = ref<LocalPermissionGrant[]>([])
const processorIdentityIDs = ref<ReadonlySet<string>>(new Set())
const processorProvisioningLoaded = ref(false)
const grantsLoading = ref(false)
const localPermissionsLoading = ref(false)
const grantBusy = ref(false)
const localPermissionBusy = ref(false)
const grantCluster = ref('')
const localPermissionCluster = ref('')
const grantExpiry = ref(defaultGrantExpiry())
const localPermissionExpiry = ref(defaultLocalPermissionExpiry())
const loading = ref(true)
const bindingsLoading = ref(false)
const loadError = ref('')
const busyId = ref('')
const assigning = ref(false)
const clusterToAssign = ref('')
const dialog = ref<'' | 'create' | 'rename'>('')
const displayName = ref('')
const target = ref<TechnicalIdentity | null>(null)
const saving = ref(false)
const dialogError = ref('')
const firstInput = ref<HTMLInputElement | null>(null)
const pendingDialogMutationID = ref('')
const pendingMutationIDs = new Map<string, string>()

function mutationID(key: string): string {
  let id = pendingMutationIDs.get(key)
  if (!id) {
    id = crypto.randomUUID()
    pendingMutationIDs.set(key, id)
  }
  return id
}

function clearMutationID(key: string) {
  pendingMutationIDs.delete(key)
}

const selectedOwner = computed(() => owners.value.find(x => ownerKey(x) === selectedOwnerKey.value) ?? null)
const selectedIsProcessor = computed(() => selected.value ? isProcessorIdentity(selected.value) : false)
const selectedIsSource = computed(() => selected.value ? isSourceIdentity(selected.value) : false)
const selectedRole = computed(() => selected.value ? roleKey(selected.value) : 'service')
const eligibleClusters = computed(() => {
  const owner = selectedOwner.value
  if (!owner) return []
  return clusters.value.filter((c: ClusterStatus) => owner.kind === 'team' ? c.teamId === owner.teamId : !c.teamId)
})

function isProcessorIdentity(item: TechnicalIdentity) {
  return isDesktop.value && processorProvisioningLoaded.value &&
    isDesktopProcessorIdentity(item, processorIdentityIDs.value)
}
function isSourceIdentity(item: TechnicalIdentity) {
  return isDesktop.value && processorProvisioningLoaded.value &&
    isDesktopSourceIdentity(item, processorIdentityIDs.value)
}
function roleKey(item: TechnicalIdentity) {
  if (!isDesktop.value || !processorProvisioningLoaded.value) return item.kind === 'team' ? 'team' : 'service'
  return technicalIdentityRole(item, processorIdentityIDs.value)
}
function ownerKey(owner: OwnerScope) { return owner.kind === 'team' ? `team:${owner.teamId}` : `organization:${owner.orgId}` }
function ownerLabel(owner: OwnerScope) { return owner.kind === 'team' ? t('technicalIdentities.teamScope', { id: owner.teamId }) : t('technicalIdentities.organizationScope') }
function kindLabel(kind: string) { return kind === 'team' ? t('technicalIdentities.kind.team') : t('technicalIdentities.kind.service') }
function stateLabel(state: string) {
  switch (state) {
    case 'active': return t('technicalIdentities.state.active')
    case 'suspended': return t('technicalIdentities.state.suspended')
    default: return t('technicalIdentities.state.revoked')
  }
}
function bindingStateLabel(state: string) {
  switch (state) {
    case 'pending': return t('technicalIdentities.bindingState.pending')
    case 'active': return t('technicalIdentities.bindingState.active')
    default: return t('technicalIdentities.bindingState.revoked')
  }
}
function stateClass(state: string) { return state === 'active' ? 'badge-ok' : state === 'revoked' ? 'badge-off' : 'badge-warn' }
function ownerArg(owner: OwnerScope) {
  return { Kind: owner.kind, OrgID: owner.orgId, TeamID: owner.teamId ?? '' }
}
function identityRef(item: TechnicalIdentity): TechnicalIdentityRef {
  return { Kind: item.kind, ID: item.id, OrgID: item.orgId, TeamID: item.teamId ?? '' }
}
function clusterName(id: string) { return clusters.value.find(c => c.id === id)?.displayName ?? id }
function defaultGrantExpiry() {
  const d = new Date(Date.now() + 30 * 24 * 60 * 60 * 1000)
  d.setMinutes(d.getMinutes() - d.getTimezoneOffset())
  return d.toISOString().slice(0, 16)
}
function defaultLocalPermissionExpiry() {
  const d = new Date(Date.now() + 60 * 60 * 1000)
  d.setMinutes(d.getMinutes() - d.getTimezoneOffset())
  return d.toISOString().slice(0, 16)
}
function grantState(item: { state: string; expiresAt: string }) {
  return item.state === 'active' && Date.parse(item.expiresAt) <= Date.now() ? 'expired' : item.state
}
const grantDisabledReason = computed(() => {
  if (!selected.value) return t('technicalIdentities.errors.noSourceSelected')
  if (!grantCluster.value) return t('technicalIdentities.errors.noClusterSelected')
  if (grantBusy.value) return t('technicalIdentities.errors.grantBusy')
  return ''
})

async function reload() {
  loading.value = true
  loadError.value = ''
  try {
    await loadCapabilities()
    processorProvisioningLoaded.value = false
    if (isDesktop.value) {
      try {
        const provisioning = await callApp('GetDesktopAutonomousProvisioning') as unknown as { processorIdentities?: Array<{ id: string }> }
        processorIdentityIDs.value = new Set((provisioning.processorIdentities ?? []).map(item => item.id))
        processorProvisioningLoaded.value = true
      } catch {
        // Keep the identity list readable, but hide generic mutation and Source controls
        // until the reserved Processor identities can be classified authoritatively.
        processorIdentityIDs.value = new Set()
      }
    } else {
      processorIdentityIDs.value = new Set()
      processorProvisioningLoaded.value = true
    }
    owners.value = (await callApp('ListTechnicalIdentityOwnerScopes') ?? []) as OwnerScope[]
    if (!owners.value.some(x => ownerKey(x) === selectedOwnerKey.value)) selectedOwnerKey.value = owners.value[0] ? ownerKey(owners.value[0]) : ''
    await Promise.all([loadClusters(), loadIdentities()])
  } catch (e) {
    loadError.value = errorText(e)
  } finally {
    loading.value = false
  }
}

async function selectOwner(key: string) {
  selectedOwnerKey.value = key
  selected.value = null
  bindings.value = []
  await loadIdentities()
}

async function loadIdentities() {
  const owner = selectedOwner.value
  if (!owner) { identities.value = []; return }
  try {
    identities.value = ((await callApp('ListTechnicalIdentities', ownerArg(owner)) ?? []) as TechnicalIdentity[])
      .filter(x => isDesktop.value || x.displayName !== 'Kubron Desktop Trigger Processor')
    if (selected.value) {
      selected.value = identities.value.find(x => x.id === selected.value?.id) ?? null
      if (selected.value) await loadBindings()
    }
  } catch (e) {
    loadError.value = errorText(e)
  }
}

async function selectIdentity(item: TechnicalIdentity) {
  selected.value = item
  clusterToAssign.value = ''
  grantCluster.value = ''
  localPermissionCluster.value = ''
  await Promise.all([loadBindings(), loadSourceGrants(), loadLocalPermissions()])
}

async function loadSourceGrants() {
  if (!selected.value || !isDesktop.value || !isSourceIdentity(selected.value)) { grants.value = []; return }
  grantsLoading.value = true
  try {
    grants.value = (await callApp('ListTechnicalIdentityGrants', identityRef(selected.value)) ?? []) as SourceGrant[]
  } catch (e) {
    loadError.value = errorText(e)
  } finally {
    grantsLoading.value = false
  }
}

async function loadLocalPermissions() {
  if (!isDesktop.value || !selected.value || !isSourceIdentity(selected.value)) {
    localPermissions.value = []
    return
  }
  localPermissionsLoading.value = true
  try {
    localPermissions.value = (await callApp('ListDesktopLocalPermissionGrants', selected.value.id) ?? []) as LocalPermissionGrant[]
  } catch (e) {
    loadError.value = errorText(e)
  } finally {
    localPermissionsLoading.value = false
  }
}

async function createSourceGrant() {
  if (!selected.value) {
    notifications.notifyError(t('technicalIdentities.errors.noSourceSelected'))
    return
  }
  if (!grantCluster.value) {
    notifications.notifyError(t('technicalIdentities.errors.noClusterSelected'))
    return
  }
  const expiry = new Date(grantExpiry.value)
  if (Number.isNaN(expiry.getTime())) {
    notifications.notifyError(t('technicalIdentities.errors.invalidExpiry'))
    return
  }
  grantBusy.value = true
  let created = false
  try {
    await callApp('CreateDesktopSourceScaleGrant', selected.value.id, grantCluster.value,
      expiry.toISOString(), crypto.randomUUID())
    created = true
    notifications.notifySuccess(t('technicalIdentities.toast.scaleGrantCreated'))
  } catch (e) {
    notifications.notifyError(errorText(e))
  } finally {
    grantBusy.value = false
  }
  if (created) {
    try {
      await loadSourceGrants()
    } catch (e) {
      // Успешное создание не считается неудачей из-за ошибки обновления списка.
      notifications.notifyError(t('technicalIdentities.errors.grantCreatedListFailed'))
    }
  }
}

async function revokeSourceGrant(grant: SourceGrant) {
  if (!(await askConfirm(t('technicalIdentities.confirmRevokeGrant')))) return
  grantBusy.value = true
  try {
    await callApp('RevokeTechnicalIdentityGrant', grant.id, grant.revision, crypto.randomUUID())
    await loadSourceGrants()
  } catch (e) {
    notifications.notifyError(errorText(e))
  } finally {
    grantBusy.value = false
  }
}

async function createLocalOperate() {
  if (!selected.value || !localPermissionCluster.value) return
  localPermissionBusy.value = true
  try {
    await callApp('CreateDesktopLocalPermissionGrant', selected.value.id, localPermissionCluster.value,
      new Date(localPermissionExpiry.value).toISOString(), crypto.randomUUID())
    await loadLocalPermissions()
  } catch (e) {
    notifications.notifyError(errorText(e))
  } finally {
    localPermissionBusy.value = false
  }
}

async function revokeLocalOperate(grant: LocalPermissionGrant) {
  const principal = selected.value
  if (!principal || !(await askConfirm(t('technicalIdentities.confirmRevokeLocalOperate')))) return
  localPermissionBusy.value = true
  try {
    await callApp('RevokeDesktopLocalPermissionGrant', principal.id, grant.id, grant.revision, crypto.randomUUID())
    await loadLocalPermissions()
  } catch (e) {
    notifications.notifyError(errorText(e))
  } finally {
    localPermissionBusy.value = false
  }
}

async function loadBindings() {
  if (!selected.value || isProcessorIdentity(selected.value)) { bindings.value = []; return }
  bindingsLoading.value = true
  try {
    bindings.value = (await callApp('ListTechnicalIdentityBindings', identityRef(selected.value)) ?? []) as Binding[]
  } catch (e) {
    loadError.value = errorText(e)
  } finally {
    bindingsLoading.value = false
  }
}

async function openCreate() {
  dialog.value = 'create'
  target.value = null
  displayName.value = ''
  dialogError.value = ''
  pendingDialogMutationID.value = ''
  await nextTick()
  firstInput.value?.focus()
}

async function openRename(item: TechnicalIdentity) {
  dialog.value = 'rename'
  target.value = item
  displayName.value = item.displayName
  dialogError.value = ''
  pendingDialogMutationID.value = ''
  await nextTick()
  firstInput.value?.focus()
}

function closeDialog() {
  if (saving.value) return
  dialog.value = ''
  target.value = null
}

async function submitDialog() {
  const owner = selectedOwner.value
  if (!owner) return
  saving.value = true
  dialogError.value = ''
  try {
    const mutation = pendingDialogMutationID.value || (pendingDialogMutationID.value = crypto.randomUUID())
    if (dialog.value === 'create') {
      const kind = owner.kind === 'team' ? 'team' : 'service'
      await callApp('CreateTechnicalIdentity', kind, owner.orgId, owner.teamId ?? '', displayName.value.trim(), mutation)
      notifications.notifySuccess(t('technicalIdentities.toast.created'))
    } else if (target.value) {
      await callApp('UpdateTechnicalIdentityDisplayName', identityRef(target.value), target.value.revision, displayName.value.trim(), mutation)
      notifications.notifySuccess(t('technicalIdentities.toast.updated'))
    }
    pendingDialogMutationID.value = ''
    dialog.value = ''
    target.value = null
    await loadIdentities()
  } catch (e) {
    dialogError.value = errorText(e)
  } finally {
    saving.value = false
  }
}

async function transition(item: TechnicalIdentity, action: 'suspend' | 'resume' | 'revoke') {
  if (action === 'revoke' && !(await askConfirm(t('technicalIdentities.confirmRevoke', { name: item.displayName })))) return
  busyId.value = item.id
  try {
    const method = action === 'suspend' ? 'SuspendTechnicalIdentity' : action === 'resume' ? 'ResumeTechnicalIdentity' : 'RevokeTechnicalIdentity'
    const key = `identity:${item.kind}:${item.id}:${action}:${item.revision}`
    await callApp(method, identityRef(item), item.revision, mutationID(key))
    clearMutationID(key)
    const toastKey = action === 'suspend' ? 'suspended' : action === 'resume' ? 'resumed' : 'revoked'
    notifications.notifySuccess(t(`technicalIdentities.toast.${toastKey}`))
    await loadIdentities()
  } catch (e) {
    notifications.notifyError(errorText(e))
  } finally {
    busyId.value = ''
  }
}

async function assignCluster() {
  if (!selected.value || !clusterToAssign.value) return
  assigning.value = true
  try {
    const key = `binding-assign:${selected.value.kind}:${selected.value.id}:${clusterToAssign.value}`
    await callApp('AssignTechnicalIdentityCredentialBinding', identityRef(selected.value), clusterToAssign.value, mutationID(key))
    clearMutationID(key)
    notifications.notifySuccess(t('technicalIdentities.toast.assigned'))
    clusterToAssign.value = ''
    await loadBindings()
  } catch (e) {
    notifications.notifyError(errorText(e))
  } finally {
    assigning.value = false
  }
}

async function revokeBinding(binding: Binding) {
  if (!selected.value || !(await askConfirm(t('technicalIdentities.confirmRevokeBinding', { cluster: clusterName(binding.clusterId) })))) return
  busyId.value = binding.id
  try {
    const key = `binding-revoke:${selected.value.kind}:${selected.value.id}:${binding.clusterId}:${binding.revision}`
    await callApp('RevokeTechnicalIdentityCredentialBinding', identityRef(selected.value), binding.clusterId, binding.revision, mutationID(key))
    clearMutationID(key)
    notifications.notifySuccess(t('technicalIdentities.toast.bindingRevoked'))
    await loadBindings()
  } catch (e) {
    notifications.notifyError(errorText(e))
  } finally {
    busyId.value = ''
  }
}

onMounted(reload)
</script>

<style scoped>
.identity-admin { padding: 8px 0 32px; }
.identity-head, .identity-bindings-head { display: flex; align-items: flex-start; justify-content: space-between; gap: 16px; }
.identity-head h2, .identity-bindings h3 { margin: 0; }
.identity-sub { color: var(--text-muted); margin: 6px 0 0; font-size: 13px; }
.identity-scope { display: flex; align-items: center; gap: 12px; margin: 20px 0; max-width: 520px; }
.identity-scope span { color: var(--text-muted); white-space: nowrap; }
.identity-scope select { min-width: 240px; }
.identity-table { width: 100%; border-collapse: collapse; margin: 16px 0; }
.identity-table th, .identity-table td { padding: 10px 12px; border-bottom: 1px solid var(--border); text-align: left; }
.identity-table th { color: var(--text-muted); font-weight: 600; font-size: 12px; }
.identity-table tr.selected { background: var(--surface-subtle); }
.identity-name { padding: 0; border: 0; background: none; color: var(--text); font: inherit; font-weight: 600; cursor: pointer; }
.identity-role { margin: 18px 0 0; padding: 12px 14px; border: 1px solid var(--border); border-radius: 8px; }
.identity-role p { margin-bottom: 0; }
.identity-role-processor { border-color: var(--warning); }
.identity-bindings { margin-top: 28px; padding-top: 20px; border-top: 1px solid var(--border); }
.identity-grants { margin-top: 24px; padding-top: 18px; border-top: 1px dashed var(--border); }
.identity-grants h3 { margin: 0 0 6px; font-size: 14px; }
.identity-assign { display: flex; gap: 10px; margin: 16px 0; max-width: 640px; }
.identity-assign select { flex: 1; }
.col-actions { white-space: nowrap; }
@media (max-width: 760px) {
  .identity-table { display: block; overflow-x: auto; }
  .identity-head, .identity-assign { flex-direction: column; align-items: stretch; }
  .identity-scope { align-items: stretch; flex-direction: column; }
}
</style>
