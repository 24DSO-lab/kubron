// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package k8s

import (
	"errors"

	typedappsv1 "k8s.io/client-go/kubernetes/typed/apps/v1"
	typedautoscalingv1 "k8s.io/client-go/kubernetes/typed/autoscaling/v1"
)

// ConnectionForCluster возвращает (при необходимости создаёт) подключение к указанному кластеру,
// не делая его активным для этого вида. Используется execution adapters, которым нужен
// Plan-bound клиент без изменения ambient active connection.
//
// Метод не меняет активный кластер вида и не запускает informers для него: подключение просто
// берётся из общего пула или создаётся заново. Вызывающий отвечает за время жизни соединения
// на время операции; пул сам управляет переиспользованием.
func (m *Manager) ConnectionForCluster(clusterID string) (*ClusterConnection, error) {
	if clusterID == "" {
		return nil, errors.New("k8s: empty cluster id")
	}
	_, conn, err := m.connect(clusterID)
	if err != nil {
		return nil, err
	}
	return conn, nil
}

// AppsV1 exposes the apps/v1 API group for typed clients.
func (c *ClusterConnection) AppsV1() typedappsv1.AppsV1Interface {
	return c.Client.AppsV1()
}

// AutoscalingV1 exposes the autoscaling/v1 API group for typed clients.
func (c *ClusterConnection) AutoscalingV1() typedautoscalingv1.AutoscalingV1Interface {
	return c.Client.AutoscalingV1()
}
