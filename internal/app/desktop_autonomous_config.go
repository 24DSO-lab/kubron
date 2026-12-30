// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package app

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/24DSO-lab/kubron/internal/identity"
	"github.com/24DSO-lab/kubron/internal/k8s"
	"github.com/24DSO-lab/kubron/internal/trigger"
)

const desktopAutonomousConfigFile = "desktop-autonomous.json"

type desktopAutonomousConfig struct {
	Version              int    `json:"version"`
	ProcessorPrincipalID string `json:"processorPrincipalId"`
}

func desktopAutonomousConfigPath() (string, error) {
	if err := k8s.InitKubronDir(); err != nil {
		return "", err
	}
	return filepath.Join(k8s.GetKubronDir(), desktopAutonomousConfigFile), nil
}

func parseDesktopTriggerProcessorConfiguration(data []byte) (string, error) {
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	var config desktopAutonomousConfig
	if err := decoder.Decode(&config); err != nil || config.Version != 1 ||
		(config.ProcessorPrincipalID != "" && !identity.ValidID(config.ProcessorPrincipalID)) {
		return "", trigger.ErrUnauthenticated
	}
	if err := decoder.Decode(new(any)); !errors.Is(err, io.EOF) {
		return "", trigger.ErrUnauthenticated
	}
	return config.ProcessorPrincipalID, nil
}

func readDesktopTriggerProcessorConfiguration() (string, error) {
	path, err := desktopAutonomousConfigPath()
	if err != nil {
		return "", err
	}
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	return parseDesktopTriggerProcessorConfiguration(data)
}

func writeDesktopTriggerProcessorConfiguration(principalID string) error {
	if principalID != "" && !identity.ValidID(principalID) {
		return trigger.ErrUnauthenticated
	}
	path, err := desktopAutonomousConfigPath()
	if err != nil {
		return err
	}
	data, err := json.Marshal(desktopAutonomousConfig{Version: 1, ProcessorPrincipalID: principalID})
	if err != nil {
		return err
	}
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".desktop-autonomous-*.tmp")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	defer func() { _ = os.Remove(tmpName) }()
	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		return err
	}
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmpName, path); err != nil {
		return err
	}
	return nil
}

// loadDesktopTriggerProcessorConfiguration captures the environment/configuration once at process startup.
// The environment remains a supported source when no saved selection exists; a mismatch with saved state fails closed.
func (a *App) loadDesktopTriggerProcessorConfiguration() error {
	if a == nil {
		return trigger.ErrUnavailable
	}
	saved, err := readDesktopTriggerProcessorConfiguration()
	a.triggerProcessorConfiguredID = saved
	a.triggerProcessorConfigLoaded = true
	env := strings.TrimSpace(os.Getenv(desktopTriggerProcessorPrincipalEnv))
	if err != nil {
		a.triggerProcessorActiveID = ""
		a.triggerProcessorReason = "processor_configuration_invalid"
		return err
	}
	switch {
	case env != "":
		if !identity.ValidID(env) {
			a.triggerProcessorActiveID = ""
			a.triggerProcessorReason = "processor_configuration_invalid"
			return trigger.ErrUnauthenticated
		}
		if saved != "" && env != saved {
			a.triggerProcessorActiveID = ""
			a.triggerProcessorReason = "processor_configuration_mismatch"
			return trigger.ErrUnauthenticated
		}
		a.triggerProcessorActiveID = env
	default:
		a.triggerProcessorActiveID = saved
	}
	if a.triggerProcessorActiveID == "" {
		a.triggerProcessorReason = "processor_not_configured"
	}
	return err
}

func (a *App) desktopTriggerProcessorPrincipalID() (string, error) {
	if a != nil && a.triggerProcessorConfigLoaded {
		if !identity.ValidID(a.triggerProcessorActiveID) {
			reason := a.triggerProcessorReason
			if reason == "" {
				reason = "processor_not_configured"
			}
			return "", desktopTriggerReasonError{reason: reason, cause: trigger.ErrUnauthenticated}
		}
		return a.triggerProcessorActiveID, nil
	}
	principalID, err := desktopTriggerProcessorPrincipalID()
	if err != nil {
		return "", desktopTriggerReasonError{reason: "processor_configuration_invalid", cause: err}
	}
	return principalID, nil
}
