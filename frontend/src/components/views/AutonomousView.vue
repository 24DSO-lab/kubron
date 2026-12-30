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
      <button v-for="item in tabs.filter(item => item.id !== 'audit' || canReadCriticalAudit)" :key="item.id" type="button"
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
      <section v-if="configuration" class="autonomous-subsections">
        <h4>{{ t('autonomous.overview.readinessTitle') }}</h4>
        <div class="autonomous-summary">
          <div class="autonomous-stat"><strong>{{ readiness.activePolicies }}</strong><span>{{ t('autonomous.overview.activePolicies') }}</span></div>
          <div class="autonomous-stat"><strong>{{ readiness.activeProfiles }}</strong><span>{{ t('autonomous.overview.activeProfiles') }}</span></div>
          <div class="autonomous-stat"><strong>{{ readiness.activeBindings }}</strong><span>{{ t('autonomous.overview.activeBindings') }}</span></div>
          <div class="autonomous-stat"><strong>{{ readiness.unresolvedBindings }}</strong><span>{{ t('autonomous.overview.unresolvedBindings') }}</span></div>
        </div>
        <ul v-if="readiness.bindings.length" class="autonomous-list">
          <li v-for="binding in readiness.bindings" :key="binding.id">
            <strong>{{ binding.id }}</strong>
            <span>{{ t('autonomous.overview.profile') }}: {{ binding.profileID }}</span>
            <span>{{ binding.lifecycle }} · {{ binding.profileState }}</span>
          </li>
        </ul>
        <p v-else class="hint">{{ t('autonomous.overview.noBindings') }}</p>
        <section class="autonomous-subsections">
          <h5>{{ t('autonomous.overview.grantExpiryTitle') }}</h5>
          <div v-if="authorizationDiagnosticsBusy" class="hint">{{ t('autonomous.loading') }}</div>
          <template v-else-if="!authorizationDiagnosticsError">
            <div class="autonomous-summary">
              <div class="autonomous-stat"><strong>{{ grantSummary.unexpired }}</strong><span>{{ t('autonomous.overview.grantsUnexpired') }}</span></div>
              <div class="autonomous-stat"><strong>{{ grantSummary.expiringSoon }}</strong><span>{{ t('autonomous.overview.grantsExpiring') }}</span></div>
              <div class="autonomous-stat"><strong>{{ grantSummary.expired }}</strong><span>{{ t('autonomous.overview.grantsExpired') }}</span></div>
              <div class="autonomous-stat"><strong>{{ grantSummary.revoked }}</strong><span>{{ t('autonomous.overview.grantsRevoked') }}</span></div>
            </div>
            <ul v-if="grantSummary.items.length" class="autonomous-list">
              <li v-for="grant in grantSummary.items" :key="grant.id">
                <strong>{{ grant.id }} · {{ grantStatusLabel(grant.status) }}</strong>
                <span>{{ grant.principalID }} · {{ t('autonomous.overview.expiresAt') }}: {{ grant.expiresAt ? (formatDateTime(grant.expiresAt) || t('autonomous.unknown')) : t('autonomous.unknown') }}</span>
              </li>
            </ul>
            <p v-else class="hint">{{ t('autonomous.overview.noGrants') }}</p>
          </template>
          <p v-else class="notice notice-pending">{{ authorizationDiagnosticsError }}</p>
        </section>
        <section class="autonomous-subsections">
          <h5>{{ t('autonomous.overview.localPermissionTitle') }}</h5>
          <p class="hint">{{ t('autonomous.overview.localPermissionScope') }}</p>
          <div v-if="localPermissionDiagnosticsBusy" class="hint">{{ t('autonomous.loading') }}</div>
          <template v-else-if="!localPermissionDiagnosticsError">
            <div class="autonomous-summary">
              <div class="autonomous-stat"><strong>{{ localPermissionSummary.unexpired }}</strong><span>{{ t('autonomous.overview.localPermissionUnexpired') }}</span></div>
              <div class="autonomous-stat"><strong>{{ localPermissionSummary.expiringSoon }}</strong><span>{{ t('autonomous.overview.localPermissionExpiring') }}</span></div>
              <div class="autonomous-stat"><strong>{{ localPermissionSummary.expired }}</strong><span>{{ t('autonomous.overview.localPermissionExpired') }}</span></div>
              <div class="autonomous-stat"><strong>{{ localPermissionSummary.revoked }}</strong><span>{{ t('autonomous.overview.localPermissionRevoked') }}</span></div>
            </div>
            <ul v-if="localPermissionSummary.items.length" class="autonomous-list">
              <li v-for="grant in localPermissionSummary.items" :key="grant.id">
                <strong>{{ grant.id }} · {{ grantStatusLabel(grant.status) }}</strong>
                <span>{{ grant.principalID }} · {{ grant.clusterID }} · {{ t('autonomous.overview.expiresAt') }}: {{ grant.expiresAt ? (formatDateTime(grant.expiresAt) || t('autonomous.unknown')) : t('autonomous.unknown') }}</span>
              </li>
            </ul>
            <p v-else class="hint">{{ t('autonomous.overview.noLocalPermissionGrants') }}</p>
          </template>
          <p v-else class="notice notice-pending">{{ localPermissionDiagnosticsError }}</p>
        </section>
        <p class="notice notice-pending">{{ t('autonomous.overview.authorizationUnknown') }}</p>
      </section>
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
      <section class="autonomous-subsections">
        <h4>{{ t('autonomous.overview.decisionTitle') }}</h4>
        <template v-if="policyDecisionSnapshot">
          <p class="hint">{{ t('autonomous.overview.decisionSource', { id: policyDecisionSnapshot.id, source: policyDecisionSnapshot.sourceLabel }) }}</p>
          <p v-if="policyDecisionSnapshot.stale" class="notice notice-pending">{{ t('autonomous.overview.decisionStale') }}</p>
          <div class="autonomous-summary">
            <div class="autonomous-stat"><strong>{{ policyDecisionSnapshot.decision.mode || t('autonomous.unknown') }}</strong><span>{{ t('autonomous.overview.effectiveMode') }}</span></div>
            <div class="autonomous-stat"><strong>{{ policyDecisionSnapshot.decision.risk ?? t('autonomous.unknown') }}</strong><span>{{ t('autonomous.overview.effectiveRisk') }}</span></div>
            <div class="autonomous-stat"><strong>{{ policyDecisionSnapshot.decision.allowed ? t('autonomous.yes') : t('autonomous.no') }}</strong><span>{{ t('autonomous.overview.allowed') }}</span></div>
            <div class="autonomous-stat"><strong>{{ policyDecisionSnapshot.decision.mutatingAllowed ? t('autonomous.yes') : t('autonomous.no') }}</strong><span>{{ t('autonomous.overview.mutatingAllowed') }}</span></div>
          </div>
          <p v-if="policyDecisionSnapshot.decision.noApplicablePolicy" class="notice notice-pending">{{ t('autonomous.overview.noApplicablePolicy') }}</p>
          <h5>{{ t('autonomous.overview.actionDecisions') }}</h5>
          <ul class="autonomous-list">
            <li v-for="action in policyDecisionSnapshot.actions" :key="action.id + '@' + action.version">
              <strong>{{ action.id }}@{{ action.version }}</strong>
              <span>{{ action.mode }} · {{ t('autonomous.overview.allowed') }}: {{ action.allowed ? t('autonomous.yes') : t('autonomous.no') }} · {{ t('autonomous.overview.mutatingAllowed') }}: {{ action.mutatingAllowed ? t('autonomous.yes') : t('autonomous.no') }}</span>
              <span v-if="action.reasonCodes.length">{{ t('autonomous.overview.reasonCodes') }}: {{ action.reasonCodes.join(', ') }}</span>
              <span v-if="action.unknownInputs.length">{{ t('autonomous.overview.unknownInputs') }}: {{ action.unknownInputs.join(', ') }}</span>
            </li>
          </ul>
          <details><summary>{{ t('autonomous.overview.decisionDetails') }}</summary>
            <pre class="autonomous-json">{{ JSON.stringify(policyDecisionSnapshot.raw, null, 2) }}</pre>
          </details>
        </template>
        <p v-else class="hint">{{ t('autonomous.overview.noDecision') }}</p>
        <p class="notice notice-pending">{{ t('autonomous.overview.decisionBoundary') }}</p>
      </section>
      <p class="notice notice-pending">{{ t('autonomous.overview.noExecutionClaim') }}</p>

      <section v-if="autonomousStatus" class="autonomous-subsections">
        <h4>{{ t('autonomous.overview.autonomousStatus') }}</h4>
        <div class="autonomous-summary">
          <div class="autonomous-stat"><strong :class="{ 'status-good': autonomousStatus.processorActive, 'status-bad': !autonomousStatus.processorActive }">{{ autonomousStatus.processorActive ? t('autonomous.yes') : t('autonomous.no') }}</strong><span>{{ t('autonomous.overview.processorActive') }}</span></div>
          <div class="autonomous-stat"><strong :class="{ 'status-good': autonomousStatus.workerRunning, 'status-bad': !autonomousStatus.workerRunning }">{{ autonomousStatus.workerRunning ? t('autonomous.yes') : t('autonomous.no') }}</strong><span>{{ t('autonomous.overview.workerRunning') }}</span></div>
          <div class="autonomous-stat"><strong>{{ autonomousStatus.triggerSources }}</strong><span>{{ t('autonomous.overview.triggerSources') }}</span></div>
          <div class="autonomous-stat"><strong>{{ autonomousStatus.enabledSources }}</strong><span>{{ t('autonomous.overview.enabledSources') }}</span></div>
          <div class="autonomous-stat"><strong :class="{ 'status-bad': autonomousStatus.pendingReceipts > 0 }">{{ autonomousStatus.pendingReceipts }}</strong><span>{{ t('autonomous.overview.pendingReceipts') }}</span></div>
        </div>
        <p v-if="autonomousStatus.workerReason" class="hint">{{ autonomousStatus.workerReason }}</p>
        <div class="actions">
          <button v-if="!autonomousStatus.workerRunning" class="btn btn-secondary" type="button" :disabled="workerBusy" @click="startWorker">{{ t('autonomous.overview.startWorker') }}</button>
          <button v-else class="btn btn-secondary" type="button" :disabled="workerBusy" @click="stopWorker">{{ t('autonomous.overview.stopWorker') }}</button>
        </div>
      </section>
    </section>

    <section v-else-if="tab === 'targets'" class="panel">
      <div class="autonomous-section-head"><div><h3>{{ t('autonomous.targets.title') }}</h3><p class="hint">{{ t('autonomous.targets.explanation') }}</p></div>
        <button class="btn btn-secondary" type="button" :disabled="targetBusy" @click="loadTargetGroups">{{ t('autonomous.refresh') }}</button></div>
      <ul v-if="targetGroups.length" class="autonomous-list"><li v-for="group in targetGroups" :key="group.ID">
        <strong>{{ group.Name }} · {{ group.ID }}</strong><span>{{ group.Owner.Kind }} · {{ group.State }} · {{ t('autonomous.revision') }} {{ group.Revision }}</span>
        <div class="actions">
          <button class="btn btn-sm btn-secondary" type="button" :disabled="targetBusy" @click="beginTargetGroupEdit(group)">{{ t('autonomous.targets.editGroup') }}</button>
          <button v-if="group.State === 'active'" class="btn btn-sm btn-danger" type="button" :disabled="targetBusy" @click="deactivateTargetGroup(group)">{{ t('autonomous.targets.deactivateGroup') }}</button>
          <button class="btn btn-sm btn-secondary" type="button" :disabled="targetBusy" @click="previewTargetGroup(group)">{{ t('autonomous.targets.preview') }}</button>
          <button class="btn btn-sm btn-secondary" type="button" :disabled="targetBusy || group.State !== 'active'" @click="createTargetSnapshot(group)">{{ t('autonomous.targets.snapshot') }}</button>
        </div>
      </li></ul>
      <p v-else class="hint">{{ t('autonomous.targets.empty') }}</p>
      <pre v-if="targetReport" class="autonomous-json">{{ JSON.stringify(targetReport, null, 2) }}</pre>
      <section v-if="targetSnapshot" class="autonomous-subsections">
        <h4>{{ t('autonomous.targets.snapshotReady') }}</h4><p class="mono">{{ targetSnapshot.ID }}</p>
        <p>{{ t('autonomous.targets.targetCount', { count: targetSnapshot.Targets.length }) }}</p>
        <label><span>{{ t('autonomous.targets.loadSnapshot') }}</span><input v-model.trim="snapshotLookupID" class="form-input" /></label>
        <button class="btn btn-secondary" type="button" :disabled="targetBusy || !snapshotLookupID" @click="loadTargetSnapshot">{{ t('autonomous.targets.load') }}</button>
        <p class="hint">{{ t('autonomous.targets.planEditorMoved') }}</p>
      </section>
      <form v-if="selectedOwner" class="autonomous-form" @submit.prevent="saveTargetGroup">
        <h4>{{ targetGroupEditing ? t('autonomous.targets.editGroupTitle') : t('autonomous.targets.createGroup') }}</h4>
        <label><span>{{ t('autonomous.targets.groupName') }}</span><input v-model.trim="targetGroupForm.name" class="form-input" required /></label>
        <label><span>{{ t('autonomous.targets.selectorDefinition') }}</span>
          <textarea v-model="targetGroupForm.selectorJSON" class="form-input autonomous-selector-editor" rows="12" spellcheck="false" required />
        </label>
        <p class="hint">{{ t('autonomous.targets.selectorHelp') }}</p>
        <div class="actions">
          <button class="btn" type="submit" :disabled="targetBusy || !selectedOwner">{{ targetGroupEditing ? t('autonomous.save') : t('autonomous.targets.createGroup') }}</button>
          <button v-if="targetGroupEditing" class="btn btn-secondary" type="button" :disabled="targetBusy" @click="beginTargetGroupCreate">{{ t('autonomous.cancel') }}</button>
        </div>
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
            <option value="observe">{{ t('autonomous.modes.observe') }}</option><option value="assisted">{{ t('autonomous.modes.assisted') }}</option><option value="autonomous">{{ t('autonomous.modes.autonomous') }}</option>
          </select>
        </label>
        <label><span>{{ t('autonomous.policies.maxRisk') }}</span>
          <input v-model.number="form.maxRisk" class="form-input" type="number" min="0" max="100" required />
        </label>
        <label class="autonomous-check"><input v-model="form.requireVerification" type="checkbox" /><span>{{ t('autonomous.policies.requireVerification') }}</span></label>
        <label class="autonomous-check"><input v-model="form.requireRecovery" type="checkbox" /><span>{{ t('autonomous.policies.requireRecovery') }}</span></label>
        <label class="autonomous-check"><input v-model="form.requireAudit" type="checkbox" /><span>{{ t('autonomous.policies.requireAudit') }}</span></label>
        <p class="hint">{{ t('autonomous.policies.modeIsCeiling') }}</p>
        <details class="autonomous-advanced">
          <summary>{{ t('autonomous.advancedConstraints') }}</summary>
          <p class="hint">{{ t('autonomous.advancedConstraintsHelp') }}</p>
          <textarea v-model="form.advancedJSON" class="form-input autonomous-selector-editor" rows="12" spellcheck="false" />
        </details>
        <div class="actions">
          <button class="btn" type="submit" :disabled="busy || !canManagePolicies">{{ t('autonomous.save') }}</button>
          <button class="btn btn-secondary" type="button" :disabled="busy" @click="editing = null">{{ t('autonomous.cancel') }}</button>
        </div>
      </form>
      <div v-if="configuration" class="autonomous-subsections">
        <h4>{{ t('autonomous.profiles.title') }}</h4>
        <button class="btn btn-sm" type="button" :disabled="busy || !canManagePolicies" @click="beginProfileCreate">{{ t('autonomous.profiles.create') }}</button>
        <ul class="autonomous-list"><li v-for="profile in configuration.profiles" :key="profile.ID">
          <div class="autonomous-policy-row"><div><strong>{{ profile.ID }}</strong><span>{{ profile.Constraints.ModeCeiling }} · {{ t('autonomous.revision') }} {{ profile.Revision }} · {{ profile.Lifecycle }}</span></div>
            <div class="actions">
              <button class="btn btn-sm btn-secondary" type="button" :disabled="busy || !canManagePolicies" @click="beginProfileEdit(profile)">{{ t('autonomous.profiles.edit') }}</button>
              <button v-if="profile.Lifecycle === 'active'" class="btn btn-sm btn-danger" type="button" :disabled="busy || !canManagePolicies" @click="deactivateProfile(profile)">{{ t('autonomous.profiles.deactivate') }}</button>
            </div>
          </div>
        </li></ul>
        <form v-if="profileEditing" class="autonomous-form" @submit.prevent="saveProfile">
          <h5>{{ profileEditing.id ? t('autonomous.profiles.editTitle') : t('autonomous.profiles.createTitle') }}</h5>
          <label><span>{{ t('autonomous.policies.modeCeiling') }}</span><select v-model="profileForm.modeCeiling" class="form-input">
            <option value="observe">{{ t('autonomous.modes.observe') }}</option><option value="assisted">{{ t('autonomous.modes.assisted') }}</option><option value="autonomous">{{ t('autonomous.modes.autonomous') }}</option>
          </select></label>
          <label><span>{{ t('autonomous.policies.maxRisk') }}</span><input v-model.number="profileForm.maxRisk" class="form-input" type="number" min="0" max="100" required /></label>
          <label class="autonomous-check"><input v-model="profileForm.requireVerification" type="checkbox" /><span>{{ t('autonomous.policies.requireVerification') }}</span></label>
          <label class="autonomous-check"><input v-model="profileForm.requireRecovery" type="checkbox" /><span>{{ t('autonomous.policies.requireRecovery') }}</span></label>
          <label class="autonomous-check"><input v-model="profileForm.requireAudit" type="checkbox" /><span>{{ t('autonomous.policies.requireAudit') }}</span></label>
          <details class="autonomous-advanced">
            <summary>{{ t('autonomous.advancedConstraints') }}</summary>
            <p class="hint">{{ t('autonomous.advancedConstraintsHelp') }}</p>
            <textarea v-model="profileForm.advancedJSON" class="form-input autonomous-selector-editor" rows="12" spellcheck="false" />
          </details>
          <div class="actions"><button class="btn" type="submit" :disabled="busy || !canManagePolicies">{{ t('autonomous.save') }}</button><button class="btn btn-secondary" type="button" @click="profileEditing = null">{{ t('autonomous.cancel') }}</button></div>
        </form>
        <h4>{{ t('autonomous.bindings.title') }}</h4>
        <button class="btn btn-sm" type="button" :disabled="busy || !canManagePolicies || !configuration.profiles.some(p => p.Lifecycle === 'active')" @click="beginBindingCreate">{{ t('autonomous.bindings.create') }}</button>
        <ul class="autonomous-list"><li v-for="binding in configuration.bindings" :key="binding.ID">
          <div class="autonomous-policy-row"><div><strong>{{ binding.ID }}</strong><span>{{ binding.ProfileID }} → {{ binding.Scope.Kind }} · {{ t('autonomous.revision') }} {{ binding.Revision }} · {{ binding.Lifecycle }}</span></div>
            <div class="actions">
              <button class="btn btn-sm btn-secondary" type="button" :disabled="busy || !canManagePolicies" @click="beginBindingEdit(binding)">{{ t('autonomous.bindings.edit') }}</button>
              <button v-if="binding.Lifecycle === 'active'" class="btn btn-sm btn-danger" type="button" :disabled="busy || !canManagePolicies" @click="deactivateBinding(binding)">{{ t('autonomous.bindings.deactivate') }}</button>
            </div>
          </div>
        </li></ul>
        <form v-if="bindingEditing" class="autonomous-form" @submit.prevent="saveBinding">
          <h5>{{ bindingEditing.id ? t('autonomous.bindings.editTitle') : t('autonomous.bindings.createTitle') }}</h5>
          <label><span>{{ t('autonomous.bindings.profile') }}</span><select v-model="bindingForm.profileID" class="form-input" required>
            <option v-for="profile in configuration.profiles.filter(p => p.Lifecycle === 'active')" :key="profile.ID" :value="profile.ID">{{ profile.ID }}</option>
          </select></label>
          <label><span>{{ t('autonomous.bindings.scope') }}</span><select v-model="bindingForm.scopeKind" class="form-input">
            <option value="organization">{{ t('autonomous.policies.scopeOrganization') }}</option><option value="cluster">{{ t('autonomous.bindings.scopeCluster') }}</option><option value="namespace">{{ t('autonomous.bindings.scopeNamespace') }}</option><option value="target_group">{{ t('autonomous.bindings.scopeTargetGroup') }}</option>
          </select></label>
          <label v-if="['cluster','namespace'].includes(bindingForm.scopeKind)"><span>{{ t('autonomous.policies.clusterId') }}</span><input v-model.trim="bindingForm.clusterID" class="form-input" required /></label>
          <label v-if="bindingForm.scopeKind === 'namespace'"><span>{{ t('autonomous.bindings.namespace') }}</span><input v-model.trim="bindingForm.namespace" class="form-input" required /></label>
          <label v-if="bindingForm.scopeKind === 'target_group'"><span>{{ t('autonomous.bindings.targetGroupID') }}</span><input v-model.trim="bindingForm.targetGroupID" class="form-input" required /></label>
          <div class="actions"><button class="btn" type="submit" :disabled="busy || !canManagePolicies">{{ t('autonomous.save') }}</button><button class="btn btn-secondary" type="button" @click="bindingEditing = null">{{ t('autonomous.cancel') }}</button></div>
        </form>
      </div>
    </section>

    <section v-else-if="tab === 'identities'" class="panel">
      <h3>{{ t('autonomous.identities.title') }}</h3>
      <p>{{ t('autonomous.identities.description') }}</p>
      <button class="btn" type="button" @click="emit('navigate', 'technical-identities')">{{ t('autonomous.identities.open') }}</button>

      <section class="autonomous-subsections">
        <h4>{{ t('autonomous.identities.scaleGrantTitle') }}</h4>
        <p class="hint">{{ t('autonomous.identities.scaleGrantHelp') }}</p>
        <form class="autonomous-form" @submit.prevent="createSourceScaleGrant">
          <label><span>{{ t('autonomous.identities.principalId') }}</span><input v-model="sourceScaleGrantForm.principalID" class="form-input" :placeholder="t('autonomous.identities.principalIdPlaceholder')" /></label>
          <label><span>{{ t('autonomous.identities.clusterId') }}</span><input v-model="sourceScaleGrantForm.clusterID" class="form-input" :placeholder="t('autonomous.identities.clusterIdPlaceholder')" /></label>
          <label><span>{{ t('autonomous.identities.expiresAt') }}</span><input v-model="sourceScaleGrantForm.expiresAt" class="form-input" /></label>
          <label><span>{{ t('autonomous.identities.mutationId') }}</span><input v-model="sourceScaleGrantForm.mutationID" class="form-input" /></label>
          <button class="btn" type="submit" :disabled="sourceScaleGrantBusy">{{ sourceScaleGrantBusy ? t('autonomous.loading') : t('autonomous.identities.createGrant') }}</button>
        </form>

        <div v-if="sourceScaleGrants.length" class="autonomous-list">
          <h4>{{ t('autonomous.identities.existingGrants') }}</h4>
          <ul>
            <li v-for="g in sourceScaleGrants" :key="g.id">{{ g.id }} · {{ g.State }} · {{ g.ExpiresAt }}</li>
          </ul>
        </div>
        <button v-if="sourceScaleGrantForm.principalID" class="btn btn-secondary" type="button" :disabled="sourceScaleGrantBusy" @click="loadSourceScaleGrants">{{ t('autonomous.refresh') }}</button>
      </section>
    </section>

    <section v-else-if="tab === 'plans'" class="panel">
      <div class="autonomous-section-head">
        <div><h3>{{ t('autonomous.plans.title') }}</h3><p class="hint">{{ t('autonomous.plans.lookupHelp') }}</p></div>
        <button class="btn btn-secondary" type="button" :disabled="planCatalogBusy" @click="loadPlanCatalog">{{ t('autonomous.refresh') }}</button>
      </div>
      <section class="autonomous-plan-editor">
        <h4>{{ t('autonomous.plans.editorTitle') }}</h4>
        <p class="hint">{{ t('autonomous.plans.editorHelp') }}</p>
        <p v-if="planCatalog" class="hint mono">{{ t('autonomous.plans.catalogVersion') }}: {{ planCatalog.version }}</p>
        <p v-if="planCatalogBusy" class="hint">{{ t('autonomous.loading') }}</p>
        <p v-else-if="planCatalog && !planCatalog.operations.length" class="hint">{{ t('autonomous.plans.noOperations') }}</p>
        <div v-if="planCatalog?.operations.length" class="autonomous-form">
          <label><span>{{ t('autonomous.plans.targetSnapshot') }}</span><input v-model.trim="planSnapshotID" class="form-input" required /></label>
          <label><span>{{ t('autonomous.plans.sourcePrincipal') }}</span><input v-model.trim="planPrincipalID" class="form-input" required /></label>
          <label><span>{{ t('autonomous.plans.operation') }}</span>
            <select v-model="selectedOperationKey" class="form-input" @change="resetActionInputs">
              <option v-for="operation in planCatalog.operations" :key="operationKey(operation)" :value="operationKey(operation)">{{ operation.id }}@{{ operation.version }}</option>
            </select>
          </label>
          <div v-for="action in editorActions" :key="actionKey(action)" class="autonomous-action-editor">
            <div class="autonomous-section-head">
              <strong>{{ action.id }}@{{ action.version }}</strong>
              <span>{{ executionClassText(action.executionClass) }} · {{ t('autonomous.plans.risk') }} {{ action.risk.level }} ({{ action.risk.score }})</span>
            </div>
            <p class="hint">{{ t('autonomous.plans.schemaHelp') }}</p>
            <details><summary>{{ t('autonomous.plans.inputSchema') }}</summary><pre class="autonomous-json">{{ JSON.stringify(action.inputSchema, null, 2) }}</pre></details>
            <SchemaInputEditor :schema="action.inputSchema" :model-value="actionInputValue(action)" :label="action.id"
              @update:model-value="setActionInput(action, $event)" />
          </div>
          <div class="actions">
            <button v-if="!pendingDraft" class="btn" type="button" :disabled="planBusy || !canOperate || !planSnapshotID || !planPrincipalID" @click="savePlanDraft">{{ t('autonomous.plans.createDraft') }}</button>
            <button v-else class="btn" type="button" :disabled="planBusy || !canOperate || !draftNeedsUpdate" @click="savePlanDraft">{{ t('autonomous.plans.updateDraft') }}</button>
            <button v-if="pendingDraft" class="btn btn-primary" type="button" :disabled="planBusy || !canOperate || draftNeedsUpdate" @click="commitPlanDraft">{{ t('autonomous.plans.commitDraft') }}</button>
          </div>
          <p v-if="!canOperate" class="hint">{{ t('autonomous.plans.approvalPermission') }}</p>
        </div>
        <section v-if="pendingDraft" class="autonomous-subsections">
          <h4>{{ t('autonomous.plans.draftPreview') }}</h4>
          <p class="mono">{{ pendingDraft.ID }} · {{ t('autonomous.revision') }} {{ pendingDraft.Revision }}</p>
          <p class="notice notice-pending">{{ t('autonomous.plans.draftPending') }}</p>
          <p v-if="draftNeedsUpdate" class="hint">{{ t('autonomous.plans.draftHasUnappliedChanges') }}</p>
          <pre class="autonomous-json">{{ JSON.stringify(pendingDraft.Payload, null, 2) }}</pre>
        </section>
      </section>
      <h4>{{ t('autonomous.plans.lookupCommitted') }}</h4>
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
        <button class="btn btn-secondary" type="button" :disabled="runBusy" @click="() => loadRuns()">{{ t('autonomous.refresh') }}</button>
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
      <div class="autonomous-section-head">
        <div><h3>{{ t('autonomous.audit.title') }}</h3><p class="hint">{{ t('autonomous.audit.description') }}</p></div>
        <button class="btn btn-secondary" type="button" :disabled="criticalAuditBusy" @click="loadCriticalAudit()">{{ t('autonomous.refresh') }}</button>
      </div>
      <label class="autonomous-field">
        <span>{{ t('autonomous.audit.ownerScope') }}</span>
        <select v-model="selectedOwnerKey" class="form-input" :disabled="criticalAuditBusy || !owners.length" @change="ownerChanged">
          <option v-for="owner in owners" :key="ownerKey(owner)" :value="ownerKey(owner)">{{ ownerLabel(owner) }}</option>
        </select>
      </label>
      <form class="autonomous-audit-filters" @submit.prevent="loadCriticalAudit()">
        <input v-model.trim="criticalAuditFilter" class="form-input" type="search"
          :placeholder="t('autonomous.audit.filter')" :aria-label="t('autonomous.audit.filter')" maxlength="128" />
        <input v-model.trim="criticalAuditResourceFilter" class="form-input" type="search"
          :placeholder="t('autonomous.audit.resourceID')" :aria-label="t('autonomous.audit.resourceID')" maxlength="128" />
        <select v-model="criticalAuditResultFilter" class="form-input" :aria-label="t('autonomous.audit.anyResult')">
          <option value="">{{ t('autonomous.audit.anyResult') }}</option>
          <option value="pending">{{ criticalAuditResultLabel('pending') }}</option>
          <option value="succeeded">{{ criticalAuditResultLabel('succeeded') }}</option>
          <option value="failed">{{ criticalAuditResultLabel('failed') }}</option>
          <option value="unknown">{{ criticalAuditResultLabel('unknown') }}</option>
        </select>
        <input v-model.trim="criticalAuditResourceTypeFilter" class="form-input" type="search"
          :placeholder="t('autonomous.audit.anyResourceType')" :aria-label="t('autonomous.audit.anyResourceType')" maxlength="128" />
        <select v-model="criticalAuditActorKindFilter" class="form-input" :aria-label="t('autonomous.audit.anyActorKind')">
          <option value="">{{ t('autonomous.audit.anyActorKind') }}</option>
          <option value="user">{{ t('autonomous.audit.actorKind.user') }}</option><option value="service">{{ t('autonomous.audit.actorKind.service') }}</option><option value="system">{{ t('autonomous.audit.actorKind.system') }}</option>
        </select>
        <button class="btn btn-secondary" type="submit" :disabled="criticalAuditBusy">{{ t('autonomous.audit.applyFilters') }}</button>
      </form>
      <p v-if="criticalAuditBusy" class="hint">{{ t('autonomous.audit.loading') }}</p>
      <ul v-if="!criticalAuditBusy && filteredCriticalAudit.length" class="autonomous-list">
        <li v-for="entry in filteredCriticalAudit" :key="entry.eventId">
          <div class="autonomous-policy-row">
            <div><strong>{{ entry.action }} · {{ criticalAuditResultLabel(entry.result) }}</strong>
              <span>{{ entry.resourceType }} / {{ entry.resourceId }}</span>
              <span>{{ t('autonomous.audit.actor') }}: {{ entry.actorKind }} · {{ entry.actorId }}</span>
              <span>{{ entry.occurredAt }} · {{ t('autonomous.audit.expectedRevision') }} {{ entry.expectedRevision }}</span>
              <span v-if="entry.resourceRevision !== undefined">{{ t('autonomous.audit.resourceRevision') }} {{ entry.resourceRevision }}</span>
              <span v-if="entry.reasonCode">{{ t('autonomous.audit.reason') }}: {{ entry.reasonCode }}</span>
              <span v-if="entry.result === 'pending'" class="notice notice-pending">{{ t('autonomous.audit.pendingHelp') }}</span>
            </div>
          </div>
          <details><summary>{{ entry.eventId }} · {{ t('autonomous.audit.requestDigest') }}</summary>
            <code class="mono">{{ entry.requestDigest }}</code>
          </details>
        </li>
      </ul>
      <p v-else-if="!criticalAuditBusy" class="hint">{{ t('autonomous.audit.empty') }}</p>
      <button v-if="criticalAuditPage?.hasMore" class="btn btn-secondary" type="button" :disabled="criticalAuditBusy" @click="loadMoreCriticalAudit">{{ t('autonomous.audit.more') }}</button>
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
            <div><strong>{{ source.id }}</strong><span>{{ source.state }} · {{ source.sourceType }} · {{ source.principal.ID }}</span>
              <span>{{ source.keyId }} · {{ t('autonomous.revision') }} {{ source.revision }} · {{ t('autonomous.triggers.eventCount', { count: source.allowedEvents.length }) }}</span></div>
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
import { buildPlanDraftPayload, PlanEditorError, schemaInputTemplate } from './planEditor'
import SchemaInputEditor from './SchemaInputEditor.vue'
import { useI18n } from 'vue-i18n'
import { callApp, type AppMethodArgs } from '../../platform/api'
import { errorText } from '../../composables/errorText'
import { formatDateTime } from '../../i18n/format'
import { can } from '../../composables/useAuth'
import { summarizeAutonomyConfiguration, summarizeAuthorizationGrants, summarizeLocalPermissionGrants } from './autonomousReadiness'
import { organizationOwnerFor } from './autonomousScope'
import { Perm } from '../../types/auth'

