// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package target_test

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/24DSO-lab/kubron/internal/target"
)

func validQuery() target.QuerySelector {
	return target.QuerySelector{
		ClusterIDs: []string{"c1"}, Version: "v1", Kind: "Pod", Namespaces: []string{"default"},
		Labels: target.LabelSelector{
			MatchLabels:      map[string]string{"app": "web"},
			MatchExpressions: []target.LabelRequirement{{Key: "tier", Operator: target.OpIn, Values: []string{"a", "b"}}},
		},
		Fields: []target.FieldRequirement{{Field: "metadata.name", Value: "x"}},
	}
}

func TestSelectorValidation(t *testing.T) {
	lim := target.DefaultLimits()
	ok(t, target.SelectorDefinition{Queries: []target.QuerySelector{validQuery()}}.Validate(lim))
	ok(t, target.SelectorDefinition{Members: []target.ObjectRef{member("c1", "cm")}}.Validate(lim))

	mutate := func(f func(q *target.QuerySelector)) target.SelectorDefinition {
		q := validQuery()
		f(&q)
		return target.SelectorDefinition{Queries: []target.QuerySelector{q}}
	}
	bad := map[string]target.SelectorDefinition{
		"empty selector":         {},
		"query without clusters": mutate(func(q *target.QuerySelector) { q.ClusterIDs = nil }),
		"bad cluster id":         mutate(func(q *target.QuerySelector) { q.ClusterIDs = []string{"a/b"} }),
		"bad kind":               mutate(func(q *target.QuerySelector) { q.Kind = "pod; drop" }),
		"bad version":            mutate(func(q *target.QuerySelector) { q.Version = "V1" }),
		"bad namespace":          mutate(func(q *target.QuerySelector) { q.Namespaces = []string{"Bad_NS"} }),
		"bad label key":          mutate(func(q *target.QuerySelector) { q.Labels.MatchLabels = map[string]string{"-x": "y"} }),
		"bad label value":        mutate(func(q *target.QuerySelector) { q.Labels.MatchLabels = map[string]string{"a": "x y"} }),
		"unknown operator":       mutate(func(q *target.QuerySelector) { q.Labels.MatchExpressions[0].Operator = "Matches" }),
		"In without values":      mutate(func(q *target.QuerySelector) { q.Labels.MatchExpressions[0].Values = nil }),
		"Exists with values": mutate(func(q *target.QuerySelector) {
			q.Labels.MatchExpressions = []target.LabelRequirement{{Key: "k", Operator: target.OpExists, Values: []string{"v"}}}
		}),
		"field outside allowlist": mutate(func(q *target.QuerySelector) {
			q.Fields = []target.FieldRequirement{{Field: "spec.nodeName", Value: "n"}}
		}),
		"script in field value": mutate(func(q *target.QuerySelector) {
			q.Fields = []target.FieldRequirement{{Field: "metadata.name", Value: "a b"}}
		}),
		"member without name":   {Members: []target.ObjectRef{{ClusterID: "c1", Version: "v1", Kind: "Pod"}}},
		"member path traversal": {Members: []target.ObjectRef{{ClusterID: "c1", Version: "v1", Kind: "Pod", Name: ".."}}},
		"member bad group":      {Members: []target.ObjectRef{{ClusterID: "c1", Group: "Apps/", Version: "v1", Kind: "Pod", Name: "p"}}},
	}
	for name, sel := range bad {
		if err := sel.Validate(lim); err == nil {
			t.Errorf("%s: expected rejection", name)
		} else if !errorsIs(err, target.ErrInvalid) {
			t.Errorf("%s: got %v", name, err)
		}
	}
}

func errorsIs(err, want error) bool {
	e, ok := err.(*target.Error)
	return ok && e.Is(want)
}

