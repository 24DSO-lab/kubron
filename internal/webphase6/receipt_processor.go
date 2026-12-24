// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package webphase6

import (
	"github.com/24DSO-lab/kubron/internal/phase6handoff"
	"github.com/24DSO-lab/kubron/internal/run"
)

type autonomousPlanCreator = phase6handoff.PlanCreator
type autonomousRunCreator = phase6handoff.RunCreator

// AutonomousReceiptProcessor is the server-owned receipt-to-Plan/Run handoff.
type AutonomousReceiptProcessor = phase6handoff.Processor

func NewAutonomousReceiptProcessor(plans phase6handoff.PlanCreator, runs phase6handoff.RunCreator,
	verifier run.AutonomousProcessingVerifier) (*AutonomousReceiptProcessor, error) {
	return phase6handoff.New(plans, runs, verifier)
}

func classifyReceiptProcessingError(err error) error { return phase6handoff.ClassifyError(err) }

func autonomousRunKey(organizationID, receiptID string) string {
	return phase6handoff.RunIdempotencyKey(organizationID, receiptID)
}
