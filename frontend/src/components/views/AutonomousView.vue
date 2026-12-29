<!-- Copyright 2026 The Kubron Authors -->
<!-- SPDX-License-Identifier: Apache-2.0 -->
<template>
  <div class="autonomous-view">
    <header class="autonomous-header">
      <div>
        <h2>{{ t('autonomous.title') }}</h2>
        <p class="muted">{{ t('autonomous.subtitle') }}</p>
      </div>
      <button class="btn btn-secondary" type="button" :disabled="loading" @click="refresh">
        {{ t('autonomous.refresh') }}
      </button>
    </header>

    <p v-if="error" class="notice notice-bad" role="alert">{{ error }}</p>
    <p v-if="notice" class="notice notice-pending" role="status">{{ notice }}</p>

    <nav class="autonomous-tabs" :aria-label="t('autonomous.sections')">
      <button v-for="item in tabs" :key="item.id" type="button"
        :class="['btn', tab === item.id ? 'btn-primary' : 'btn-secondary']"
        :aria-current="tab === item.id ? 'page' : undefined" @click="selectTab(item.id)">
        {{ t(item.label) }}
      </button>
    </nav>

    <section v-if="tab === 'overview'" class="panel">
      <h3>{{ t('autonomous.overview.title') }}</h3>
      <p class="hint">{{ t('autonomous.overview.explanation') }}</p>
      <label class="autonomous-field">
        <span>{{ t('autonomous.owner') }}</span>
        <select v-model="selectedOwnerKey" class="form-input" :disabled="loading || !owners.length" @change="ownerChanged">
          <option v-for="owner in owners" :key="ownerKey(owner)" :value="ownerKey(owner)">{{ ownerLabel(owner) }}</option>
        </select>
      </label>
      <p v-if="!owners.length && !loading" class="hint">{{ t('autonomous.noOwnerScopes') }}</p>
      <div v-if="configuration" class="autonomous-summary">
        <div class="autonomous-stat"><strong>{{ configuration.policies.length }}</strong><span>{{ t('autonomous.overview.policies') }}</span></div>
        <div class="autonomous-stat"><strong>{{ configuration.profiles.length }}</strong><span>{{ t('autonomous.overview.profiles') }}</span></div>
        <div class="autonomous-stat"><strong>{{ configuration.bindings.length }}</strong><span>{{ t('autonomous.overview.bindings') }}</span></div>
      </div>
      <h4>{{ t('autonomous.overview.policyCeilings') }}</h4>
      <ul v-if="configuration?.policies.length" class="autonomous-list">
        <li v-for="policy in configuration.policies" :key="policy.ID">
          <strong>{{ policy.ID }}</strong>
          <span>{{ policy.Scope.Kind }} · {{ policy.Constraints.ModeCeiling }}</span>
          <span>{{ t('autonomous.revision') }} {{ policy.Revision }}</span>
          <span>{{ policy.Lifecycle }}</span>
        </li>
      </ul>
      <p v-else-if="configuration" class="hint">{{ t('autonomous.overview.noPolicies') }}</p>
      <p class="notice notice-pending">{{ t('autonomous.overview.noExecutionClaim') }}</p>
    </section>

    <section v-else-if="tab === 'targets'" class="panel">
      <div class="autonomous-section-head"><div><h3>{{ t('autonomous.targets.title') }}</h3><p class="hint">{{ t('autonomous.targets.explanation') }}</p></div>
        <button class="btn btn-secondary" type="button" :disabled="targetBusy" @click="loadTargetGroups">{{ t('autonomous.refresh') }}</button></div>
      <ul v-if="targetGroups.length" class="autonomous-list"><li v-for="group in targetGroups" :key="group.ID">
        <strong>{{ group.Name }} · {{ group.ID }}</strong><span>{{ group.Owner.Kind }} · {{ group.State }} · {{ t('autonomous.revision') }} {{ group.Revision }}</span>
        <div class="actions">
          <button class="btn btn-sm btn-secondary" type="button" :disabled="targetBusy" @click="previewTargetGroup(group)">{{ t('autonomous.targets.preview') }}</button>
          <button class="btn btn-sm btn-secondary" type="button" :disabled="targetBusy" @click="createTargetSnapshot(group)">{{ t('autonomous.targets.snapshot') }}</button>
        </div>
      </li></ul>
      <p v-else class="hint">{{ t('autonomous.targets.empty') }}</p>
      <pre v-if="targetReport" class="autonomous-json">{{ JSON.stringify(targetReport, null, 2) }}</pre>
      <section v-if="targetSnapshot" class="autonomous-subsections">
        <h4>{{ t('autonomous.targets.snapshotReady') }}</h4><p class="mono">{{ targetSnapshot.ID }}</p>
        <p>{{ t('autonomous.targets.targetCount', { count: targetSnapshot.Targets.length }) }}</p>
        <label><span>{{ t('autonomous.targets.loadSnapshot') }}</span><input v-model.trim="snapshotLookupID" class="form-input" /></label>
        <button class="btn btn-secondary" type="button" :disabled="targetBusy || !snapshotLookupID" @click="loadTargetSnapshot">{{ t('autonomous.targets.load') }}</button>
        <h4>{{ t('autonomous.targets.createPlan') }}</h4>
        <p class="hint">{{ t('autonomous.targets.planHelp') }}</p>
        <label><span>{{ t('autonomous.targets.sourcePrincipal') }}</span><input v-model.trim="planPrincipalID" class="form-input" required /></label>
        <label><span>{{ t('autonomous.targets.expectedReplicas') }}</span><input v-model.number="expectedReplicas" class="form-input" type="number" min="1" max="10" /></label>
        <label><span>{{ t('autonomous.targets.desiredReplicas') }}</span><input v-model.number="desiredReplicas" class="form-input" type="number" min="1" max="10" /></label>
        <div class="actions">
          <button class="btn" type="button" :disabled="targetBusy || !planPrincipalID" @click="createOrCommitPlan">{{ pendingDraft ? t('autonomous.targets.retryCommit') : t('autonomous.targets.createAndCommitPlan') }}</button>
          <button v-if="pendingDraft" class="btn btn-secondary" type="button" :disabled="targetBusy" @click="pendingDraft = null">{{ t('autonomous.cancel') }}</button>
        </div>
        <p v-if="pendingDraft" class="notice notice-pending">{{ t('autonomous.targets.pendingDraft', { id: pendingDraft.ID }) }}</p>
      </section>
      <form class="autonomous-form" @submit.prevent="createTargetGroup">
        <h4>{{ t('autonomous.targets.createGroup') }}</h4>
        <label><span>{{ t('autonomous.targets.groupName') }}</span><input v-model.trim="targetGroupForm.name" class="form-input" required /></label>
        <label><span>{{ t('autonomous.targets.clusterID') }}</span><input v-model.trim="targetGroupForm.clusterID" class="form-input" required />
        <label><span>{{ t('autonomous.targets.deploymentName') }}</span><input v-model.trim="targetGroupForm.deploymentName" class="form-input" required /></label></label>
        <label><span>{{ t('autonomous.targets.namespace') }}</span><input v-model.trim="targetGroupForm.namespace" class="form-input" required /></label>
        <div class="actions"><button class="btn" type="submit" :disabled="targetBusy || !selectedOwner">{{ t('autonomous.targets.createGroup') }}</button></div>
      </form>
    </section>
    <section v-else-if="tab === 'policies'" class="panel">
      <div class="autonomous-section-head">
        <div><h3>{{ t('autonomous.policies.title') }}</h3><p class="hint">{{ t('autonomous.policies.restrictive') }}</p></div>
        <button class="btn btn-secondary" type="button" :disabled="!canManagePolicies || !selectedOwner"
          @click="beginCreate">{{ t('autonomous.policies.create') }}</button>
      </div>
      <p v-if="!canManagePolicies" class="notice notice-pending">{{ t('autonomous.policies.permissionRequired') }}</p>
      <ul v-if="configuration?.policies.length" class="autonomous-list">
        <li v-for="policy in configuration.policies" :key="policy.ID">
          <div class="autonomous-policy-row">
            <div><strong>{{ policy.ID }}</strong><span>{{ policy.Scope.Kind }} · {{ policy.Constraints.ModeCeiling }} · {{ t('autonomous.revision') }} {{ policy.Revision }}</span></div>
            <div class="actions">
              <button class="btn btn-sm btn-secondary" type="button" :disabled="busy || !canManagePolicies" @click="beginEdit(policy)">{{ t('autonomous.policies.edit') }}</button>
              <button v-if="policy.Lifecycle === 'active'" class="btn btn-sm btn-danger" type="button"
                :disabled="busy || !canManagePolicies" @click="deactivate(policy)">{{ t('autonomous.policies.deactivate') }}</button>
            </div>
          </div>
        </li>
      </ul>
      <p v-else-if="configuration" class="hint">{{ t('autonomous.policies.empty') }}</p>

      <form v-if="editing" class="autonomous-form" @submit.prevent="savePolicy">
        <h4>{{ editing.id ? t('autonomous.policies.editTitle') : t('autonomous.policies.createTitle') }}</h4>
        <label><span>{{ t('autonomous.policies.scope') }}</span>
          <select v-model="form.scopeKind" class="form-input">
            <option value="organization">{{ t('autonomous.policies.scopeOrganization') }}</option>
            <option value="cluster">{{ t('autonomous.policies.scopeCluster') }}</option>
          </select>
        </label>
        <label v-if="form.scopeKind === 'cluster'"><span>{{ t('autonomous.policies.clusterId') }}</span>
          <input v-model.trim="form.clusterId" class="form-input" required />
        </label>
        <label><span>{{ t('autonomous.policies.modeCeiling') }}</span>
          <select v-model="form.modeCeiling" class="form-input">
            <option value="observe">Observe</option><option value="assisted">Assisted</option><option value="autonomous">Autonomous</option>
          </select>
        </label>
        <label><span>{{ t('autonomous.policies.maxRisk') }}</span>
          <input v-model.number="form.maxRisk" class="form-input" type="number" min="0" max="100" required />
        </label>
        <label class="autonomous-check"><input v-model="form.requireVerification" type="checkbox" /><span>{{ t('autonomous.policies.requireVerification') }}</span></label>
        <label class="autonomous-check"><input v-model="form.requireRecovery" type="checkbox" /><span>{{ t('autonomous.policies.requireRecovery') }}</span></label>
        <label class="autonomous-check"><input v-model="form.requireAudit" type="checkbox" /><span>{{ t('autonomous.policies.requireAudit') }}</span></label>
        <p class="hint">{{ t('autonomous.policies.modeIsCeiling') }}</p>
        <div class="actions">
          <button class="btn" type="submit" :disabled="busy || !canManagePolicies">{{ t('autonomous.save') }}</button>
          <button class="btn btn-secondary" type="button" :disabled="busy" @click="editing = null">{{ t('autonomous.cancel') }}</button>
        </div>
      </form>
      <div v-if="configuration" class="autonomous-subsections">
        <h4>{{ t('autonomous.profiles.title') }}</h4>
        <ul class="autonomous-list"><li v-for="profile in configuration.profiles" :key="profile.ID">
          <strong>{{ profile.ID }}</strong><span>{{ profile.Constraints.ModeCeiling }} · {{ t('autonomous.revision') }} {{ profile.Revision }} · {{ profile.Lifecycle }}</span>
        </li></ul>
        <h4>{{ t('autonomous.bindings.title') }}</h4>
        <ul class="autonomous-list"><li v-for="binding in configuration.bindings" :key="binding.ID">
          <strong>{{ binding.ID }}</strong><span>{{ binding.ProfileID }} → {{ binding.Scope.Kind }} · {{ t('autonomous.revision') }} {{ binding.Revision }} · {{ binding.Lifecycle }}</span>
        </li></ul>
      </div>
    </section>

    <section v-else-if="tab === 'identities'" class="panel">
      <h3>{{ t('autonomous.identities.title') }}</h3>
      <p>{{ t('autonomous.identities.description') }}</p>
      <button class="btn" type="button" @click="emit('navigate', 'technical-identities')">{{ t('autonomous.identities.open') }}</button>
    </section>

    <section v-else-if="tab === 'plans'" class="panel">
      <h3>{{ t('autonomous.plans.title') }}</h3>
      <p class="hint">{{ t('autonomous.plans.lookupHelp') }}</p>
      <form class="autonomous-inline-form" @submit.prevent="loadPlan">
        <input v-model.trim="planID" class="form-input" :placeholder="t('autonomous.plans.planId')" required />
        <button class="btn" type="submit" :disabled="planBusy">{{ t('autonomous.plans.load') }}</button>
      </form>
      <div v-if="planData" class="autonomous-plan">
        <h4>{{ t('autonomous.plans.immutablePlan') }} · {{ planData.id }}</h4>
        <dl><dt>{{ t('autonomous.plans.digest') }}</dt><dd class="mono">{{ planData.digest }}</dd>
          <dt>{{ t('autonomous.plans.owner') }}</dt><dd>{{ planData.owner?.kind }} · {{ planData.owner?.organization_id }}</dd>
          <dt>{{ t('autonomous.plans.committedAt') }}</dt><dd>{{ planData.committed_at }}</dd>
        </dl>
        <h4>{{ t('autonomous.plans.approval') }}</h4>
        <p>{{ approvalState?.State ?? t('autonomous.unknown') }} · {{ approvalState?.ApprovedCount ?? 0 }} / {{ approvalState?.Required ?? 0 }}</p>
        <div v-if="approvalState?.State === 'pending'" class="actions">
          <button class="btn" type="button" :disabled="planBusy || !canOperate" @click="recordApproval('approve')">{{ t('autonomous.plans.approve') }}</button>
          <button class="btn btn-danger" type="button" :disabled="planBusy || !canOperate" @click="recordApproval('reject')">{{ t('autonomous.plans.reject') }}</button>
        </div>
        <p v-if="!canOperate" class="hint">{{ t('autonomous.plans.approvalPermission') }}</p>
        <h4>{{ t('autonomous.plans.details') }}</h4>
        <pre class="autonomous-json">{{ JSON.stringify(planData.payload, null, 2) }}</pre>
        <button class="btn" type="button" :disabled="planBusy || !canOperate || !['approved', 'not_required'].includes(approvalState?.State ?? '')"
          @click="createRun">{{ t('autonomous.plans.createRun') }}</button>
        <p class="hint">{{ t('autonomous.plans.runNotice') }}</p>
        <pre v-if="runReceipt" class="autonomous-json">{{ JSON.stringify(runReceipt, null, 2) }}</pre>
      </div>
    </section>

    <section v-else-if="tab === 'runs'" class="panel">
      <div class="autonomous-section-head">
        <div><h3>{{ t('autonomous.runs.title') }}</h3><p class="hint">{{ t('autonomous.runs.explanation') }}</p></div>
        <button class="btn btn-secondary" type="button" :disabled="runBusy" @click="loadRuns">{{ t('autonomous.refresh') }}</button>
      </div>
      <p v-if="runBusy" class="hint">{{ t('autonomous.loading') }}</p>
      <ul v-if="runPage?.items.length" class="autonomous-list">
        <li v-for="item in runPage.items" :key="item.runId">
          <div class="autonomous-policy-row">
            <div><strong>{{ item.runId }}</strong><span>{{ item.state }} · {{ item.planId }}</span>
              <span>{{ t('autonomous.runs.outcomes', { succeeded: item.succeeded, failed: item.failed, blocked: item.blocked, unknown: item.unknown }) }}</span></div>
            <button class="btn btn-sm btn-secondary" type="button" :disabled="runBusy" @click="loadRunSteps(item)">{{ t('autonomous.runs.steps') }}</button>
          </div>
        </li>
      </ul>
      <p v-else-if="runPage && !runPage.items.length" class="hint">{{ t('autonomous.runs.empty') }}</p>
      <button v-if="runPage?.nextCursor?.id" class="btn btn-secondary" type="button" :disabled="runBusy" @click="loadMoreRuns">{{ t('autonomous.runs.more') }}</button>
      <section v-if="selectedRun" class="autonomous-subsections">
        <h4>{{ t('autonomous.runs.stepsFor', { id: selectedRun.runId }) }}</h4>
        <ul class="autonomous-list"><li v-for="step in selectedSteps" :key="step.stepId">
          <strong>{{ step.actionId }}@{{ step.actionVersion }}</strong>
          <span>{{ step.state }} · {{ t('autonomous.runs.attempt') }} {{ step.attempt }} · {{ step.resultCode || t('autonomous.unknown') }}</span>
          <span>{{ t('autonomous.runs.dispatchCommitted') }}: {{ step.dispatchCommitted ? t('autonomous.yes') : t('autonomous.no') }}</span>
          <button v-if="step.lastAttemptId" class="btn btn-sm btn-secondary" type="button" :disabled="runBusy" @click="loadAttempt(step)">{{ t('autonomous.runs.latestAttempt') }}</button>
        </li></ul>
        <pre v-if="attemptDetail" class="autonomous-json">{{ JSON.stringify(attemptDetail, null, 2) }}</pre>
      </section>
    </section>
    <section v-else-if="tab === 'audit'" class="panel">
      <h3>{{ t('autonomous.audit.title') }}</h3>
      <p>{{ t('autonomous.audit.description') }}</p>
      <button class="btn" type="button" @click="emit('navigate', 'audit')">{{ t('autonomous.audit.open') }}</button>
    </section>
    <section v-else-if="tab === 'triggers'" class="panel">
      <div class="autonomous-section-head">
        <div><h3>{{ t('autonomous.triggers.title') }}</h3><p class="hint">{{ t('autonomous.triggers.description') }}</p></div>
        <button class="btn btn-secondary" type="button" :disabled="sourceBusy" @click="loadTriggerSources">{{ t('autonomous.refresh') }}</button>
      </div>
      <p v-if="selectedOwner?.kind !== 'organization'" class="hint">{{ t('autonomous.triggers.organizationOnly') }}</p>
      <p v-if="sourceBusy" class="hint">{{ t('autonomous.loading') }}</p>
      <ul v-if="triggerSources.length" class="autonomous-list">
        <li v-for="source in triggerSources" :key="source.id">
          <div class="autonomous-policy-row">
            <div><strong>{{ source.id }}</strong><span>{{ source.state }} · {{ source.sourceType }} · {{ source.principal.id }}</span>
              <span>{{ source.keyId }} · {{ t('autonomous.revision') }} {{ source.revision }} · {{ source.allowedEvents.length }} events</span></div>
            <div class="actions">
              <button class="btn btn-sm btn-secondary" type="button" :disabled="sourceBusy || source.state === 'revoked'" @click="beginSourceEdit(source)">{{ t('autonomous.triggers.edit') }}</button>
              <button class="btn btn-sm btn-secondary" type="button" :disabled="sourceBusy" @click="loadTriggerReceipts(source)">{{ t('autonomous.triggers.receipts') }}</button>
              <button class="btn btn-sm btn-danger" type="button" :disabled="sourceBusy || source.state === 'revoked'" @click="revokeSource(source)">{{ t('autonomous.triggers.revoke') }}</button>
            </div>
          </div>
        </li>
      </ul>
      <p v-else-if="!sourceBusy" class="hint">{{ t('autonomous.triggers.empty') }}</p>
      <section v-if="selectedTriggerSource" class="autonomous-subsections">
        <h4>{{ t('autonomous.triggers.receiptHistory', { id: selectedTriggerSource.id }) }}</h4>
        <p v-if="receiptsBusy" class="hint">{{ t('autonomous.loading') }}</p>
        <ul v-else-if="triggerReceipts.length" class="autonomous-list">
          <li v-for="receipt in triggerReceipts" :key="receipt.id">
            <strong>{{ receipt.eventType }}@{{ receipt.eventVersion }} · {{ receipt.triggerId }}</strong>
            <span>{{ receipt.state }} · {{ receipt.reasonCode || t('autonomous.unknown') }}</span>
            <span v-if="receipt.planId">{{ t('autonomous.triggers.plan') }}: {{ receipt.planId }}</span>
            <span v-if="receipt.runId">{{ t('autonomous.triggers.run') }}: {{ receipt.runId }}</span>
            <button v-if="receipt.planId" class="btn btn-sm btn-secondary" type="button" @click="openReceiptPlan(receipt)">{{ t('autonomous.triggers.openPlan') }}</button>
          </li>
        </ul>
        <p v-else class="hint">{{ t('autonomous.triggers.noReceipts') }}</p>
      </section>
      <button v-if="!sourceEditing" class="btn" type="button" :disabled="sourceBusy || !organizationOwner" @click="beginSourceCreate">{{ t('autonomous.triggers.create') }}</button>
      <form v-if="sourceEditing" class="autonomous-form" @submit.prevent="saveTriggerSource">
        <h4>{{ sourceForm.expectedRevision ? t('autonomous.triggers.editTitle') : t('autonomous.triggers.createTitle') }}</h4>
        <label><span>{{ t('autonomous.triggers.id') }}</span><input v-model.trim="sourceForm.id" class="form-input" required :disabled="!!sourceForm.expectedRevision" /></label>
        <label><span>{{ t('autonomous.triggers.sourceType') }}</span><input v-model.trim="sourceForm.sourceType" class="form-input" required /></label>
        <label><span>{{ t('autonomous.triggers.principal') }}</span><input v-model.trim="sourceForm.principalID" class="form-input" required /></label>
        <label><span>{{ t('autonomous.triggers.keyId') }}</span><input v-model.trim="sourceForm.keyId" class="form-input" required :disabled="!!sourceForm.expectedRevision" /></label>
        <label><span>{{ t('autonomous.triggers.publicKey') }}</span><input v-model.trim="sourceForm.publicKeyBase64" class="form-input" :placeholder="t('autonomous.triggers.publicKeyHint')" :required="!sourceForm.expectedRevision" /></label>
        <label><span>{{ t('autonomous.triggers.allowedEvents') }}</span><textarea v-model="sourceForm.allowedEvents" class="form-input" rows="3" required /></label>
        <label><span>{{ t('autonomous.triggers.mappings') }}</span><textarea v-model="sourceForm.mappings" class="form-input" rows="5" required /></label>
        <label><span>{{ t('autonomous.triggers.targetBindings') }}</span><textarea v-model="sourceForm.targetBindings" class="form-input" rows="3" required /></label>
        <label><span>{{ t('autonomous.triggers.maxAge') }}</span><input v-model.number="sourceForm.maxEventAgeSeconds" class="form-input" type="number" min="1" max="86400" required /></label>
        <label><span>{{ t('autonomous.triggers.rateLimit') }}</span><input v-model.number="sourceForm.rateLimitPerMinute" class="form-input" type="number" min="1" max="10000" required /></label>
        <label><span>{{ t('autonomous.triggers.state') }}</span><select v-model="sourceForm.state" class="form-input"><option value="enabled">{{ t('autonomous.triggers.enabled') }}</option><option value="disabled">{{ t('autonomous.triggers.disabled') }}</option></select></label>
        <p class="hint">{{ t('autonomous.triggers.securityNote') }}</p>
        <div class="actions">
          <button class="btn" type="submit" :disabled="sourceBusy || !organizationOwner">{{ t('autonomous.save') }}</button>
          <button class="btn btn-secondary" type="button" :disabled="sourceBusy" @click="sourceEditing = false">{{ t('autonomous.cancel') }}</button>
        </div>
      </form>
    </section>

  </div>