func TestSelectorServerSideLimits(t *testing.T) {
	lim := target.DefaultLimits()
	lim.MaxMembers, lim.MaxQueries, lim.MaxClusters = 2, 2, 2
	lim.MaxNamespacesPerQuery, lim.MaxLabelRequirements, lim.MaxValuesPerRequirement = 2, 2, 2
	lim.MaxFieldRequirements, lim.MaxClustersPerQuery, lim.MaxQueryBudget = 1, 2, 4

	limited := func(sel target.SelectorDefinition) {
		t.Helper()
		err := sel.Validate(lim)
		is(t, err, target.ErrInvalid)
		if e := err.(*target.Error); e.Reason != string(target.ReasonSelectorLimitExceeded) {
			t.Fatalf("reason = %q, want selector_limit_exceeded", e.Reason)
		}
	}
	m := func(n int) []target.ObjectRef {
		var out []target.ObjectRef
		for i := 0; i < n; i++ {
			out = append(out, member("c1", fmt.Sprintf("m%d", i)))
		}
		return out
	}
	limited(target.SelectorDefinition{Members: m(3)})
	limited(target.SelectorDefinition{Queries: []target.QuerySelector{validQuery(), validQuery(), validQuery()}})
	limited(target.SelectorDefinition{Members: []target.ObjectRef{member("c1", "a"), member("c2", "b")}, Queries: []target.QuerySelector{func() target.QuerySelector { q := validQuery(); q.ClusterIDs = []string{"c3"}; return q }()}})
	q := validQuery()
	q.Namespaces = []string{"a", "b", "c"}
	limited(target.SelectorDefinition{Queries: []target.QuerySelector{q}})
	q = validQuery()
	q.Labels.MatchLabels = map[string]string{"a": "1", "b": "2", "c": "3"}
	limited(target.SelectorDefinition{Queries: []target.QuerySelector{q}})
	q = validQuery()
	q.Labels.MatchExpressions[0].Values = []string{"a", "b", "c"}
	limited(target.SelectorDefinition{Queries: []target.QuerySelector{q}})
	q = validQuery()
	q.Fields = []target.FieldRequirement{{Field: "metadata.name", Value: "a"}, {Field: "metadata.namespace", Value: "b"}}
	limited(target.SelectorDefinition{Queries: []target.QuerySelector{q}})
	q = validQuery()
	q.ClusterIDs = []string{"c1", "c2", "c3"}
	limited(target.SelectorDefinition{Queries: []target.QuerySelector{q}})
	// Бюджет: 2 члена + 2 запроса × 2 кластера = 6 > 4.
	q = validQuery()
	q.ClusterIDs = []string{"c1", "c2"}
	q2 := q
	q2.Kind = "Node"
	limited(target.SelectorDefinition{Members: []target.ObjectRef{member("c1", "a"), member("c1", "b")}, Queries: []target.QuerySelector{q, q2}})
}

func TestLimitsConfigurationCannotExceedHardCeilings(t *testing.T) {
	ok(t, target.DefaultLimits().Validate())
	l := target.DefaultLimits()
	l.MaxTargets++
	is(t, l.Validate(), target.ErrInvalid)
	l = target.DefaultLimits()
	l.MaxQueryBudget = 0
	is(t, l.Validate(), target.ErrInvalid)
	l = target.DefaultLimits()
	l.Timeout = 0
	is(t, l.Validate(), target.ErrInvalid)
	e := newEnv(t, nil)
	_ = e
	_, err := target.NewService(target.Deps{})
	is(t, err, target.ErrInvalid)
	bad := target.DefaultLimits()
	bad.MaxMembers = 100000
	_, err = target.NewService(target.Deps{Backend: e.backend, Access: e.access, Owners: e.owners, Reader: e.reader, Limits: &bad})
	is(t, err, target.ErrInvalid)
}

func TestSelectorCanonicalIsIdempotentAndOrderIndependent(t *testing.T) {
	a := target.SelectorDefinition{
		Members: []target.ObjectRef{member("c2", "b"), member("c1", "a"), member("c1", "a")},
		Queries: []target.QuerySelector{
			{ClusterIDs: []string{"c2", "c1", "c1"}, Version: "v1", Kind: "Pod", Namespaces: []string{"b", "a", "a"},
				Labels: target.LabelSelector{MatchExpressions: []target.LabelRequirement{
					{Key: "k", Operator: target.OpIn, Values: []string{"y", "x", "x"}}, {Key: "a", Operator: target.OpExists}}}},
		},
	}
	b := target.SelectorDefinition{
		Members: []target.ObjectRef{member("c1", "a"), member("c2", "b")},
		Queries: []target.QuerySelector{
			{ClusterIDs: []string{"c1", "c2"}, Version: "v1", Kind: "Pod", Namespaces: []string{"a", "b"},
				Labels: target.LabelSelector{MatchExpressions: []target.LabelRequirement{
					{Key: "a", Operator: target.OpExists}, {Key: "k", Operator: target.OpIn, Values: []string{"x", "y"}}}}},
		},
	}
	if !a.Equal(b) {
		t.Fatal("semantically equal selectors must have equal canonical forms")
	}
	c1 := a.Canonical()
	if !c1.Equal(c1.Canonical()) || len(c1.Members) != 2 {
		t.Fatalf("canonical form is not idempotent: %+v", c1)
	}
	// Канонизация не разделяет память с исходным значением.
	q := validQuery()
	sel := target.SelectorDefinition{Queries: []target.QuerySelector{q}}
	can := sel.Canonical()
	can.Queries[0].Labels.MatchLabels["app"] = "mutated"
	if q.Labels.MatchLabels["app"] != "web" {
		t.Fatal("Canonical shares maps with its input")
	}
}

