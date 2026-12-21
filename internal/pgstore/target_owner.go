// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package pgstore

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"

	"github.com/24DSO-lab/kubron/internal/target"
)

// GroupOwner возвращает владельца группы БЕЗ проверки видимости. Метод не входит в target.Backend: он нужен только
// доверенному слою интегратора (критичный аудит должен записать owner до мутации, а запрос Update/Deactivate его
// не содержит). Наружу, к клиентам, он не выставляется. Owner берётся из колонок и сверяется с каноническим scope.
func (b targetBackend) GroupOwner(ctx context.Context, id string) (target.OwnerScope, error) {
	var kind, org, team string
	err := b.s.pool.QueryRow(ctx, `SELECT owner_kind, owner_org_id, owner_team_id FROM target_groups WHERE id = $1`, id).Scan(&kind, &org, &team)
	if errors.Is(err, pgx.ErrNoRows) {
		return target.OwnerScope{}, target.ErrNotFound
	}
	if err != nil {
		return target.OwnerScope{}, target.ErrUnavailable
	}
	owner := target.OrganizationOwner(org)
	if kind == "team" {
		owner = target.TeamOwner(org, team)
	}
	if owner.Validate() != nil {
		return target.OwnerScope{}, target.ErrUnavailable
	}
	return owner, nil
}