interface OwnerOption { kind: string; orgId: string; teamId?: string }
interface PolicyRow { ID: string; Owner: Record<string, unknown>; Scope: Record<string, unknown>; Constraints: Record<string, unknown>; Revision: number; Lifecycle: string }
interface Configuration { policies: PolicyRow[]; profiles: Array<Record<string, any>>; bindings: Array<Record<string, any>> }
interface PlanView { id: string; digest: string; owner: { kind: string; organization_id: string }; committed_at: string; payload: Record<string, unknown> }
interface CatalogRef { id: string; version: number }
interface CatalogSchema { version: number; type: string; properties?: Record<string, CatalogSchema>; required?: string[]; items?: CatalogSchema; enum?: string[]; default?: unknown; hasDefault?: boolean; minimum?: number }
interface CatalogAction { id: string; version: number; executionClass: string; risk: { level: string; score: number }; inputSchema: CatalogSchema }
interface CatalogOperation { id: string; version: number; actions: CatalogRef[] }
interface PlanCatalogView { version: string; operations: CatalogOperation[]; actions: CatalogAction[] }
interface PlanDraftView { ID: string; Revision: number; Payload: Record<string, unknown>; InputPayload: Record<string, unknown> }
const { t } = useI18n()
function grantStatusLabel(status: string): string {
  switch (status) {
    case 'unexpired': return t('autonomous.overview.grantStatus.unexpired')
    case 'expiring-soon': return t('autonomous.overview.grantStatus.expiring-soon')
    case 'expired': return t('autonomous.overview.grantStatus.expired')
    case 'revoked': return t('autonomous.overview.grantStatus.revoked')
    case 'principal-inactive': return t('autonomous.overview.grantStatus.principal-inactive')
    case 'principal-stale': return t('autonomous.overview.grantStatus.principal-stale')
    default: return t('autonomous.overview.grantStatus.unknown')
  }
}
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
const workerBusy = ref(false)
const error = ref('')
const notice = ref('')
const owners = ref<OwnerOption[]>([])
const selectedOwnerKey = ref('')
// Invalidate in-flight reads and mutations whenever the selected tenant scope changes.
const ownerScopeGeneration = ref(0)
const runDetailGeneration = ref(0)
const runListRequestGeneration = ref(0)
const planDetailGeneration = ref(0)
const attemptDetailGeneration = ref(0)
const targetRequestGeneration = ref(0)
const targetGroupListGeneration = ref(0)
const criticalAuditRequestGeneration = ref(0)
const authorizationDiagnosticsRequestGeneration = ref(0)
const ownerListRequestGeneration = ref(0)
const triggerSourceRequestGeneration = ref(0)
const triggerReceiptRequestGeneration = ref(0)
const configurationRequestGeneration = ref(0)
function ownerScopeIsCurrent(generation = ownerScopeGeneration.value, key = selectedOwnerKey.value) {
  return () => generation === ownerScopeGeneration.value && key === selectedOwnerKey.value
}
const configuration = ref<Configuration | null>(null)
const autonomousStatus = ref<{
  processorActive: boolean
  workerRunning: boolean
  triggerSources: number
  enabledSources: number
  pendingReceipts: number
  workerReason: string
} | null>(null)
const sourceScaleGrants = ref<Array<Record<string, any>>>([])
const sourceScaleGrantBusy = ref(false)
const sourceScaleGrantForm = reactive({
  principalID: '',
  clusterID: '',
  expiresAt: '',
  mutationID: '',
})
const readiness = computed(() => summarizeAutonomyConfiguration(configuration.value))
const authorizationGrants = ref<Array<Record<string, any>>>([])
const authorizationDiagnosticsBusy = ref(false)
const authorizationDiagnosticsError = ref('')
const grantSummary = computed(() => summarizeAuthorizationGrants(authorizationGrants.value, Date.now()))
const localPermissionGrants = ref<Array<Record<string, any>>>([])
const localPermissionDiagnosticsBusy = ref(false)
const localPermissionDiagnosticsError = ref('')
const localPermissionSummary = computed(() => summarizeLocalPermissionGrants(localPermissionGrants.value, Date.now()))
const editing = ref<{ id?: string; revision?: number; constraints?: Record<string, any> } | null>(null)
const form = reactive({ scopeKind: 'organization', clusterId: '', modeCeiling: 'observe', maxRisk: 0, requireVerification: true, requireRecovery: true, requireAudit: true, advancedJSON: '{}' })
const profileEditing = ref<{ id?: string; revision?: number; constraints?: Record<string, any> } | null>(null)
const profileForm = reactive({ modeCeiling: 'observe', maxRisk: 0, requireVerification: true, requireRecovery: true, requireAudit: true, advancedJSON: '{}' })
const bindingEditing = ref<{ id?: string; revision?: number } | null>(null)
const bindingForm = reactive({ profileID: '', scopeKind: 'organization', clusterID: '', namespace: '', targetGroupID: '' })
const planID = ref('')
const planData = ref<PlanView | null>(null)
const approvalState = ref<Record<string, any> | null>(null)
const runReceipt = ref<unknown>(null)
const planCatalog = ref<PlanCatalogView | null>(null)
const planCatalogBusy = ref(false)
const selectedOperationKey = ref('')
const actionInputJSON = reactive<Record<string, string>>({})
const planSnapshotID = ref('')
const planPrincipalID = ref('')
const pendingDraft = ref<PlanDraftView | null>(null)
const mutationKeys = new Map<string, string>()
const triggerSources = ref<Array<Record<string, any>>>([])
const triggerReceipts = ref<Array<Record<string, any>>>([])
const selectedTriggerSource = ref<Record<string, any> | null>(null)
const receiptsBusy = ref(false)
const sourceBusy = ref(false)
const sourceEditing = ref(false)
const sourceForm = reactive({ id: '', sourceType: '', principalID: '', keyId: '', publicKeyBase64: '', allowedEvents: '[]', mappings: '{}', targetBindings: '{}', maxEventAgeSeconds: 3600, rateLimitPerMinute: 60, state: 'disabled', expectedRevision: 0 })
const runBusy = ref(false)
const runPage = ref<{ items: Array<Record<string, any>>; nextCursor: { createdAt?: string; id?: string } } | null>(null)
const selectedRun = ref<Record<string, any> | null>(null)
const selectedSteps = ref<Array<Record<string, any>>>([])
const attemptDetail = ref<unknown>(null)
const criticalAuditBusy = ref(false)
const criticalAuditPage = ref<{ items: Array<Record<string, any>>; nextCursor: string; hasMore: boolean } | null>(null)
const criticalAuditFilter = ref('')
const criticalAuditResourceFilter = ref('')
const criticalAuditResultFilter = ref('')
const criticalAuditResourceTypeFilter = ref('')
const criticalAuditActorKindFilter = ref('')
const filteredCriticalAudit = computed(() => criticalAuditPage.value?.items ?? [])

