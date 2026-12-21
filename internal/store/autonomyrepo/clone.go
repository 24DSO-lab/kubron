// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package autonomyrepo

import (
	"time"

	"github.com/24DSO-lab/kubron/internal/autonomy"
)

// cloneSlice копирует срез, СОХРАНЯЯ различие nil и пустого: для Constraints nil AllowedActions означает «нет
// allow-листа», а пустой не-nil список — «разрешено ничего». Потеря этого различия молча ослабила бы политику.
func cloneSlice[E any](s []E) []E {
	if s == nil {
		return nil
	}
	return append(make([]E, 0, len(s)), s...)
}

func cloneConstraints(c autonomy.Constraints) autonomy.Constraints {
	c.AllowedActions = cloneSlice(c.AllowedActions)
	c.DeniedActions = cloneSlice(c.DeniedActions)
	c.RequiredApprovals = cloneSlice(c.RequiredApprovals)
	c.Budgets = cloneSlice(c.Budgets)
	c.BudgetRules = cloneSlice(c.BudgetRules)
	if c.TimeWindowRules != nil {
		c.TimeWindowRules = make([]autonomy.TimeWindowRule, len(c.TimeWindowRules))
		for i, w := range c.TimeWindowRules {
			c.TimeWindowRules[i] = w
			c.TimeWindowRules[i].Days = cloneSlice[time.Weekday](w.Days)
		}
	}
	if c.AllowedTimeWindows != nil {
		ws := make([]autonomy.TimeWindow, len(c.AllowedTimeWindows))
		for i, w := range c.AllowedTimeWindows {
			ws[i] = w
			ws[i].Days = cloneSlice[time.Weekday](w.Days)
		}
		c.AllowedTimeWindows = ws
	}
	return c
}

func clonePolicy(p autonomy.Policy) autonomy.Policy {
	p.Constraints = cloneConstraints(p.Constraints)
	return p
}

func cloneProfile(p autonomy.Profile) autonomy.Profile {
	p.Constraints = cloneConstraints(p.Constraints)
	return p
}
