// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package orchestration

import (
	"context"

	"github.com/24DSO-lab/kubron/internal/run"
	"github.com/24DSO-lab/kubron/internal/target"
)

func matchesTarget(slot Slot, actual target.TargetIdentity) bool {
	return slot.Target != nil && *slot.Target == actual && actual.ClusterID == slot.ClusterID
}

// VerifiedGates checks the durable Run state for every slot in earlier waves.
// RunSucceeded is reached through the ordinary Run Engine's verification path.
type VerifiedGates struct{ Runs run.RunReader }

func (g VerifiedGates) Allows(ctx context.Context, p ParentSnapshot, slot Slot) (bool, error) {
	if slot.Gate == "" {
		return true, nil
	}
	if slot.Gate != "verified" || g.Runs == nil || p.Validate() != nil {
		return false, ErrInvalid
	}
	links := make(map[SlotID]ChildLink, len(p.Links))
	for _, l := range p.Links {
		links[l.SlotID] = l
	}
	checked := false
	for _, earlier := range p.Manifest.Slots {
		if earlier.Wave >= slot.Wave {
			continue
		}
		checked = true
		link, ok := links[earlier.ID]
		if !ok {
			return false, nil
		}
		child, err := g.Runs.GetRun(ctx, earlier.Owner, link.RunID)
		if err != nil {
			return false, err
		}
		if child.ID() != link.RunID || !matchesChild(p, earlier, child) {
			return false, run.ErrPlanMismatch
		}
		if !verifiedSuccess(child) {
			return false, nil
		}
	}
	// A gate without evidence is never satisfied.
	return checked, nil
}

func checkGate(ctx context.Context, verifier GateVerifier, runs run.RunReader, p ParentSnapshot, slot Slot) (bool, error) {
	if slot.Gate == "" {
		return true, nil
	}
	if verifier == nil {
		verifier = VerifiedGates{Runs: runs}
	}
	return verifier.Allows(ctx, p, slot)
}