const targetBusy = ref(false)
const targetGroups = ref<Array<Record<string, any>>>([])
const targetReport = ref<unknown>(null)
const targetSnapshot = ref<Record<string, any> | null>(null)
const snapshotLookupID = ref('')
const targetGroupEditing = ref<{ id: string; revision: number; sharing: Record<string, unknown> } | null>(null)
const targetGroupForm = reactive({ name: '', selectorJSON: '{\n  "Members": [],\n  "Queries": []\n}' })
function targetOwnerPayload(owner: OwnerOption) { return { Kind: owner.kind, OrgID: owner.orgId, TeamID: owner.teamId ?? '' } }


const canManagePolicies = computed(() => can(Perm.UsersManage) || can(Perm.ClusterManage))
const canOperate = computed(() => can(Perm.Operate))
const canReadCriticalAudit = computed(() => can(Perm.AuditRead) || (selectedOwner.value?.kind === 'team' && can(Perm.ClusterManage)))
const selectedOwner = computed(() => owners.value.find(x => ownerKey(x) === selectedOwnerKey.value) ?? null)
const organizationOwner = computed(() => organizationOwnerFor(selectedOwner.value, owners.value))
function ownerKey(owner: OwnerOption) { return [owner.kind, owner.orgId, owner.teamId ?? ''].join('|') }
function ownerLabel(owner: OwnerOption) { return owner.kind === 'team' ? `${owner.orgId} / ${owner.teamId}` : owner.orgId }
function ownerPayload(owner: OwnerOption) { return { Kind: owner.kind, OrganizationID: owner.orgId, TeamID: owner.teamId ?? '' } }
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
  const generation = ownerScopeGeneration.value
  const request = ++ownerListRequestGeneration.value
  const values = await callApp('ListTechnicalIdentityOwnerScopes') as OwnerOption[]
  if (generation !== ownerScopeGeneration.value || request !== ownerListRequestGeneration.value) return
  owners.value = values
  if (!selectedOwnerKey.value && values.length) selectedOwnerKey.value = ownerKey(values[0])
}
async function ownerChanged() {
  ownerScopeGeneration.value += 1
  configurationRequestGeneration.value += 1
  ownerListRequestGeneration.value += 1
  triggerSourceRequestGeneration.value += 1
  triggerReceiptRequestGeneration.value += 1
  authorizationDiagnosticsRequestGeneration.value += 1
  runDetailGeneration.value += 1
  targetRequestGeneration.value += 1
  loading.value = false
  busy.value = false
  planBusy.value = false
  runBusy.value = false
  targetBusy.value = false
  authorizationDiagnosticsBusy.value = false
  localPermissionDiagnosticsBusy.value = false
  criticalAuditBusy.value = false
  sourceBusy.value = false
  receiptsBusy.value = false
  triggerReceipts.value = []
  selectedTriggerSource.value = null
  sourceEditing.value = false
  configuration.value = null
  authorizationGrants.value = []
  localPermissionGrants.value = []
  runPage.value = null
  selectedRun.value = null
  selectedSteps.value = []
  attemptDetail.value = null
  planData.value = null
  approvalState.value = null
  runReceipt.value = null
  pendingDraft.value = null
  planID.value = ''
  planSnapshotID.value = ''
  planPrincipalID.value = ''
  criticalAuditPage.value = null
  targetGroups.value = []
  targetReport.value = null
  targetSnapshot.value = null
  triggerReceipts.value = []
  selectedTriggerSource.value = null
  beginTargetGroupCreate()
  await Promise.all([
    loadConfiguration(),
    loadAuthorizationDiagnostics(),
    loadRuns(),
    loadTargetGroups(),
    loadTriggerSources(),
    ...(tab.value === 'audit' ? [loadCriticalAudit()] : []),
  ])
}
async function loadAuthorizationDiagnostics() {
  const generation = ownerScopeGeneration.value
  const request = ++authorizationDiagnosticsRequestGeneration.value
  const owner = selectedOwner.value
  const isCurrent = () => generation === ownerScopeGeneration.value && request === authorizationDiagnosticsRequestGeneration.value && ownerKey(owner ?? { kind: '', orgId: '' }) === selectedOwnerKey.value
  authorizationGrants.value = []
  authorizationDiagnosticsError.value = ''
  localPermissionGrants.value = []
  localPermissionDiagnosticsError.value = ''
  if (!owner) return
  authorizationDiagnosticsBusy.value = true
  let principals: Array<Record<string, any>> = []
  try {
    principals = await callApp('ListTechnicalIdentities', {
      Kind: owner.kind, OrgID: owner.orgId, TeamID: owner.teamId ?? '',
    }) as Array<Record<string, any>>
  } catch (e) {
    if (isCurrent()) {
      authorizationDiagnosticsError.value = errorText(e)
      authorizationDiagnosticsBusy.value = false
    }
    principals = []
  }
  if (!isCurrent()) return
  try {
    const batches = await Promise.all(principals.map(async principal => {
      const grants = await callApp('ListTechnicalIdentityGrants', {
        Kind: principal.Kind ?? principal.kind,
        ID: principal.ID ?? principal.id,
        OrgID: principal.OrgID ?? principal.orgId,
        TeamID: principal.TeamID ?? principal.teamId ?? '',
      }) as Array<Record<string, any>>
      return grants.map(grant => ({
        ...grant,
        principalID: principal.ID ?? principal.id ?? '',
        principalState: principal.State ?? principal.state ?? 'unknown',
        principalRevision: principal.Revision ?? principal.revision ?? 0,
      }))
    }))
    if (!isCurrent()) return
    authorizationGrants.value = batches.flat()
  } catch (e) {
    if (isCurrent()) {
      authorizationGrants.value = []
      authorizationDiagnosticsError.value = errorText(e)
    }
  } finally {
    if (isCurrent()) authorizationDiagnosticsBusy.value = false
  }
  if (!isCurrent()) return
  localPermissionDiagnosticsBusy.value = true
  try {
    const grants = await callApp('ListTechnicalIdentityLocalPermissionGrantsForOwnerScope', owner.teamId ?? '') as Array<Record<string, any>>
    if (!isCurrent()) return
    localPermissionGrants.value = grants.map(grant => ({
      ...grant,
      principalID: grant.principalID ?? grant.principalId ?? '',
      principalState: grant.principalState ?? 'unknown',
      currentPrincipalRevision: grant.currentPrincipalRevision,
    }))
  } catch (e) {
    if (isCurrent()) {
      localPermissionGrants.value = []
      localPermissionDiagnosticsError.value = errorText(e)
    }
  } finally {
    if (isCurrent()) localPermissionDiagnosticsBusy.value = false
  }
}
async function loadConfiguration() {
  const generation = ownerScopeGeneration.value
  const request = ++configurationRequestGeneration.value
  const owner = selectedOwner.value
  const key = owner ? ownerKey(owner) : ''
  const isCurrent = () => generation === ownerScopeGeneration.value && request === configurationRequestGeneration.value && key === selectedOwnerKey.value
  if (!owner) { configuration.value = null; return }
  loading.value = true; error.value = ''
  try {
    const result = await callApp('GetAutonomyConfiguration', ownerPayload(owner), false) as unknown as Configuration
    if (isCurrent()) configuration.value = result
  } catch (e) {
    if (isCurrent()) { error.value = errorText(e); configuration.value = null }
  } finally { if (isCurrent()) loading.value = false }
}

