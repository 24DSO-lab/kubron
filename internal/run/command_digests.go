// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package run

// The digest helpers intentionally exclude CommandID and CommandDigest: CommandID is
// the idempotency key, while the digest binds the complete semantic payload.
func TransitionRunCommandDigest(c TransitionRunCommand) (Digest, error) {
	return CommandDigest("transition_run", struct {
		Owner           OwnerScope
		RunID           RunID
		ExpectedVersion uint64
		Transition      RunTransition
	}{c.Owner, c.RunID, c.ExpectedVersion, c.Transition})
}
func TransitionStepCommandDigest(c TransitionStepCommand) (Digest, error) {
	return CommandDigest("transition_step", struct {
		Owner           OwnerScope
		StepID          StepID
		ExpectedVersion uint64
		WorkerID        WorkerID
		FencingToken    uint64
		LeaseRevision   uint64
		Transition      StepTransition
	}{c.Owner, c.StepID, c.ExpectedVersion, c.WorkerID, c.FencingToken, c.LeaseRevision, c.Transition})
}
func CancelRunCommandDigest(c CancelRunCommand) (Digest, error) {
	return CommandDigest("cancel_run", struct {
		Owner           OwnerScope
		RunID           RunID
		ExpectedVersion uint64
		ReasonCode      string
		RequestedAt     string
	}{c.Owner, c.RunID, c.ExpectedVersion, c.ReasonCode, c.RequestedAt.UTC().Format("2006-01-02T15:04:05.999999999Z07:00")})
}
func ClaimStepCommandDigest(c ClaimStepCommand) (Digest, error) {
	return CommandDigest("claim_step", struct {
		Owner           OwnerScope
		RunID           RunID
		StepID          StepID
		WorkerID        WorkerID
		ExpectedVersion uint64
		LeaseDuration   int64
		Purpose         LeasePurpose
	}{c.Owner, c.RunID, c.StepID, c.WorkerID, c.ExpectedVersion, int64(c.LeaseDuration), c.Purpose})
}
func RenewLeaseCommandDigest(c RenewLeaseCommand) (Digest, error) {
	return CommandDigest("renew_lease", struct {
		Owner                 OwnerScope
		StepID                StepID
		WorkerID              WorkerID
		FencingToken          uint64
		ExpectedLeaseRevision uint64
		LeaseDuration         int64
	}{c.Owner, c.StepID, c.WorkerID, c.FencingToken, c.ExpectedLeaseRevision, int64(c.LeaseDuration)})
}
func RecordStepIntentCommandDigest(c RecordStepIntentCommand) (Digest, error) {
	return CommandDigest("record_step_intent", struct {
		Owner           OwnerScope
		StepID          StepID
		ExpectedVersion uint64
		WorkerID        WorkerID
		FencingToken    uint64
		LeaseRevision   uint64
		Attempt         Attempt
		AuditEventID    string
		RecordedAt      string
	}{c.Owner, c.StepID, c.ExpectedVersion, c.WorkerID, c.FencingToken, c.LeaseRevision, c.Attempt, c.AuditEventID,
		c.RecordedAt.UTC().Format("2006-01-02T15:04:05.999999999Z07:00")})
}
func ReconcileCommandDigest(c ReconcileCommand) (Digest, error) {
	return CommandDigest("reconcile_step", struct {
		Owner               OwnerScope
		RunID               RunID
		StepID              StepID
		ExpectedRunVersion  uint64
		ExpectedStepVersion uint64
		LeaseRevision       uint64
		WorkerID            WorkerID
		FencingToken        uint64
		EvidenceRef         string
		AuditEventID        string
		Outcome             StepState
		ReasonCode          string
		LeaseUntil          string
		ReconciledAt        string
	}{c.Owner, c.RunID, c.StepID, c.ExpectedRunVersion, c.ExpectedStepVersion, c.LeaseRevision, c.WorkerID, c.FencingToken, c.EvidenceRef, c.AuditEventID, c.Outcome, c.ReasonCode,
		c.LeaseUntil.UTC().Format("2006-01-02T15:04:05.999999999Z07:00"),
		c.ReconciledAt.UTC().Format("2006-01-02T15:04:05.999999999Z07:00")})
}
func UpdateOutcomeSummaryCommandDigest(c UpdateOutcomeSummaryCommand) (Digest, error) {
	return CommandDigest("update_outcome_summary", struct {
		Owner           OwnerScope
		RunID           RunID
		ExpectedVersion uint64
		Summary         OutcomeSummary
		StepOutcomes    []StepOutcome
		UpdatedAt       string
	}{c.Owner, c.RunID, c.ExpectedVersion, c.Summary, c.StepOutcomes, c.UpdatedAt.UTC().Format("2006-01-02T15:04:05.999999999Z07:00")})
}
