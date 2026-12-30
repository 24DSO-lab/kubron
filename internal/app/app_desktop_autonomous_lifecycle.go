// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package app

import (
	"context"
	"fmt"
	"time"

	"github.com/24DSO-lab/kubron/internal/auth"
	"github.com/24DSO-lab/kubron/internal/store"
	"github.com/24DSO-lab/kubron/internal/store/phase3file"
	"github.com/24DSO-lab/kubron/internal/trigger"
)

// DesktopAutonomousStatus — общий статус Autonomous для Desktop Overview.
type DesktopAutonomousStatus struct {
	ProcessorConfigured bool   `json:"processorConfigured"`
	ProcessorActive     bool   `json:"processorActive"`
	ProcessorReason     string `json:"processorReason"`
	WorkerRunning       bool   `json:"workerRunning"`
	WorkerReason        string `json:"workerReason"`
	RestartRequired     bool   `json:"restartRequired"`
	TriggerSources      int    `json:"triggerSources"`
	EnabledSources      int    `json:"enabledSources"`
	PendingReceipts     int    `json:"pendingReceipts"`
}

// GetDesktopAutonomousStatus возвращает общий статус Autonomous для Desktop.
func (a *App) GetDesktopAutonomousStatus() (DesktopAutonomousStatus, error) {
	if err := a.authz(auth.PermClusterManage); err != nil {
		return DesktopAutonomousStatus{}, err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	provisioning, err := a.GetDesktopAutonomousProvisioning()
	if err != nil {
		return DesktopAutonomousStatus{}, err
	}
	sources, err := a.ListTriggerSources(ctx)
	if err != nil {
		return DesktopAutonomousStatus{}, err
	}
	enabled := 0
	for _, s := range sources {
		if string(s.State) == string(trigger.SourceEnabled) {
			enabled++
		}
	}
	pending := 0
	for _, s := range sources {
		receipts, err := a.ListDesktopTriggerReceipts(s.ID, 50)
		if err != nil {
			return DesktopAutonomousStatus{}, fmt.Errorf("list trigger receipts for source %s: %w", s.ID, err)
		}
		for _, r := range receipts.Items {
			if r.State == string(trigger.ReceiptAccepted) || r.State == string(trigger.ReceiptProcessing) {
				pending++
			}
		}
	}
	return DesktopAutonomousStatus{
		ProcessorConfigured: provisioning.ConfiguredProcessorPrincipalID != "",
		ProcessorActive:     provisioning.ActiveProcessorPrincipalID != "",
		ProcessorReason:     provisioning.WorkerReason,
		WorkerRunning:       provisioning.WorkerRunning,
		WorkerReason:        provisioning.WorkerReason,
		RestartRequired:     provisioning.RestartRequired,
		TriggerSources:      len(sources),
		EnabledSources:      enabled,
		PendingReceipts:     pending,
	}, nil
}

// StartDesktopTriggerWorker запускает Desktop Trigger receipt processor.
func (a *App) StartDesktopTriggerWorker() error {
	if err := a.authz(auth.PermClusterManage); err != nil {
		return err
	}
	graphStore, ok := a.store.(interface{ Phase3Graph() *phase3file.Store })
	if !ok || graphStore.Phase3Graph() == nil {
		return trigger.ErrUnavailable
	}
	graph := graphStore.Phase3Graph()
	recorder := a.criticalAudit
	if recorder == nil {
		var err error
		recorder, err = store.OpenCriticalRecorder(a.store)
		if err != nil {
			return err
		}
		a.criticalAudit = recorder
	}
	a.startDesktopTriggerRuntime(graph, recorder)
	return nil
}

// StopDesktopTriggerWorker останавливает Desktop Trigger receipt processor.
func (a *App) StopDesktopTriggerWorker() error {
	if err := a.authz(auth.PermClusterManage); err != nil {
		return err
	}
	a.stopDesktopTriggerRuntime()
	return nil
}