async function loadAutonomousStatus() {
  workerBusy.value = true
  try {
    const status = await callApp('GetDesktopAutonomousStatus') as {
      processorConfigured: boolean
      processorActive: boolean
      processorReason: string
      workerRunning: boolean
      workerReason: string
      restartRequired: boolean
      triggerSources: number
      enabledSources: number
      pendingReceipts: number
    }
    autonomousStatus.value = {
      processorActive: status.processorActive,
      workerRunning: status.workerRunning,
      triggerSources: status.triggerSources,
      enabledSources: status.enabledSources,
      pendingReceipts: status.pendingReceipts,
      workerReason: status.workerReason,
    }
  } catch (e) {
    autonomousStatus.value = null
    error.value = errorText(e)
  } finally {
    workerBusy.value = false
  }
}

async function startWorker() {
  try {
    await callApp('StartDesktopTriggerWorker')
    await loadAutonomousStatus()
    notice.value = 'Trigger worker started'
  } catch (e) {
    error.value = errorText(e)
  }
}

async function stopWorker() {
  try {
    await callApp('StopDesktopTriggerWorker')
    await loadAutonomousStatus()
    notice.value = 'Trigger worker stopped'
  } catch (e) {
    error.value = errorText(e)
  }
}

async function loadSourceScaleGrants() {
  sourceScaleGrantBusy.value = true
  sourceScaleGrants.value = []
  try {
    const grants = await callApp('ListDesktopSourceScaleGrants', sourceScaleGrantForm.principalID) as Array<Record<string, any>>
    sourceScaleGrants.value = grants
  } catch (e) {
    error.value = errorText(e)
  } finally {
    sourceScaleGrantBusy.value = false
  }
}

