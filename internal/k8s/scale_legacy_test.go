// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package k8s

import (
	"errors"
	"testing"
)

func TestLegacyScaleMethodsFailClosedWithoutActiveConnection(t *testing.T) {
	manager := NewManager()
	cases := map[string]func() error{
		"Deployment":  func() error { return manager.ScaleDeployment("production", "api", 3) },
		"ReplicaSet":  func() error { return manager.ScaleReplicaSet("production", "api", 3) },
		"StatefulSet": func() error { return manager.ScaleStatefulSet("production", "api", 3) },
	}
	for name, scale := range cases {
		t.Run(name, func(t *testing.T) {
			if err := scale(); !errors.Is(err, ErrDirectScaleDisabled) {
				t.Fatalf("legacy Scale method error = %v, want ErrDirectScaleDisabled", err)
			}
		})
	}
}
