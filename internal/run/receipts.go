// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package run

// Receipts are immutable value wrappers. Repositories return the original receipt on
// an identical command replay rather than manufacturing a new version or lease.

type TransitionRunReceipt struct {
	run       Run
	commandID CommandID
	replayed  bool
}

func NewTransitionRunReceipt(r Run, id CommandID, replayed bool) (TransitionRunReceipt, error) {
	if !validOpaqueID(string(r.id)) || r.version == 0 || !validOpaqueID(string(id)) {
		return TransitionRunReceipt{}, ErrInvalid
	}
	return TransitionRunReceipt{run: r, commandID: id, replayed: replayed}, nil
}
func (r TransitionRunReceipt) Run() Run             { return r.run }
func (r TransitionRunReceipt) CommandID() CommandID { return r.commandID }
func (r TransitionRunReceipt) Replayed() bool       { return r.replayed }

type CancelRunReceipt struct {
	run       Run
	commandID CommandID
	replayed  bool
}

func NewCancelRunReceipt(r Run, id CommandID, replayed bool) (CancelRunReceipt, error) {
	if !validOpaqueID(string(r.id)) || r.version == 0 || !validOpaqueID(string(id)) || r.state != RunCancelRequested {
		return CancelRunReceipt{}, ErrInvalid
	}
	return CancelRunReceipt{run: r, commandID: id, replayed: replayed}, nil
}
func (r CancelRunReceipt) Run() Run             { return r.run }
func (r CancelRunReceipt) CommandID() CommandID { return r.commandID }
func (r CancelRunReceipt) Replayed() bool       { return r.replayed }

type TransitionStepReceipt struct {
	step      Step
	commandID CommandID
	replayed  bool
}

func NewTransitionStepReceipt(s Step, id CommandID, replayed bool) (TransitionStepReceipt, error) {
	if !validOpaqueID(string(s.id)) || s.version == 0 || !validOpaqueID(string(id)) {
		return TransitionStepReceipt{}, ErrInvalid
	}
	return TransitionStepReceipt{step: s, commandID: id, replayed: replayed}, nil
}
func (r TransitionStepReceipt) Step() Step           { return r.step }
func (r TransitionStepReceipt) CommandID() CommandID { return r.commandID }
func (r TransitionStepReceipt) Replayed() bool       { return r.replayed }

type ClaimStepReceipt struct {
	step      Step
	commandID CommandID
	replayed  bool
}

func NewClaimStepReceipt(s Step, id CommandID, replayed bool) (ClaimStepReceipt, error) {
	if !validOpaqueID(string(s.id)) || s.state != StepClaimed || s.lease.Empty() ||
		s.lease.purpose != LeaseExecution || !validOpaqueID(string(id)) {
		return ClaimStepReceipt{}, ErrInvalid
	}
	return ClaimStepReceipt{step: s, commandID: id, replayed: replayed}, nil
}
func (r ClaimStepReceipt) Step() Step            { return r.step }
func (r ClaimStepReceipt) Lease() Lease          { return r.step.lease }
func (r ClaimStepReceipt) AttemptNumber() uint32 { return r.step.attempt }
func (r ClaimStepReceipt) CommandID() CommandID  { return r.commandID }
func (r ClaimStepReceipt) Replayed() bool        { return r.replayed }

type RenewLeaseReceipt struct {
	lease     Lease
	commandID CommandID
	replayed  bool
}

func NewRenewLeaseReceipt(l Lease, id CommandID, replayed bool) (RenewLeaseReceipt, error) {
	if l.Empty() || l.owner == "" || l.fencing == 0 || l.revision == 0 || !validOpaqueID(string(id)) {
		return RenewLeaseReceipt{}, ErrInvalid
	}
	return RenewLeaseReceipt{lease: l, commandID: id, replayed: replayed}, nil
}
func (r RenewLeaseReceipt) Lease() Lease         { return r.lease }
func (r RenewLeaseReceipt) CommandID() CommandID { return r.commandID }
func (r RenewLeaseReceipt) Replayed() bool       { return r.replayed }

type ReconcileReceipt struct {
	step      Step
	commandID CommandID
	replayed  bool
}

func NewReconcileReceipt(s Step, id CommandID, replayed bool) (ReconcileReceipt, error) {
	if !validOpaqueID(string(s.id)) || s.version == 0 || !validOpaqueID(string(id)) {
		return ReconcileReceipt{}, ErrInvalid
	}
	return ReconcileReceipt{step: s, commandID: id, replayed: replayed}, nil
}
func (r ReconcileReceipt) Step() Step           { return r.step }
func (r ReconcileReceipt) CommandID() CommandID { return r.commandID }
func (r ReconcileReceipt) Replayed() bool       { return r.replayed }
