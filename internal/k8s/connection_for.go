// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package k8s

import (
	"errors"

	typedappsv1 "k8s.io/client-go/kubernetes/typed/apps/v1"
	typedauthorizationv1 "k8s.io/client-go/kubernetes/typed/authorization/v1"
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

// ConnectionForPlan возвращает (при необходимости создаёт) подключение для указанного плана
// соединения. Это используется для Plan-bound технических принципалов (Team/Service), где
// ключ пула включает идентификатор принципала и биндинга.
//
// Метод не меняет активный кластер вида. Подключение берётся из общего пула или создаётся
// заново по переданному плану. Вызывающий отвечает за время жизни соединения на время операции.
func (m *Manager) ConnectionForPlan(p ConnPlan) (*ClusterConnection, error) {
	if p.ClusterID == "" {
		return nil, errors.New("k8s: empty cluster id in plan")
	}
	if p.Key == "" {
		return nil, errors.New("k8s: empty pool key in plan")
	}
	if p.principal == nil || !p.Subject.IsPrincipal() || p.Subject.Validate() != nil || p.credentialVersion == 0 ||
		p.Subject.ClusterID != p.ClusterID || p.Key != principalPoolKey(p.ClusterID, p.Subject.Principal, p.Subject.BindingID, p.credentialVersion) {
		return nil, errors.New("k8s: ConnectionForPlan requires an exact version-pinned technical principal plan")
	}
	build := m.build
	if build == nil {
		build = buildPlanConnection
	}
	conn, err := m.pool.getOrCreate(p.Key, func() (*ClusterConnection, error) { return build(p) })
	if err != nil {
		return nil, err
	}
	m.authLost.Delete(p.Key) // вход действует: пометка «нужен вход» снимается до первого отказа брокера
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

// AuthorizationV1 exposes the authorization/v1 API group on this exact connection.
func (c *ClusterConnection) AuthorizationV1() typedauthorizationv1.AuthorizationV1Interface {
	return c.Client.AuthorizationV1()
}
