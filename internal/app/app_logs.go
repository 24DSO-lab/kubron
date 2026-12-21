// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package app

import (
	"github.com/24DSO-lab/kubron/internal/auth"
	"github.com/24DSO-lab/kubron/internal/streamid"
)

// logStreamOwner returns a server-derived owner scope. Including the view session prevents
// two browser sessions for the same user from controlling each other's streams.
func (a *App) logStreamOwner() (string, error) {
	user, err := a.auth.Current()
	if err != nil {
		return "", err
	}
	return a.sessionID + "\x00" + user.ID, nil
}

func (a *App) StartLogStream(streamID, namespace, pod, container string, tail int64) error {
	if err := a.authz(auth.PermRead); err != nil {
		return err
	}
	if err := streamid.Check(a.replicaID, streamID); err != nil {
		return err
	}
	ownerID, err := a.logStreamOwner()
	if err != nil {
		return err
	}
	return a.k8sMgr.StartLogStream(ownerID, streamID, namespace, pod, container, tail)
}

func (a *App) StopLogStream(streamID string) error {
	if err := a.authz(auth.PermRead); err != nil {
		return err
	}
	if err := streamid.Check(a.replicaID, streamID); err != nil {
		return err
	}
	ownerID, err := a.logStreamOwner()
	if err != nil {
		return err
	}
	a.k8sMgr.StopLogStream(ownerID, streamID)
	return nil
}