func TestGroupLifecycleThroughService(t *testing.T) {
	e := newEnv(t, nil)
	ctx := context.Background()
	g := e.group(teamA1, target.SelectorDefinition{Members: []target.ObjectRef{member("t1", "cm")}})
	if g.Revision != 1 || g.State != target.GroupActive || g.Owner != teamA1 {
		t.Fatalf("%+v", g)
	}
	c := g.GroupContent
	c.Name = "renamed"
	u, err := e.svc.UpdateGroup(ctx, user, g.ID, 1, c)
	ok(t, err)
	if u.Revision != 2 || u.Owner != teamA1 || u.Name != "renamed" {
		t.Fatalf("%+v", u)
	}
	_, err = e.svc.UpdateGroup(ctx, user, g.ID, 1, c) // stale writer
	is(t, err, target.ErrStaleRevision)
	_, err = e.svc.UpdateGroup(ctx, user, g.ID, 0, c)
	is(t, err, target.ErrInvalid)

	// Каждая смена semantic-поля — ровно +1: имя, selector, sharing.
	rev := u.Revision
	for i, mod := range []func(c *target.GroupContent){
		func(c *target.GroupContent) { c.Name = "n3" },
		func(c *target.GroupContent) {
			c.Selector = target.SelectorDefinition{Queries: []target.QuerySelector{cmQuery("t1")}}
		},
		func(c *target.GroupContent) { c.Sharing = target.Sharing{SharedWith: []target.OwnerScope{orgA}} },
		func(c *target.GroupContent) { c.Sharing = target.Sharing{} },
	} {
		cc := u.GroupContent
		mod(&cc)
		u, err = e.svc.UpdateGroup(ctx, user, g.ID, rev, cc)
		ok(t, err)
		if u.Revision != rev+1 {
			t.Fatalf("step %d: revision %d, want %d", i, u.Revision, rev+1)
		}
		rev = u.Revision
	}
	d, err := e.svc.DeactivateGroup(ctx, user, g.ID, rev)
	ok(t, err)
	if d.State != target.GroupDeactivated || d.Revision != rev+1 {
		t.Fatalf("%+v", d)
	}
	_, err = e.svc.UpdateGroup(ctx, user, g.ID, d.Revision, c)
	is(t, err, target.ErrDeactivated)
	got, err := e.svc.GetGroup(ctx, user, g.ID)
	ok(t, err)
	if got.State != target.GroupDeactivated {
		t.Fatal("tombstone must stay readable")
	}
}

func TestSharingGrantsVisibilityButNotAdmin(t *testing.T) {
	e := newEnv(t, nil)
	ctx := context.Background()
	g, err := e.svc.CreateGroup(ctx, user, target.CreateGroupInput{Owner: orgA, Content: target.GroupContent{
		Name: "shared", Selector: target.SelectorDefinition{Members: []target.ObjectRef{member("c1", "cm")}},
		Sharing: target.Sharing{SharedWith: []target.OwnerScope{teamA2}},
	}})
	ok(t, err)
	// Получатель видит группу, но менять её не вправе: admin проверяется на ВЛАДЕЛЬЦЕ.
	e.access.Scopes = []target.OwnerScope{teamA2}
	e.access.Admin = map[target.OwnerScope]bool{teamA2: true}
	_, err = e.svc.GetGroup(ctx, user, g.ID)
	ok(t, err)
	_, err = e.svc.UpdateGroup(ctx, user, g.ID, 1, g.GroupContent)
	is(t, err, target.ErrForbidden)
	_, err = e.svc.DeactivateGroup(ctx, user, g.ID, 1)
	is(t, err, target.ErrForbidden)
	// Невидимая группа — NotFound, а не Forbidden.
	e.access.Scopes = []target.OwnerScope{orgB}
	_, err = e.svc.UpdateGroup(ctx, user, g.ID, 1, g.GroupContent)
	is(t, err, target.ErrNotFound)
	// Sharing только внутри своей Organization и не на себя.
	for _, bad := range []target.Sharing{
		{SharedWith: []target.OwnerScope{orgB}}, {SharedWith: []target.OwnerScope{orgA}},
		{SharedWith: []target.OwnerScope{{}}},
	} {
		e.access.Admin = map[target.OwnerScope]bool{orgA: true}
		e.access.Scopes = []target.OwnerScope{orgA}
		_, err = e.svc.CreateGroup(ctx, user, target.CreateGroupInput{Owner: orgA, Content: target.GroupContent{
			Name: "x", Selector: target.SelectorDefinition{Members: []target.ObjectRef{member("c1", "cm")}}, Sharing: bad}})
		is(t, err, target.ErrInvalid)
	}
}

func TestServiceHidesDependencyErrorText(t *testing.T) {
	e := newEnv(t, nil)
	e.access.Down = true
	_, err := e.svc.GetGroup(context.Background(), user, "tg-1")
	is(t, err, target.ErrUnavailable)
	if strings.ContainsAny(err.Error(), "\n") || len(err.Error()) > 80 {
		t.Fatalf("unexpected error text: %q", err.Error())
	}
}

func TestListLimitIsServerBounded(t *testing.T) {
	lim := target.DefaultLimits()
	lim.MaxListPage = 2
	e := newEnv(t, &lim)
	for i := 0; i < 5; i++ {
		e.group(orgA, target.SelectorDefinition{Members: []target.ObjectRef{member("c1", fmt.Sprintf("m%d", i))}})
	}
	page, err := e.svc.ListGroups(context.Background(), user, target.ListOptions{Limit: 1000})
	ok(t, err)
	if len(page.Groups) != 2 || page.NextAfter == "" {
		t.Fatalf("client raised the page size: %d", len(page.Groups))
	}
	_, err = e.svc.ListGroups(context.Background(), user, target.ListOptions{Limit: -1})
	is(t, err, target.ErrInvalid)
}