async function createSourceScaleGrant() {
  if (!sourceScaleGrantForm.principalID || !sourceScaleGrantForm.clusterID || !sourceScaleGrantForm.expiresAt) {
    error.value = t('autonomous.identities.requiredFields')
    return
  }
  sourceScaleGrantBusy.value = true
  error.value = ''
  try {
    await callApp('CreateDesktopSourceScaleGrant',
      sourceScaleGrantForm.principalID,
      sourceScaleGrantForm.clusterID,
      sourceScaleGrantForm.expiresAt,
      sourceScaleGrantForm.mutationID || `mut-${Date.now()}`,
    )
    notice.value = t('autonomous.identities.grantCreated')
    sourceScaleGrantForm.principalID = ''
    sourceScaleGrantForm.clusterID = ''
    sourceScaleGrantForm.expiresAt = ''
    sourceScaleGrantForm.mutationID = ''
    await loadSourceScaleGrants()
  } catch (e) {
    error.value = errorText(e)
  } finally {
    sourceScaleGrantBusy.value = false
  }
}
async function refresh() {
  const generation = ownerScopeGeneration.value
  loading.value = true; error.value = ''
  try {
    await loadOwners()
    if (generation !== ownerScopeGeneration.value) return
    await Promise.all([
      loadConfiguration(),
      loadAutonomousStatus(),
      loadAuthorizationDiagnostics(),
      loadRuns(),
      loadTargetGroups(),
      loadTriggerSources(),
      ...(tab.value === 'audit' ? [loadCriticalAudit()] : []),
    ])
  } catch (e) {
    if (generation === ownerScopeGeneration.value) error.value = errorText(e)
  } finally {
    if (generation === ownerScopeGeneration.value) loading.value = false
  }
}
function selectTab(next: (typeof tabs)[number]['id']) {
  tab.value = next
  if (next === 'triggers') void loadTriggerSources()
  if (next === 'runs') void loadRuns()
  if (next === 'plans') void loadPlanCatalog()
  if (next === 'audit') void loadCriticalAudit()
}
function beginSourceCreate() {
  Object.assign(sourceForm, { id: '', sourceType: '', principalID: '', keyId: '', publicKeyBase64: '', allowedEvents: '[]', mappings: '{}', targetBindings: '{}', maxEventAgeSeconds: 3600, rateLimitPerMinute: 60, state: 'disabled', expectedRevision: 0 })
  sourceEditing.value = true
}
function beginSourceEdit(source: Record<string, any>) {
  Object.assign(sourceForm, { id: source.id, sourceType: source.sourceType, principalID: source.principal.ID, keyId: source.keyId,
    publicKeyBase64: '', allowedEvents: JSON.stringify(source.allowedEvents, null, 2),
    mappings: JSON.stringify(source.mappings, null, 2), targetBindings: JSON.stringify(source.targetBindings, null, 2),
    maxEventAgeSeconds: source.maxEventAgeSeconds, rateLimitPerMinute: source.rateLimitPerMinute,
    state: source.state, expectedRevision: source.revision })
  sourceEditing.value = true
}
async function loadTriggerReceipts(source: Record<string, any>) {
  const generation = ownerScopeGeneration.value
  const key = selectedOwnerKey.value
  const request = ++triggerReceiptRequestGeneration.value
  const sourceID = String(source.id ?? '')
  const isCurrent = () => generation === ownerScopeGeneration.value && key === selectedOwnerKey.value &&
    request === triggerReceiptRequestGeneration.value && String(selectedTriggerSource.value?.id ?? '') === sourceID
  selectedTriggerSource.value = source
  receiptsBusy.value = true; triggerReceipts.value = []
  try {
    const page = await callApp('ListDesktopTriggerReceipts', sourceID, 50) as { items: Array<Record<string, any>>; truncated: boolean }
    if (isCurrent()) triggerReceipts.value = page.items ?? []
  } catch (e) { if (isCurrent()) error.value = errorText(e) }
  finally { if (isCurrent()) receiptsBusy.value = false }
}
async function openReceiptPlan(receipt: Record<string, any>) {
  if (!receipt.planId) return
  planID.value = receipt.planId
  tab.value = 'plans'
  await loadPlan()
}
async function loadTriggerSources() {
  const generation = ownerScopeGeneration.value
  const key = selectedOwnerKey.value
  const request = ++triggerSourceRequestGeneration.value
  const organizationID = organizationOwner.value?.orgId ?? ''
  const isCurrent = () => generation === ownerScopeGeneration.value &&
    key === selectedOwnerKey.value && request === triggerSourceRequestGeneration.value && organizationID === (organizationOwner.value?.orgId ?? '')
  if (!organizationID) {
    triggerSources.value = []
    selectedTriggerSource.value = null
    triggerReceipts.value = []
    sourceBusy.value = false
    return
  }
  sourceBusy.value = true
  try {
    const sources = await callApp('ListTriggerSources', null) as Array<Record<string, any>>
    if (isCurrent()) triggerSources.value = sources
  } catch (e) {
    if (isCurrent()) { error.value = errorText(e); triggerSources.value = [] }
  } finally {
    if (isCurrent()) sourceBusy.value = false
  }
}
function decodePublicKey(value: string): number[] {
  const binary = atob(value.trim())
  return Array.from(binary, ch => ch.charCodeAt(0))
}
async function saveTriggerSource() {
  const generation = ownerScopeGeneration.value
  const key = selectedOwnerKey.value
  const organizationID = organizationOwner.value?.orgId ?? ''
  const isCurrent = () => generation === ownerScopeGeneration.value &&
    key === selectedOwnerKey.value && organizationID === (organizationOwner.value?.orgId ?? '')
  if (!organizationID) { triggerSources.value = []; return }
  sourceBusy.value = true; error.value = ''; notice.value = ''
  try {
    const input = {
      ID: sourceForm.id, SourceType: sourceForm.sourceType,
      Principal: { Kind: 'service', ID: sourceForm.principalID, OrgID: organizationID, TeamID: '' },
      KeyID: sourceForm.keyId, ...(sourceForm.publicKeyBase64.trim() ? { PublicKey: decodePublicKey(sourceForm.publicKeyBase64) } : {}),
      AllowedEvents: JSON.parse(sourceForm.allowedEvents), Mappings: JSON.parse(sourceForm.mappings),
      TargetBindings: JSON.parse(sourceForm.targetBindings), MaxEventAgeSeconds: sourceForm.maxEventAgeSeconds,
      RateLimitPerMinute: sourceForm.rateLimitPerMinute, State: sourceForm.state,
    }
    await callApp('SetTriggerSource', null, input as unknown as AppMethodArgs<'SetTriggerSource'>[1], sourceForm.expectedRevision)
    if (!isCurrent()) return
    sourceEditing.value = false; notice.value = t('autonomous.triggers.saved'); await loadTriggerSources()
  } catch (e) { if (isCurrent()) error.value = errorText(e) }
  finally { if (isCurrent()) sourceBusy.value = false }
}
async function revokeSource(source: Record<string, any>) {
  if (!window.confirm(t('autonomous.triggers.confirmRevoke'))) return
  const generation = ownerScopeGeneration.value
  const key = selectedOwnerKey.value
  const organizationID = organizationOwner.value?.orgId ?? ''
  const isCurrent = () => generation === ownerScopeGeneration.value &&
    key === selectedOwnerKey.value && organizationID === (organizationOwner.value?.orgId ?? '')
  sourceBusy.value = true; error.value = ''
  try {
    await callApp('RevokeDesktopTriggerSource', source.id, source.revision)
    if (!isCurrent()) return
    notice.value = t('autonomous.triggers.revoked'); await loadTriggerSources()
  } catch (e) { if (isCurrent()) error.value = errorText(e) }
  finally { if (isCurrent()) sourceBusy.value = false }
}
function criticalAuditResultLabel(result: string) {
  switch (result) {
    case 'pending': return t('autonomous.audit.results.pending')
    case 'succeeded': return t('autonomous.audit.results.succeeded')
    case 'failed': return t('autonomous.audit.results.failed')
    case 'unknown': return t('autonomous.audit.results.unknown')
    default: return t('autonomous.unknown')
  }
}