</template>

<script setup lang="ts">
import { computed, onMounted, reactive, ref } from 'vue'
import { useI18n } from 'vue-i18n'
import { callApp } from '../../platform/api'
import { errorText } from '../../composables/errorText'
import { can } from '../../composables/useAuth'
import { Perm } from '../../types/auth'

interface OwnerOption { kind: string; orgId: string; teamId?: string }
interface PolicyRow { ID: string; Owner: Record<string, unknown>; Scope: Record<string, unknown>; Constraints: Record<string, unknown>; Revision: number; Lifecycle: string }
interface Configuration { policies: PolicyRow[]; profiles: Array<Record<string, any>>; bindings: Array<Record<string, any>> }
interface PlanView { id: string; digest: string; owner: { kind: string; organization_id: string }; committed_at: string; payload: Record<string, unknown> }
const { t } = useI18n()
const emit = defineEmits<{ (e: 'navigate', view: string): void }>()
const tabs = [
  { id: 'overview', label: 'autonomous.tabs.overview' },
  { id: 'targets', label: 'autonomous.tabs.targets' },
  { id: 'policies', label: 'autonomous.tabs.policies' },
  { id: 'identities', label: 'autonomous.tabs.identities' },
  { id: 'plans', label: 'autonomous.tabs.plans' },
  { id: 'runs', label: 'autonomous.tabs.runs' },
  { id: 'audit', label: 'autonomous.tabs.audit' },
  { id: 'triggers', label: 'autonomous.tabs.triggers' },
] as const
const tab = ref<(typeof tabs)[number]['id']>('overview')
const loading = ref(false)
const busy = ref(false)
const planBusy = ref(false)
const error = ref('')
const notice = ref('')
const owners = ref<OwnerOption[]>([])
const selectedOwnerKey = ref('')
const configuration = ref<Configuration | null>(null)
const editing = ref<{ id?: string; revision?: number } | null>(null)
const form = reactive({ scopeKind: 'organization', clusterId: '', modeCeiling: 'observe', maxRisk: 0, requireVerification: true, requireRecovery: true, requireAudit: true })
const planID = ref('')
const planData = ref<PlanView | null>(null)
const approvalState = ref<Record<string, any> | null>(null)
const runReceipt = ref<unknown>(null)
const mutationKeys = new Map<string, string>()
const triggerSources = ref<Array<Record<string, any>>>([])
const triggerReceipts = ref<Array<Record<string, any>>>([])
const selectedTriggerSource = ref<Record<string, any> | null>(null)
const receiptsBusy = ref(false)
const sourceBusy = ref(false)
const sourceEditing = ref(false)
const sourceForm = reactive({ id: '', sourceType: '', principalID: '', keyId: '', publicKeyBase64: '', allowedEvents: '[]', mappings: '{}', targetBindings: '{}', maxEventAgeSeconds: 3600, rateLimitPerMinute: 60, state: 'enabled', expectedRevision: 0 })
const runBusy = ref(false)
const runPage = ref<{ items: Array<Record<string, any>>; nextCursor: { createdAt?: string; id?: string } } | null>(null)
const selectedRun = ref<Record<string, any> | null>(null)
const selectedSteps = ref<Array<Record<string, any>>>([])
const attemptDetail = ref<unknown>(null)

