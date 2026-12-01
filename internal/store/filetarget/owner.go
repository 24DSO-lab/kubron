// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package filetarget

import (
	"context"

	"github.com/24DSO-lab/kubron/internal/target"
)

// GroupOwner возвращает владельца группы БЕЗ проверки видимости. Метод не входит в target.Backend: он нужен только
// доверенному слою интегратора (критичный аудит должен записать owner до мутации, а запрос Update/Deactivate его
// не содержит). Наружу, к клиентам, он не выставляется.
func (b *Backend) GroupOwner(ctx context.Context, id string) (target.OwnerScope, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if err := b.enter(ctx); err != nil {
		return target.OwnerScope{}, err
	}
	g, ok := b.groups[id]
	if !ok {
		return target.OwnerScope{}, target.ErrNotFound
	}
	return g.Owner, nil
}