async function loadCriticalAudit(cursor = '', append = false) {
  const generation = ownerScopeGeneration.value
  const request = ++criticalAuditRequestGeneration.value
  const owner = selectedOwner.value
  const key = owner ? ownerKey(owner) : ''
  const isCurrent = () => generation === ownerScopeGeneration.value && key === selectedOwnerKey.value &&
    request === criticalAuditRequestGeneration.value
  if (!owner) { criticalAuditPage.value = null; return }
  criticalAuditBusy.value = true
  try {
    const query = { Text: criticalAuditFilter.value, ResourceID: criticalAuditResourceFilter.value, Result: criticalAuditResultFilter.value, ResourceType: criticalAuditResourceTypeFilter.value, ActorKind: criticalAuditActorKindFilter.value }
    const page = await callApp('ListDesktopCriticalAuditPage', ownerPayload(owner), query, cursor, 100) as { items: Array<Record<string, any>>; nextCursor: string; hasMore: boolean }
    if (isCurrent()) criticalAuditPage.value = append && criticalAuditPage.value ? { ...page, items: [...criticalAuditPage.value.items, ...page.items] } : page
  } catch (e) { if (isCurrent()) { error.value = errorText(e); if (!append) criticalAuditPage.value = null } }
  finally { if (isCurrent()) criticalAuditBusy.value = false }
}
async function loadMoreCriticalAudit() {
  const cursor = criticalAuditPage.value?.nextCursor
  if (cursor) await loadCriticalAudit(cursor, true)
}

async function loadRuns(cursor: { createdAt?: string; id?: string } = {}) {
  const generation = ownerScopeGeneration.value
  const owner = selectedOwner.value
  const key = owner ? ownerKey(owner) : ''
  const request = ++runListRequestGeneration.value
  const isCurrent = () => generation === ownerScopeGeneration.value &&
    key === selectedOwnerKey.value && request === runListRequestGeneration.value
  if (!owner) { runPage.value = null; return }
  runBusy.value = true
  try {
    const page = await callApp('ListDesktopAutonomousRuns', ownerPayload(owner), { planId: '', states: [] }, cursor, 50) as { items: Array<Record<string, any>>; nextCursor: { createdAt?: string; id?: string } }
    if (isCurrent()) runPage.value = cursor.id && runPage.value
      ? { items: [...runPage.value.items, ...page.items], nextCursor: page.nextCursor }
      : page
  } catch (e) { if (isCurrent()) error.value = errorText(e) }
  finally { if (isCurrent()) runBusy.value = false }
}
async function loadMoreRuns() {
  const cursor = runPage.value?.nextCursor
  if (cursor?.id) await loadRuns(cursor)
}
async function loadRunSteps(item: Record<string, any>) {
  const owner = selectedOwner.value
  const generation = ownerScopeGeneration.value
  const key = owner ? ownerKey(owner) : ''
  const runID = String(item.runId ?? '')
  const request = ++runDetailGeneration.value
  const isCurrent = () => generation === ownerScopeGeneration.value && key === selectedOwnerKey.value &&
    request === runDetailGeneration.value && String(selectedRun.value?.runId ?? '') === runID
  if (!owner) return
  runBusy.value = true; selectedRun.value = item; selectedSteps.value = []; attemptDetail.value = null
  try {
    const page = await callApp('ListDesktopAutonomousRunSteps', ownerPayload(owner), item.runId, {}, 100) as { items: Array<Record<string, any>> }
    if (isCurrent()) selectedSteps.value = page.items
  } catch (e) { if (isCurrent()) { error.value = errorText(e); selectedSteps.value = [] } }
  finally { if (isCurrent()) runBusy.value = false }
}
async function loadAttempt(step: Record<string, any>) {
  const owner = selectedOwner.value
  const generation = ownerScopeGeneration.value
  const key = owner ? ownerKey(owner) : ''
  const runRequest = runDetailGeneration.value
  const request = ++attemptDetailGeneration.value
  const stepID = String(step.stepId ?? '')
  const attemptID = String(step.lastAttemptId ?? '')
  const isCurrent = () => generation === ownerScopeGeneration.value && key === selectedOwnerKey.value &&
    runRequest === runDetailGeneration.value && request === attemptDetailGeneration.value &&
    selectedSteps.value.some(item => String(item.stepId ?? '') === stepID && String(item.lastAttemptId ?? '') === attemptID)
  if (!owner || !attemptID) return
  attemptDetail.value = null
  runBusy.value = true
  try {
    const result = await callApp('GetDesktopAutonomousRunAttempt', ownerPayload(owner), step.stepId, step.lastAttemptId)
    if (isCurrent()) attemptDetail.value = result
  } catch (e) { if (isCurrent()) error.value = errorText(e) }
  finally { if (isCurrent()) runBusy.value = false }
}

async function loadTargetGroups() {
  const generation = ownerScopeGeneration.value
  const key = selectedOwnerKey.value
  const request = ++targetGroupListGeneration.value
  const isCurrent = () => generation === ownerScopeGeneration.value &&
    key === selectedOwnerKey.value && request === targetGroupListGeneration.value
  targetBusy.value = true
  try {
    const page = await callApp('ListAutonomousTargetGroups', 100, '', false) as { Groups: Array<Record<string, any>> }
    if (isCurrent()) targetGroups.value = page.Groups ?? []
  } catch (e) { if (isCurrent()) error.value = errorText(e) }
  finally { if (isCurrent()) targetBusy.value = false }
}
function beginTargetGroupCreate() {
  targetGroupEditing.value = null
  Object.assign(targetGroupForm, { name: '', selectorJSON: '{\n  "Members": [],\n  "Queries": []\n}' })
}
function beginTargetGroupEdit(group: Record<string, any>) {
  targetGroupEditing.value = { id: String(group.ID), revision: Number(group.Revision), sharing: group.Sharing ?? { SharedWith: [] } }
  Object.assign(targetGroupForm, { name: String(group.Name ?? ''), selectorJSON: JSON.stringify(group.Selector ?? { Members: [], Queries: [] }, null, 2) })
}
async function saveTargetGroup() {
  const owner = selectedOwner.value
  if (!owner) return
  const isCurrent = ownerScopeIsCurrent()
  targetBusy.value = true; error.value = ''; notice.value = ''
  try {
    const selector = JSON.parse(targetGroupForm.selectorJSON) as { Members?: unknown[]; Queries?: unknown[] }
    if (!selector || typeof selector !== 'object' ||
      (!Array.isArray(selector.Members) && !Array.isArray(selector.Queries)) ||
      (!(selector.Members?.length) && !(selector.Queries?.length))) {
      throw new Error(t('autonomous.targets.selectorInvalid'))
    }
    const content = {
      Name: targetGroupForm.name.trim(),
      Selector: selector,
      Sharing: targetGroupEditing.value?.sharing ?? { SharedWith: [] },
    }
    if (targetGroupEditing.value) {
      await callApp('UpdateAutonomousTargetGroup', targetGroupEditing.value.id, targetGroupEditing.value.revision,
        content as unknown as AppMethodArgs<'UpdateAutonomousTargetGroup'>[2])
    } else {
      await callApp('CreateAutonomousTargetGroup', targetOwnerPayload(owner),
        content as unknown as AppMethodArgs<'CreateAutonomousTargetGroup'>[1])
    }
    if (!isCurrent()) return
    targetGroupEditing.value = null
    Object.assign(targetGroupForm, { name: '', selectorJSON: '{\n  "Members": [],\n  "Queries": []\n}' })
    notice.value = t('autonomous.targets.groupSaved')
    await loadTargetGroups()
  } catch (e) { if (isCurrent()) error.value = errorText(e) }
  finally { if (isCurrent()) targetBusy.value = false }
}
async function deactivateTargetGroup(group: Record<string, any>) {
  if (!window.confirm(t('autonomous.targets.confirmDeactivateGroup'))) return
  const isCurrent = ownerScopeIsCurrent()
  targetBusy.value = true; error.value = ''; notice.value = ''
  try {
    await callApp('DeactivateAutonomousTargetGroup', group.ID, group.Revision)
    if (!isCurrent()) return
    if (targetGroupEditing.value?.id === group.ID) targetGroupEditing.value = null
    notice.value = t('autonomous.targets.groupDeactivated')
    await loadTargetGroups()
  } catch (e) { if (isCurrent()) error.value = errorText(e) }
  finally { if (isCurrent()) targetBusy.value = false }
}
async function previewTargetGroup(group: Record<string, any>) {
  const generation = ownerScopeGeneration.value
  const key = selectedOwnerKey.value
  const request = ++targetRequestGeneration.value
  const isCurrent = () => generation === ownerScopeGeneration.value && key === selectedOwnerKey.value &&
    request === targetRequestGeneration.value
  targetBusy.value = true; error.value = ''; targetReport.value = null
  try {
    const report = await callApp('PreviewAutonomousTargetGroup', group.ID, group.Revision)
    if (isCurrent()) targetReport.value = report
  } catch (e) { if (isCurrent()) error.value = errorText(e) }
  finally { if (isCurrent()) targetBusy.value = false }
}
async function createTargetSnapshot(group: Record<string, any>) {
  const generation = ownerScopeGeneration.value
  const key = selectedOwnerKey.value
  const request = ++targetRequestGeneration.value
  const isCurrent = () => generation === ownerScopeGeneration.value && key === selectedOwnerKey.value &&
    request === targetRequestGeneration.value
  targetBusy.value = true; error.value = ''; targetSnapshot.value = null
  try {
    const snapshot = await callApp('CreateAutonomousTargetSnapshot', group.ID, group.Revision) as Record<string, any>
    if (!isCurrent()) return
    targetSnapshot.value = snapshot
    snapshotLookupID.value = String(snapshot.ID ?? '')
    planSnapshotID.value = snapshotLookupID.value
  } catch (e) { if (isCurrent()) error.value = errorText(e) }
  finally { if (isCurrent()) targetBusy.value = false }
}
async function loadTargetSnapshot() {
  const generation = ownerScopeGeneration.value
  const key = selectedOwnerKey.value
  const snapshotID = snapshotLookupID.value
  const request = ++targetRequestGeneration.value
  const isCurrent = () => generation === ownerScopeGeneration.value && key === selectedOwnerKey.value &&
    snapshotID === snapshotLookupID.value && request === targetRequestGeneration.value
  targetBusy.value = true; error.value = ''
  try {
    const snapshot = await callApp('GetAutonomousTargetSnapshot', snapshotID) as Record<string, any>
    if (!isCurrent()) return
    targetSnapshot.value = snapshot
    planSnapshotID.value = String(snapshot.ID ?? snapshotLookupID.value)
  } catch (e) { if (isCurrent()) { targetSnapshot.value = null; error.value = errorText(e) } }
  finally { if (isCurrent()) targetBusy.value = false }
}
function operationKey(operation: CatalogOperation) { return operation.id + '@' + operation.version }
function actionKey(action: CatalogAction) { return action.id + '@' + action.version }
function executionClassText(value: string) {
  switch (value) {
    case 'read-only': return t('autonomous.plans.executionClass.read-only')
    case 'planning-only': return t('autonomous.plans.executionClass.planning-only')
    case 'mutating': return t('autonomous.plans.executionClass.mutating')
    default: return value
  }
}
const selectedOperation = computed(() => planCatalog.value?.operations.find(x => operationKey(x) === selectedOperationKey.value) ?? null)
const editorActions = computed(() => {
  const operation = selectedOperation.value
  if (!operation || !planCatalog.value) return []
  return operation.actions.map(ref => planCatalog.value!.actions.find(action => action.id === ref.id && action.version === ref.version)).filter((action): action is CatalogAction => !!action)
})
function resetActionInputs() {
  for (const key of Object.keys(actionInputJSON)) delete actionInputJSON[key]
  for (const action of editorActions.value) actionInputJSON[actionKey(action)] = JSON.stringify(schemaInputTemplate(action.inputSchema), null, 2)
}
function actionInputValue(action: CatalogAction): unknown {
  try { return JSON.parse(actionInputJSON[actionKey(action)] ?? '{}') }
  catch { return schemaInputTemplate(action.inputSchema) }
}
function setActionInput(action: CatalogAction, value: unknown) {
  actionInputJSON[actionKey(action)] = JSON.stringify(value)
}
async function loadPlanCatalog() {
  if (planCatalogBusy.value || planCatalog.value) return
  planCatalogBusy.value = true
  try {
    planCatalog.value = await callApp('GetPlanCatalog') as unknown as PlanCatalogView
    if (!selectedOperationKey.value && planCatalog.value.operations.length) {
      selectedOperationKey.value = operationKey(planCatalog.value.operations[0])
      resetActionInputs()
    }
  } catch (e) { error.value = errorText(e) }
  finally { planCatalogBusy.value = false }
}
function planDraftPayload() {
  const operation = selectedOperation.value
  if (!operation || editorActions.value.length !== operation.actions.length) throw new Error(t('autonomous.plans.noOperations'))
  return buildPlanDraftPayload({
    snapshotID: planSnapshotID.value, principalID: planPrincipalID.value, operation,
    actions: editorActions.value.map(action => ({ action: { id: action.id, version: action.version }, inputJSON: actionInputJSON[actionKey(action)] ?? '{}' })),
  })
}
const draftNeedsUpdate = computed(() => {
  if (!pendingDraft.value) return false
  try { return JSON.stringify(planDraftPayload()) !== JSON.stringify(pendingDraft.value.InputPayload) }
  catch { return true }
})