const targetBusy = ref(false)
const targetGroups = ref<Array<Record<string, any>>>([])
const targetReport = ref<unknown>(null)
const targetSnapshot = ref<Record<string, any> | null>(null)
const snapshotLookupID = ref('')
const targetGroupForm = reactive({ name: '', clusterIDs: '', namespace: '' })
const planPrincipalID = ref('')
const expectedReplicas = ref(1)
const desiredReplicas = ref(2)
const pendingDraft = ref<{ ID: string; Revision: number } | null>(null)
const triggerBusy = ref(false)
const triggerSources = ref<Array<Record<string, any>>>([])
const triggerEditing = ref<{ revision?: number; keyID?: string } | null>(null)
const triggerForm = reactive({ id: '', sourceType: 'webhook', principalID: '', keyID: '', publicKey: '', eventType: '', eventVersion: '1', actionID: '', actionVersion: 1, operationID: '', operationVersion: 1, inputTemplate: '{}', targetReference: '', snapshotRef: '', maxEventAgeSeconds: 300, rateLimitPerMinute: 60, state: 'disabled' })
function targetOwnerPayload(owner: OwnerOption) { return { Kind: owner.kind, OrgID: owner.orgId, TeamID: owner.teamId ?? '' } }
\nconst canManagePolicies = computed(() => can(Perm.UsersManage) || can(Perm.ClusterManage))
const canOperate = computed(() => can(Perm.Operate))
const selectedOwner = computed(() => owners.value.find(x => ownerKey(x) === selectedOwnerKey.value) ?? null)
const organizationOwner = computed(() => owners.value.find(x => x.kind === 'organization') ?? null)
function ownerKey(owner: OwnerOption) { return [owner.kind, owner.orgId, owner.teamId ?? ''].join('|') }
function ownerLabel(owner: OwnerOption) { return owner.kind === 'team' ? `${owner.orgId} / ${owner.teamId}` : owner.orgId }
function ownerPayload(owner: OwnerOption) { return { Kind: owner.kind, OrganizationID: owner.orgId, TeamID: owner.teamId ?? '' } }
function principalSelector(id: string) {
  const bytes = new TextEncoder().encode('service\u0000' + id)
  const binary = Array.from(bytes, value => String.fromCharCode(value)).join('')
  return btoa(binary).replace(/\+/g, '-').replace(/\//g, '_').replace(/=+$/, '')
}
function idempotencyKey(kind: string, id: string) {
  const storageKey = 'kubron.autonomous.' + kind + '.' + id
  let value = mutationKeys.get(storageKey) ?? ''
  try { value = sessionStorage.getItem(storageKey) ?? value } catch { /* session storage may be disabled */ }
  if (!value) value = crypto.randomUUID()
  mutationKeys.set(storageKey, value)
  try { sessionStorage.setItem(storageKey, value) } catch { /* keep the same key for this view lifetime */ }
  return value
}
async function loadOwners() {
  const values = await callApp('ListTechnicalIdentityOwnerScopes') as OwnerOption[]
  owners.value = values
  if (!selectedOwnerKey.value && values.length) selectedOwnerKey.value = ownerKey(values[0])
}
async function ownerChanged() { await loadConfiguration(); await loadRuns(); await loadTargetGroups(); await loadTriggerSources() }
async function loadConfiguration() {
  if (!selectedOwner.value) { configuration.value = null; return }
  loading.value = true; error.value = ''
  try {
    configuration.value = await callApp('GetAutonomyConfiguration', ownerPayload(selectedOwner.value), false) as Configuration
  } catch (e) { error.value = errorText(e); configuration.value = null }
  finally { loading.value = false }
}
async function refresh() {
  loading.value = true; error.value = ''
  try { await loadOwners(); await loadConfiguration(); await loadRuns(); await loadTargetGroups(); await loadTriggerSources() } catch (e) { error.value = errorText(e) }
  finally { loading.value = false }
}
function selectTab(next: (typeof tabs)[number]['id']) {
  tab.value = next
  if (next === 'triggers') void loadTriggerSources()
  if (next === 'runs') void loadRuns()
}
function beginSourceCreate() {
  Object.assign(sourceForm, { id: '', sourceType: '', principalID: '', keyId: '', publicKeyBase64: '', allowedEvents: '[]', mappings: '{}', targetBindings: '{}', maxEventAgeSeconds: 3600, rateLimitPerMinute: 60, state: 'enabled', expectedRevision: 0 })
  sourceEditing.value = true
}
function beginSourceEdit(source: Record<string, any>) {
  Object.assign(sourceForm, { id: source.id, sourceType: source.sourceType, principalID: source.principal.id, keyId: source.keyId,
    publicKeyBase64: '', allowedEvents: JSON.stringify(source.allowedEvents, null, 2),
    mappings: JSON.stringify(source.mappings, null, 2), targetBindings: JSON.stringify(source.targetBindings, null, 2),
    maxEventAgeSeconds: source.maxEventAgeSeconds, rateLimitPerMinute: source.rateLimitPerMinute,
    state: source.state, expectedRevision: source.revision })
  sourceEditing.value = true
}
async function loadTriggerReceipts(source: Record<string, any>) {
  selectedTriggerSource.value = source
  receiptsBusy.value = true; triggerReceipts.value = []
  try { triggerReceipts.value = await callApp('ListWebTriggerReceipts', source.id, 50) as Array<Record<string, any>> }
  catch (e) { error.value = errorText(e) }
  finally { receiptsBusy.value = false }
}
async function openReceiptPlan(receipt: Record<string, any>) {
  if (!receipt.planId) return
  planID.value = receipt.planId
  tab.value = 'plans'
  await loadPlan()
}
async function loadTriggerSources() {
  sourceBusy.value = true
  try { triggerSources.value = await callApp('ListWebTriggerSources') as Array<Record<string, any>> }
  catch (e) { error.value = errorText(e); triggerSources.value = [] }
  finally { sourceBusy.value = false }
}
function decodePublicKey(value: string): number[] {
  const binary = atob(value.trim())
  return Array.from(binary, ch => ch.charCodeAt(0))
}
async function saveTriggerSource() {
  if (!organizationOwner.value) return
  sourceBusy.value = true; error.value = ''; notice.value = ''
  try {
    const input = {
      ID: sourceForm.id, SourceType: sourceForm.sourceType,
      Principal: { Kind: 'service', ID: sourceForm.principalID, OrgID: organizationOwner.value.orgId, TeamID: '' },
      KeyID: sourceForm.keyId, ...(sourceForm.publicKeyBase64.trim() ? { PublicKey: decodePublicKey(sourceForm.publicKeyBase64) } : {}),
      AllowedEvents: JSON.parse(sourceForm.allowedEvents), Mappings: JSON.parse(sourceForm.mappings),
      TargetBindings: JSON.parse(sourceForm.targetBindings), MaxEventAgeSeconds: sourceForm.maxEventAgeSeconds,
      RateLimitPerMinute: sourceForm.rateLimitPerMinute, State: sourceForm.state,
    }
    await callApp('PutWebTriggerSource', input, sourceForm.expectedRevision)
    sourceEditing.value = false; notice.value = t('autonomous.triggers.saved'); await loadTriggerSources()
  } catch (e) { error.value = errorText(e) }
  finally { sourceBusy.value = false }
}
async function revokeSource(source: Record<string, any>) {
  if (!window.confirm(t('autonomous.triggers.confirmRevoke'))) return
  sourceBusy.value = true; error.value = ''
  try {
    await callApp('RevokeWebTriggerSource', source.keyId, source.revision)
    notice.value = t('autonomous.triggers.revoked'); await loadTriggerSources()
  } catch (e) { error.value = errorText(e) }
  finally { sourceBusy.value = false }
}
async function loadRuns(cursor: { createdAt?: string; id?: string } = {}) {
  if (!selectedOwner.value) { runPage.value = null; return }
  runBusy.value = true
  try {
    const page = await callApp('ListAutonomousRuns', ownerPayload(selectedOwner.value), { planId: '', states: [] }, cursor, 50) as { items: Array<Record<string, any>>; nextCursor: { createdAt?: string; id?: string } }
    runPage.value = cursor.id && runPage.value ? { items: [...runPage.value.items, ...page.items], nextCursor: page.nextCursor } : page
  } catch (e) { error.value = errorText(e) }
  finally { runBusy.value = false }
}
async function loadMoreRuns() {
  const cursor = runPage.value?.nextCursor
  if (cursor?.id) await loadRuns(cursor)
}
async function loadRunSteps(item: Record<string, any>) {
  if (!selectedOwner.value) return
  runBusy.value = true; selectedRun.value = item; attemptDetail.value = null
  try {
    const page = await callApp('ListAutonomousRunSteps', ownerPayload(selectedOwner.value), item.runId, {}, 100) as { items: Array<Record<string, any>> }
    selectedSteps.value = page.items
  } catch (e) { error.value = errorText(e); selectedSteps.value = [] }
  finally { runBusy.value = false }
}
async function loadAttempt(step: Record<string, any>) {
  if (!selectedOwner.value || !step.lastAttemptId) return
  runBusy.value = true
  try {
    attemptDetail.value = await callApp('GetAutonomousRunAttempt', ownerPayload(selectedOwner.value), step.stepId, step.lastAttemptId)
  } catch (e) { error.value = errorText(e) }
  finally { runBusy.value = false }
}

async function loadTargetGroups() {
  targetBusy.value = true
  try {
    const page = await callApp('ListAutonomousTargetGroups', 100, '', false) as { Groups: Array<Record<string, any>> }
    targetGroups.value = page.Groups ?? []
  } catch (e) { error.value = errorText(e) }
  finally { targetBusy.value = false }
}
async function createTargetGroup() {
  if (!selectedOwner.value) return
  const clusterID = targetGroupForm.clusterID.trim()
  if (!clusterID || !targetGroupForm.deploymentName.trim()) { error.value = t('autonomous.targets.clusterRequired'); return }
  targetBusy.value = true; error.value = ''
  try {
    await callApp('CreateAutonomousTargetGroup', targetOwnerPayload(selectedOwner.value), {
      Name: targetGroupForm.name,
      Selector: { Members: [{ ClusterID: clusterID, Group: 'apps', Version: 'v1', Kind: 'Deployment', Resource: 'deployments', Namespace: targetGroupForm.namespace, Name: targetGroupForm.deploymentName }], Queries: [] },
      Sharing: { SharedWith: [] },
    })
    targetGroupForm.name = ''; targetGroupForm.deploymentName = ''; await loadTargetGroups()
  } catch (e) { error.value = errorText(e) }
  finally { targetBusy.value = false }
}
async function previewTargetGroup(group: Record<string, any>) {
  targetBusy.value = true; error.value = ''; targetReport.value = null
  try { targetReport.value = await callApp('PreviewAutonomousTargetGroup', group.ID, group.Revision) }
  catch (e) { error.value = errorText(e) }
  finally { targetBusy.value = false }
}
async function createTargetSnapshot(group: Record<string, any>) {
  targetBusy.value = true; error.value = ''; targetSnapshot.value = null
  try { targetSnapshot.value = await callApp('CreateAutonomousTargetSnapshot', group.ID, group.Revision) as Record<string, any>; snapshotLookupID.value = String(targetSnapshot.value.ID ?? '') }
  catch (e) { error.value = errorText(e) }
  finally { targetBusy.value = false }
}
async function loadTargetSnapshot() {
  targetBusy.value = true; error.value = ''
  try { targetSnapshot.value = await callApp('GetAutonomousTargetSnapshot', snapshotLookupID.value) as Record<string, any> }
  catch (e) { targetSnapshot.value = null; error.value = errorText(e) }
  finally { targetBusy.value = false }
}
async function createOrCommitPlan() {
  if (!targetSnapshot.value || !planPrincipalID.value) return
  targetBusy.value = true; error.value = ''; notice.value = ''
  try {
    if (!pendingDraft.value) {
      const targetCount = (targetSnapshot.value.Targets ?? []).length
      if (targetCount !== 1) throw new Error(t('autonomous.targets.requiresSingleTarget'))
      const draft = await callApp('CreatePlanDraft', {
        target: { snapshot_ref: targetSnapshot.value.ID },
        operation: { operation: { id: 'kubernetes.deployment.scale', version: 1 }, actions: [{ action: { id: 'kubernetes.deployment.scale', version: 1 }, canonical_inputs: { expectedReplicas: expectedReplicas.value, replicas: desiredReplicas.value } }] },
        identities: [{ principal_ref: principalSelector(planPrincipalID.value) }],
      }) as Record<string, any>
      pendingDraft.value = { ID: draft.ID ?? draft.id, Revision: draft.Revision ?? draft.revision }
    }
    const committed = await callApp('CommitPlanDraft', pendingDraft.value.ID, pendingDraft.value.Revision, idempotencyKey('plan.commit', pendingDraft.value.ID)) as Record<string, any>
    const committedID = String(committed.ID ?? committed.id ?? '')
    if (!committedID) throw new Error(t('autonomous.plans.commitIDUnavailable'))
    pendingDraft.value = null; planID.value = committedID; tab.value = 'plans'; await loadPlan()
  } catch (e) { error.value = errorText(e); notice.value = t('autonomous.plans.resolveBeforeRetry') }
  finally { targetBusy.value = false }
}
async function loadTriggerSources() {
  if (selectedOwner.value?.kind !== 'organization') { triggerSources.value = []; return }
  triggerBusy.value = true
  try { triggerSources.value = await callApp('ListWebTriggerSources') as Array<Record<string, any>> }
  catch (e) { error.value = errorText(e); triggerSources.value = [] }
  finally { triggerBusy.value = false }
}
function newTriggerSource() {
  triggerForm.id = ''; triggerForm.sourceType = 'webhook'; triggerForm.principalID = ''; triggerForm.keyID = ''; triggerForm.publicKey = ''
  triggerForm.eventType = ''; triggerForm.eventVersion = '1'; triggerForm.actionID = ''; triggerForm.actionVersion = 1
  triggerForm.operationID = ''; triggerForm.operationVersion = 1; triggerForm.inputTemplate = '{}'; triggerForm.targetReference = ''
  triggerForm.snapshotRef = targetSnapshot.value?.ID ?? ''; triggerForm.maxEventAgeSeconds = 300; triggerForm.rateLimitPerMinute = 60; triggerForm.state = 'disabled'
  triggerEditing.value = {}
}
function editTriggerSource(source: Record<string, any>) {
  const event = source.allowedEvents?.[0] ?? {}
  const mapKey = String(event.type ?? '') + '@' + String(event.version ?? '')
  const candidate = source.mappings?.[mapKey]?.[0] ?? {}
  const targetEntry = Object.entries(source.targetBindings ?? {})[0] ?? ['', {}]
  triggerForm.id = source.id; triggerForm.sourceType = source.sourceType; triggerForm.principalID = source.principal?.id ?? ''
  triggerForm.keyID = source.keyId; triggerForm.publicKey = source.publicKey; triggerForm.eventType = event.type ?? ''
  triggerForm.eventVersion = event.version ?? '1'; triggerForm.actionID = candidate.catalogId ?? ''
  triggerForm.actionVersion = candidate.version ?? 1; triggerForm.operationID = candidate.operationId ?? ''
  triggerForm.operationVersion = candidate.operationVersion ?? 1; triggerForm.inputTemplate = JSON.stringify(candidate.inputTemplate ?? {}, null, 2)
  triggerForm.targetReference = String(targetEntry[0]); triggerForm.snapshotRef = String((targetEntry[1] as any).snapshotRef ?? '')
  triggerForm.maxEventAgeSeconds = source.maxEventAgeSeconds; triggerForm.rateLimitPerMinute = source.rateLimitPerMinute
  triggerForm.state = source.state; triggerEditing.value = { revision: source.revision, keyID: source.keyId }
}
async function saveTriggerSource() {
  if (selectedOwner.value?.kind !== 'organization') return
  triggerBusy.value = true; error.value = ''
  try {
    const inputTemplate = JSON.parse(triggerForm.inputTemplate)
    const key = triggerForm.eventType + '@' + triggerForm.eventVersion
    await callApp('SetWebTriggerSource', {
      id: triggerForm.id, sourceType: triggerForm.sourceType,
      principal: { Kind: 'service', ID: triggerForm.principalID, OrgID: selectedOwner.value.orgId, TeamID: '' },
      keyId: triggerForm.keyID, publicKey: triggerForm.publicKey,
      allowedEvents: [{ type: triggerForm.eventType, version: triggerForm.eventVersion }],
      mappings: { [key]: [{ catalogId: triggerForm.actionID, version: triggerForm.actionVersion, operationId: triggerForm.operationID, operationVersion: triggerForm.operationVersion, inputTemplate }] },
      targetBindings: { [triggerForm.targetReference]: { snapshotRef: triggerForm.snapshotRef } },
      maxEventAgeSeconds: triggerForm.maxEventAgeSeconds, rateLimitPerMinute: triggerForm.rateLimitPerMinute, state: triggerForm.state,
    }, triggerEditing.value?.revision ?? 0)
    triggerEditing.value = null; notice.value = t('autonomous.triggers.saved'); await loadTriggerSources()
  } catch (e) { error.value = errorText(e) }
  finally { triggerBusy.value = false }
}
async function setTriggerState(source: Record<string, any>, state: string) {
  triggerBusy.value = true; error.value = ''
  try { await callApp('SetWebTriggerSourceState', source.keyId, source.revision, state); await loadTriggerSources() }
  catch (e) { error.value = errorText(e) }
  finally { triggerBusy.value = false }
}
async function revokeTriggerSource(source: Record<string, any>) {
  if (!window.confirm(t('autonomous.triggers.confirmRevoke'))) return
  triggerBusy.value = true; error.value = ''
  try { await callApp('RevokeWebTriggerSource', source.keyId, source.revision); await loadTriggerSources() }
  catch (e) { error.value = errorText(e) }
  finally { triggerBusy.value = false }
}

function beginCreate() {
  form.scopeKind = 'organization'; form.clusterId = ''; form.modeCeiling = 'observe'; form.maxRisk = 0
  form.requireVerification = true; form.requireRecovery = true; form.requireAudit = true
  editing.value = {}
}
function beginEdit(policy: PolicyRow) {
  const scope = policy.Scope as Record<string, any>, constraints = policy.Constraints as Record<string, any>
  form.scopeKind = String(scope.Kind ?? 'organization'); form.clusterId = String(scope.ClusterID ?? '')
  form.modeCeiling = String(constraints.ModeCeiling ?? 'observe'); form.maxRisk = Number(constraints.MaxRisk ?? 0)
  form.requireVerification = Boolean(constraints.RequireVerification); form.requireRecovery = Boolean(constraints.RequireRecovery)
  form.requireAudit = Boolean(constraints.RequireAudit); editing.value = { id: policy.ID, revision: policy.Revision }
}
function policyInput() {
  const owner = selectedOwner.value!
  return {
    Scope: { Kind: form.scopeKind, OrganizationID: owner.orgId, TeamID: owner.teamId ?? '', ClusterID: form.scopeKind === 'cluster' ? form.clusterId : '' },
    Constraints: { ModeCeiling: form.modeCeiling, DeniedActions: [], MaxRisk: form.maxRisk,
      RequiredApprovals: [], Budgets: [], AllowedTimeWindows: [], RequireVerification: form.requireVerification,
      RequireRecovery: form.requireRecovery, RequireAudit: form.requireAudit },
  }
}
async function savePolicy() {
  if (!selectedOwner.value || !editing.value) return
  busy.value = true; error.value = ''; notice.value = ''
  try {
    if (editing.value.id) await callApp('UpdateAutonomyPolicy', ownerPayload(selectedOwner.value), editing.value.id, editing.value.revision!, policyInput())
    else await callApp('CreateAutonomyPolicy', ownerPayload(selectedOwner.value), policyInput())
    editing.value = null; notice.value = t('autonomous.saved'); await loadConfiguration()
  } catch (e) { error.value = errorText(e) }
  finally { busy.value = false }
}
async function deactivate(policy: PolicyRow) {
  if (!window.confirm(t('autonomous.policies.confirmDeactivate'))) return
  busy.value = true; error.value = ''
  try {
    await callApp('DeactivateAutonomyPolicy', ownerPayload(selectedOwner.value!), policy.ID, policy.Revision)
    notice.value = t('autonomous.policies.deactivated'); await loadConfiguration()
  } catch (e) { error.value = errorText(e) }
  finally { busy.value = false }
}
async function loadPlan() {
  if (!planID.value) return
  planBusy.value = true; error.value = ''; runReceipt.value = null
  try {
    planData.value = await callApp('GetPlan', planID.value) as PlanView
    approvalState.value = await callApp('GetPlanApprovalState', planID.value) as Record<string, any>
  } catch (e) { planData.value = null; approvalState.value = null; error.value = errorText(e) }
  finally { planBusy.value = false }
}
async function recordApproval(decision: 'approve' | 'reject') {
  if (!planData.value || !window.confirm(t(decision === 'approve' ? 'autonomous.plans.confirmApprove' : 'autonomous.plans.confirmReject'))) return
  planBusy.value = true; error.value = ''; notice.value = ''
  try {
    await callApp('AppendPlanApproval', { plan_id: planData.value.id, decision, scope: [], idempotency_key: idempotencyKey('approval.' + decision, planData.value.id) })
    notice.value = t('autonomous.plans.approvalRecorded')
    await loadPlan()
  } catch (e) {
    // An audit/commit outcome may be unknown. Never replay a mutation automatically.
    error.value = errorText(e); notice.value = t('autonomous.plans.resolveBeforeRetry')
  } finally { planBusy.value = false }
}
async function createRun() {
  if (!planData.value || !window.confirm(t('autonomous.plans.confirmRun'))) return
  planBusy.value = true; error.value = ''; notice.value = ''; runReceipt.value = null
  try {
    runReceipt.value = await callApp('CreateRun', planData.value.id, planData.value.digest, idempotencyKey('run', planData.value.id), '')
    notice.value = t('autonomous.plans.runCreated')
  } catch (e) {
    error.value = errorText(e); notice.value = t('autonomous.plans.resolveBeforeRetry')
  } finally { planBusy.value = false }
}
onMounted(refresh)
</script>

<style scoped>
.autonomous-view { display: grid; gap: 1rem; max-width: 1120px; }
.autonomous-header, .autonomous-section-head, .autonomous-policy-row, .autonomous-inline-form { display: flex; align-items: center; justify-content: space-between; gap: .75rem; flex-wrap: wrap; }
.autonomous-header h2, .autonomous-section-head h3 { margin: 0; }
.autonomous-tabs { display: flex; flex-wrap: wrap; gap: .5rem; }
.autonomous-field, .autonomous-form label { display: grid; gap: .35rem; max-width: 520px; margin: .75rem 0; }
.autonomous-summary { display: flex; gap: 1rem; flex-wrap: wrap; margin: 1rem 0; }
.autonomous-stat { display: grid; min-width: 120px; padding: .8rem; border: 1px solid var(--border-color); border-radius: .5rem; }
.autonomous-stat strong { font-size: 1.4rem; }
.autonomous-list { list-style: none; padding: 0; display: grid; gap: .5rem; }
.autonomous-list li { padding: .65rem; border: 1px solid var(--border-color); border-radius: .4rem; display: grid; gap: .35rem; }
.autonomous-list li span { color: var(--text-muted); font-size: .9rem; }
.autonomous-policy-row { align-items: flex-start; }
.autonomous-policy-row > div:first-child { display: grid; gap: .25rem; }
.autonomous-form { margin-top: 1rem; padding-top: 1rem; border-top: 1px solid var(--border-color); }
.autonomous-check { display: flex !important; align-items: center; gap: .5rem !important; }
.autonomous-subsections { margin-top: 1.5rem; }
.autonomous-inline-form input { flex: 1; min-width: 200px; }
.autonomous-plan { margin-top: 1rem; }
.autonomous-plan dl { display: grid; grid-template-columns: minmax(120px, 180px) minmax(0, 1fr); gap: .35rem .75rem; overflow-wrap: anywhere; }
.autonomous-plan dd { margin: 0; }
.autonomous-json { white-space: pre-wrap; overflow-wrap: anywhere; max-height: 28rem; overflow: auto; padding: .8rem; background: var(--surface-secondary); border-radius: .4rem; }
.mono { font-family: monospace; }
@media (max-width: 640px) { .autonomous-plan dl { grid-template-columns: 1fr; } }
</style>