function readDecisionField(value: Record<string, any>, upper: string, lower: string) {
  return value?.[upper] ?? value?.[lower]
}
const policyDecisionSnapshot = computed(() => {
  const draftPayload = pendingDraft.value?.Payload ?? (pendingDraft.value as any)?.payload
  const committedPayload = planData.value?.payload ?? (planData.value as any)?.Payload
  const payload = draftPayload ?? committedPayload
  const raw = payload && typeof payload === 'object'
    ? ((payload as Record<string, any>).Policy ?? (payload as Record<string, any>).policy) : null
  if (!raw || typeof raw !== 'object') return null
  const actionValues = readDecisionField(raw, 'ActionDecisions', 'action_decisions') ?? []
  const actions = Array.isArray(actionValues) ? actionValues.map((item: Record<string, any>) => {
    const action = readDecisionField(item, 'Action', 'action') ?? {}
    return {
      id: readDecisionField(action, 'ID', 'id') ?? '',
      version: readDecisionField(action, 'Version', 'version') ?? 0,
      mode: readDecisionField(item, 'Decision', 'decision') ?? '',
      allowed: Boolean(readDecisionField(item, 'Allowed', 'allowed')),
      mutatingAllowed: Boolean(readDecisionField(item, 'MutatingAllowed', 'mutating_allowed')),
      reasonCodes: readDecisionField(item, 'ReasonCodes', 'reason_codes') ?? [],
      unknownInputs: readDecisionField(item, 'UnknownInputs', 'unknown_inputs') ?? [],
    }
  }) : []
  return {
    sourceLabel: draftPayload ? t('autonomous.overview.sources.draft') : t('autonomous.overview.sources.committed'),
    id: pendingDraft.value?.ID ?? planData.value?.id ?? '',
    stale: Boolean(draftPayload && draftNeedsUpdate.value),
    raw,
    actions,
    decision: {
      mode: readDecisionField(raw, 'Decision', 'decision') ?? '',
      risk: readDecisionField(raw, 'Risk', 'risk'),
      allowed: Boolean(readDecisionField(raw, 'Allowed', 'allowed')),
      mutatingAllowed: Boolean(readDecisionField(raw, 'MutatingAllowed', 'mutating_allowed')),
      noApplicablePolicy: Boolean(readDecisionField(raw, 'NoApplicablePolicy', 'no_applicable_policy')),
    },
  }
})
async function savePlanDraft() {
  if (!canOperate.value) return
  const isCurrent = ownerScopeIsCurrent()
  planBusy.value = true; error.value = ''; notice.value = ''
  try {
    const payload = planDraftPayload()
    const draft = (pendingDraft.value
      ? await callApp('UpdatePlanDraft', pendingDraft.value.ID, pendingDraft.value.Revision, payload as unknown as AppMethodArgs<'UpdatePlanDraft'>[2])
      : await callApp('CreatePlanDraft', payload as unknown as AppMethodArgs<'CreatePlanDraft'>[0])) as Record<string, any>
    if (!isCurrent()) return
    const revision = Number(draft.Revision ?? draft.revision)
    pendingDraft.value = { ID: String(draft.ID ?? draft.id), Revision: revision, Payload: (draft.Payload ?? draft.payload ?? payload) as Record<string, unknown>, InputPayload: payload as Record<string, unknown> }
    notice.value = t(revision > 1 ? 'autonomous.plans.draftUpdated' : 'autonomous.plans.draftCreated')
  } catch (e) {
    if (e instanceof PlanEditorError) {
      switch (e.code) {
        case 'required-fields': error.value = t('autonomous.plans.requiredFields'); break
        case 'invalid-json':
        case 'not-object': error.value = t('autonomous.plans.inputInvalid', { id: e.actionID }); break
        case 'invalid-principal': error.value = t('autonomous.plans.principalInvalid'); break
        default: error.value = t('autonomous.plans.catalogMismatch')
      }
    } else if (isCurrent()) error.value = errorText(e)
  } finally { if (isCurrent()) planBusy.value = false }
}
async function commitPlanDraft() {
  const draft = pendingDraft.value
  if (!draft || !canOperate.value || !window.confirm(t('autonomous.plans.confirmCommitDraft'))) return
  const isCurrent = ownerScopeIsCurrent()
  planBusy.value = true; error.value = ''; notice.value = ''
  try {
    const committed = await callApp('CommitPlanDraft', draft.ID, draft.Revision, idempotencyKey('plan.commit', draft.ID)) as Record<string, any>
    if (!isCurrent()) return
    const committedID = String(committed.ID ?? committed.id ?? '')
    if (!committedID) throw new Error(t('autonomous.plans.commitIDUnavailable'))
    pendingDraft.value = null; planID.value = committedID; await loadPlan()
  } catch (e) { if (isCurrent()) { error.value = errorText(e); notice.value = t('autonomous.plans.resolveBeforeRetry') } }
  finally { if (isCurrent()) planBusy.value = false }
}
function beginCreate() {
  form.scopeKind = 'organization'; form.clusterId = ''; form.modeCeiling = 'observe'; form.maxRisk = 0
  form.requireVerification = true; form.requireRecovery = true; form.requireAudit = true; form.advancedJSON = '{}'
  editing.value = {}
}
function beginEdit(policy: PolicyRow) {
  const scope = policy.Scope as Record<string, any>, constraints = policy.Constraints as Record<string, any>
  form.scopeKind = String(scope.Kind ?? 'organization'); form.clusterId = String(scope.ClusterID ?? '')
  form.modeCeiling = String(constraints.ModeCeiling ?? 'observe'); form.maxRisk = Number(constraints.MaxRisk ?? 0)
  form.requireVerification = Boolean(constraints.RequireVerification); form.requireRecovery = Boolean(constraints.RequireRecovery)
  form.requireAudit = Boolean(constraints.RequireAudit); form.advancedJSON = JSON.stringify(constraints, null, 2)
  editing.value = { id: policy.ID, revision: policy.Revision, constraints: { ...constraints } }
}
function parseAdvancedConstraints(raw: string): Record<string, any> {
  let parsed: unknown
  try { parsed = JSON.parse(raw) } catch { throw new Error(t('autonomous.invalidConstraintsJSON')) }
  if (!parsed || typeof parsed !== 'object' || Array.isArray(parsed)) throw new Error(t('autonomous.invalidConstraintsJSON'))
  return parsed as Record<string, any>
}
function policyInput() {
  const owner = selectedOwner.value!
  const constraints = parseAdvancedConstraints(form.advancedJSON)
  Object.assign(constraints, {
    ModeCeiling: form.modeCeiling, MaxRisk: form.maxRisk,
    RequireVerification: form.requireVerification, RequireRecovery: form.requireRecovery, RequireAudit: form.requireAudit,
  })
  return {
    Scope: { Kind: form.scopeKind, OrganizationID: owner.orgId, TeamID: owner.teamId ?? '', ClusterID: form.scopeKind === 'cluster' ? form.clusterId : '' },
    Constraints: constraints,
  }
}
async function savePolicy() {
  const owner = selectedOwner.value
  if (!owner || !editing.value) return
  const isCurrent = ownerScopeIsCurrent()
  busy.value = true; error.value = ''; notice.value = ''
  try {
    if (editing.value.id) await callApp('UpdateAutonomyPolicy', ownerPayload(owner), editing.value.id, editing.value.revision!, policyInput() as unknown as AppMethodArgs<'UpdateAutonomyPolicy'>[3])
    else await callApp('CreateAutonomyPolicy', ownerPayload(owner), policyInput() as unknown as AppMethodArgs<'CreateAutonomyPolicy'>[1])
    if (!isCurrent()) return
    editing.value = null; notice.value = t('autonomous.saved'); await loadConfiguration()
  } catch (e) { if (isCurrent()) error.value = errorText(e) }
  finally { if (isCurrent()) busy.value = false }
}
async function deactivate(policy: PolicyRow) {
  if (!window.confirm(t('autonomous.policies.confirmDeactivate'))) return
  const owner = selectedOwner.value
  if (!owner) return
  const isCurrent = ownerScopeIsCurrent()
  busy.value = true; error.value = ''
  try {
    await callApp('DeactivateAutonomyPolicy', ownerPayload(owner), policy.ID, policy.Revision)
    if (!isCurrent()) return
    notice.value = t('autonomous.policies.deactivated'); await loadConfiguration()
  } catch (e) { if (isCurrent()) error.value = errorText(e) }
  finally { if (isCurrent()) busy.value = false }
}
function profileInput() {
  const constraints = parseAdvancedConstraints(profileForm.advancedJSON)
  Object.assign(constraints, {
    ModeCeiling: profileForm.modeCeiling, MaxRisk: profileForm.maxRisk,
    RequireVerification: profileForm.requireVerification, RequireRecovery: profileForm.requireRecovery, RequireAudit: profileForm.requireAudit,
  })
  return { Constraints: constraints }
}
function beginProfileCreate() {
  Object.assign(profileForm, { modeCeiling: 'observe', maxRisk: 0, requireVerification: true, requireRecovery: true, requireAudit: true, advancedJSON: '{}' })
  profileEditing.value = {}
}
function beginProfileEdit(profile: Record<string, any>) {
  Object.assign(profileForm, { modeCeiling: profile.Constraints.ModeCeiling, maxRisk: profile.Constraints.MaxRisk,
    requireVerification: profile.Constraints.RequireVerification, requireRecovery: profile.Constraints.RequireRecovery, requireAudit: profile.Constraints.RequireAudit,
    advancedJSON: JSON.stringify(profile.Constraints, null, 2) })
  profileEditing.value = { id: profile.ID, revision: profile.Revision, constraints: { ...profile.Constraints } }
}
async function saveProfile() {
  const owner = selectedOwner.value
  if (!owner || !profileEditing.value) return
  const isCurrent = ownerScopeIsCurrent()
  busy.value = true; error.value = ''
  try {
    if (profileEditing.value.id) await callApp('UpdateAutonomyProfile', ownerPayload(owner), profileEditing.value.id, profileEditing.value.revision!, profileInput() as unknown as AppMethodArgs<'UpdateAutonomyProfile'>[3])
    else await callApp('CreateAutonomyProfile', ownerPayload(owner), profileInput() as unknown as AppMethodArgs<'CreateAutonomyProfile'>[1])
    if (!isCurrent()) return
    profileEditing.value = null; notice.value = t('autonomous.saved'); await loadConfiguration()
  } catch (e) { if (isCurrent()) error.value = errorText(e) }
  finally { if (isCurrent()) busy.value = false }
}
async function deactivateProfile(profile: Record<string, any>) {
  if (!window.confirm(t('autonomous.profiles.confirmDeactivate'))) return
  const owner = selectedOwner.value
  if (!owner) return
  const isCurrent = ownerScopeIsCurrent()
  busy.value = true; error.value = ''
  try {
    await callApp('DeactivateAutonomyProfile', ownerPayload(owner), profile.ID, profile.Revision)
    if (!isCurrent()) return
    notice.value = t('autonomous.profiles.deactivated'); await loadConfiguration()
  } catch (e) { if (isCurrent()) error.value = errorText(e) }
  finally { if (isCurrent()) busy.value = false }
}
function bindingInput() {
  const owner = selectedOwner.value!
  const scope: Record<string, unknown> = { Kind: bindingForm.scopeKind, OrganizationID: owner.orgId, TeamID: owner.teamId ?? '' }
  if (['cluster','namespace'].includes(bindingForm.scopeKind)) scope.ClusterID = bindingForm.clusterID
  if (bindingForm.scopeKind === 'namespace') scope.Namespace = bindingForm.namespace
  if (bindingForm.scopeKind === 'target_group') scope.TargetGroupID = bindingForm.targetGroupID
  return { ProfileID: bindingForm.profileID, Scope: scope }
}
function beginBindingCreate() {
  const profile = configuration.value?.profiles.find(p => p.Lifecycle === 'active')
  Object.assign(bindingForm, { profileID: profile?.ID ?? '', scopeKind: 'organization', clusterID: '', namespace: '', targetGroupID: '' })
  bindingEditing.value = {}
}
function beginBindingEdit(binding: Record<string, any>) {
  const scope = binding.Scope
  Object.assign(bindingForm, { profileID: binding.ProfileID, scopeKind: scope.Kind, clusterID: scope.ClusterID ?? '',
    namespace: scope.Namespace ?? '', targetGroupID: scope.TargetGroupID ?? '' })
  bindingEditing.value = { id: binding.ID, revision: binding.Revision }
}
async function saveBinding() {
  const owner = selectedOwner.value
  if (!owner || !bindingEditing.value) return
  const isCurrent = ownerScopeIsCurrent()
  busy.value = true; error.value = ''
  try {
    if (bindingEditing.value.id) await callApp('UpdateAutonomyBinding', ownerPayload(owner), bindingEditing.value.id, bindingEditing.value.revision!, bindingInput() as unknown as AppMethodArgs<'UpdateAutonomyBinding'>[3])
    else await callApp('CreateAutonomyBinding', ownerPayload(owner), bindingInput() as unknown as AppMethodArgs<'CreateAutonomyBinding'>[1])
    if (!isCurrent()) return
    bindingEditing.value = null; notice.value = t('autonomous.saved'); await loadConfiguration()
  } catch (e) { if (isCurrent()) error.value = errorText(e) }
  finally { if (isCurrent()) busy.value = false }
}
async function deactivateBinding(binding: Record<string, any>) {
  if (!window.confirm(t('autonomous.bindings.confirmDeactivate'))) return
  const owner = selectedOwner.value
  if (!owner) return
  const isCurrent = ownerScopeIsCurrent()
  busy.value = true; error.value = ''
  try {
    await callApp('DeactivateAutonomyBinding', ownerPayload(owner), binding.ID, binding.Revision)
    if (!isCurrent()) return
    notice.value = t('autonomous.bindings.deactivated'); await loadConfiguration()
  } catch (e) { if (isCurrent()) error.value = errorText(e) }
  finally { if (isCurrent()) busy.value = false }
}
async function loadPlan() {
  const id = planID.value
  const generation = ownerScopeGeneration.value
  const key = selectedOwnerKey.value
  const request = ++planDetailGeneration.value
  const isCurrent = () => generation === ownerScopeGeneration.value &&
    key === selectedOwnerKey.value && id === planID.value && request === planDetailGeneration.value
  if (!id) return
  planBusy.value = true; error.value = ''; runReceipt.value = null
  try {
    const plan = await callApp('GetPlan', id) as unknown as PlanView
    if (!isCurrent()) return
    planData.value = plan
    const approval = await callApp('GetPlanApprovalState', id) as Record<string, any>
    if (isCurrent()) approvalState.value = approval
  } catch (e) { if (isCurrent()) { planData.value = null; approvalState.value = null; error.value = errorText(e) } }
  finally { if (isCurrent()) planBusy.value = false }
}
async function recordApproval(decision: 'approve' | 'reject') {
  const plan = planData.value
  if (!plan || !window.confirm(t(decision === 'approve' ? 'autonomous.plans.confirmApprove' : 'autonomous.plans.confirmReject'))) return
  const isCurrent = ownerScopeIsCurrent()
  planBusy.value = true; error.value = ''; notice.value = ''
  try {
    await callApp('AppendPlanApproval', { plan_id: plan.id, decision, scope: [], idempotency_key: idempotencyKey('approval.' + decision, plan.id) } as unknown as AppMethodArgs<'AppendPlanApproval'>[0])
    if (!isCurrent()) return
    notice.value = t('autonomous.plans.approvalRecorded')
    await loadPlan()
  } catch (e) {
    // An audit/commit outcome may be unknown. Never replay a mutation automatically.
    if (isCurrent()) { error.value = errorText(e); notice.value = t('autonomous.plans.resolveBeforeRetry') }
  } finally { if (isCurrent()) planBusy.value = false }
}
async function createRun() {
  if (!planData.value || !window.confirm(t('autonomous.plans.confirmRun'))) return
  const isCurrent = ownerScopeIsCurrent()
  const plan = planData.value
  planBusy.value = true; error.value = ''; notice.value = ''; runReceipt.value = null
  try {
    const receipt = await callApp('CreateRun', null as unknown as AppMethodArgs<'CreateRun'>[0], plan.id, plan.digest, idempotencyKey('run', plan.id), '')
    if (!isCurrent()) return
    runReceipt.value = receipt
    notice.value = t('autonomous.plans.runCreated')
  } catch (e) {
    if (isCurrent()) { error.value = errorText(e); notice.value = t('autonomous.plans.resolveBeforeRetry') }
  } finally { if (isCurrent()) planBusy.value = false }
}
onMounted(refresh)
</script>

<style scoped>
.autonomous-view { display: grid; gap: 1rem; max-width: 1120px; }
.autonomous-header, .autonomous-section-head, .autonomous-policy-row, .autonomous-inline-form { display: flex; align-items: center; justify-content: space-between; gap: .75rem; flex-wrap: wrap; }
.autonomous-audit-filters { display: grid; grid-template-columns: repeat(auto-fit, minmax(180px, 1fr)); gap: .6rem; margin: .75rem 0; }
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
.autonomous-plan-editor { margin: 1rem 0 1.5rem; padding: 1rem; border: 1px solid var(--border-color); border-radius: .5rem; }
.autonomous-action-editor { margin: 1rem 0; padding: .8rem; border: 1px solid var(--border-color); border-radius: .4rem; }
.autonomous-action-editor > .autonomous-section-head { align-items: flex-start; }
.autonomous-action-editor details { margin: .5rem 0; }
.autonomous-action-editor summary { cursor: pointer; }
.autonomous-plan dl { display: grid; grid-template-columns: minmax(120px, 180px) minmax(0, 1fr); gap: .35rem .75rem; overflow-wrap: anywhere; }
.autonomous-plan dd { margin: 0; }
.autonomous-advanced { margin: .75rem 0; }
.autonomous-advanced summary { cursor: pointer; font-weight: 600; }
.autonomous-selector-editor { font-family: monospace; min-height: 12rem; white-space: pre; }
.autonomous-json { white-space: pre-wrap; overflow-wrap: anywhere; max-height: 28rem; overflow: auto; padding: .8rem; background: var(--surface-secondary); border-radius: .4rem; }
.mono { font-family: monospace; }
@media (max-width: 640px) { .autonomous-plan dl { grid-template-columns: 1fr; } }
</style>
