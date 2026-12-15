// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package autonomy

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"reflect"
	"testing"
	"time"
)

func canonBudget(id string, rev uint64, mutate func(*BudgetRule)) BudgetRule {
	owner := OwnerScope{Kind: OwnerOrganization, OrganizationID: "org-1"}
	r := BudgetRule{SchemaVersion: 1, ID: id, Owner: owner, Scope: ScopeRef{Kind: ScopeOrganization, OrganizationID: "org-1"}, Dimension: BudgetRunsPerWindow, Limit: 5, Window: BudgetWindow{Kind: BudgetWindowFixed, Duration: time.Hour}, Revision: rev, PolicyRef: "policy-1", PolicyRevision: 1, Lifecycle: Active}
	if mutate != nil {
		mutate(&r)
	}
	return r
}

func canonWindow(id string, rev uint64, mutate func(*TimeWindowRule)) TimeWindowRule {
	r := TimeWindowRule{SchemaVersion: 1, ID: id, Revision: rev, TimeZone: "UTC", Days: []time.Weekday{time.Monday, time.Tuesday}, StartMinute: 9 * 60, EndMinute: 17 * 60, CrossMidnight: NoCrossMidnight}
	if mutate != nil {
		mutate(&r)
	}
	return r
}

func digestOf(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

// permutations calls fn with every ordering of idx (Heap's algorithm).
func permutations(n int, fn func([]int)) {
	idx := make([]int, n)
	for i := range idx {
		idx[i] = i
	}
	var gen func(k int)
	gen = func(k int) {
		if k == 1 {
			fn(idx)
			return
		}
		gen(k - 1)
		for i := 0; i < k-1; i++ {
			if k%2 == 0 {
				idx[i], idx[k-1] = idx[k-1], idx[i]
			} else {
				idx[0], idx[k-1] = idx[k-1], idx[0]
			}
			gen(k - 1)
		}
	}
	gen(n)
}

func finalBudgets(rules []BudgetRule) Decision {
	return finalize(Decision{Effective: EffectiveConstraints{BudgetRules: append([]BudgetRule(nil), rules...)}})
}

func TestBudgetRuleOrderIsIndependentOfInputOrder(t *testing.T) {
	// Every rule shares ID, Revision and Dimension with at least one other, yet is semantically different.
	rules := []BudgetRule{
		canonBudget("shared", 1, nil),
		canonBudget("shared", 1, func(r *BudgetRule) { r.Limit = 2 }),
		canonBudget("shared", 1, func(r *BudgetRule) { r.Limit = 9 }),
		canonBudget("shared", 1, func(r *BudgetRule) { r.Window.Duration = 2 * time.Hour }),
		canonBudget("shared", 1, func(r *BudgetRule) {
			r.Window = BudgetWindow{Kind: BudgetWindowCalendar, CalendarUnit: BudgetCalendarDay, TimeZone: "Europe/Amsterdam"}
		}),
		canonBudget("shared", 1, func(r *BudgetRule) {
			r.Window = BudgetWindow{Kind: BudgetWindowCalendar, CalendarUnit: BudgetCalendarDay, TimeZone: "America/New_York"}
		}),
		canonBudget("shared", 1, func(r *BudgetRule) { r.Owner = OwnerScope{Kind: OwnerTeam, OrganizationID: "org-1", TeamID: "t1"} }),
		canonBudget("shared", 1, func(r *BudgetRule) { r.Scope.Namespace, r.Scope.Kind = "prod", ScopeNamespace }),
		canonBudget("shared", 1, func(r *BudgetRule) { r.PolicyRef = "policy-2" }),
		canonBudget("shared", 1, func(r *BudgetRule) { r.Provenance.CreatedByID = "alice" }),
		canonBudget("other", 1, nil),
		canonBudget("shared", 2, nil),
	}
	want := finalBudgets(rules)
	if len(want.Effective.BudgetRules) != len(rules) {
		t.Fatalf("finalize dropped or merged rules: %d of %d kept", len(want.Effective.BudgetRules), len(rules))
	}
	wantDigest := digestOf(t, want.Effective)
	// 12! is too many orderings; exhaust all permutations of an 8-rule slice and
	// sample the full set through rotations and reversal.
	check := func(in []BudgetRule) {
		t.Helper()
		got := finalBudgets(in)
		if !reflect.DeepEqual(got.Effective.BudgetRules, want.Effective.BudgetRules) || digestOf(t, got.Effective) != wantDigest {
			t.Fatalf("result depends on input order: %v", in)
		}
	}
	for r := 0; r < len(rules); r++ {
		rot := append(append([]BudgetRule(nil), rules[r:]...), rules[:r]...)
		check(rot)
		rev := make([]BudgetRule, len(rot))
		for i := range rot {
			rev[len(rot)-1-i] = rot[i]
		}
		check(rev)
	}
	permutations(8, func(idx []int) {
		in := make([]BudgetRule, 0, len(rules))
		for _, i := range idx {
			in = append(in, rules[i])
		}
		in = append(in, rules[8:]...)
		check(in)
	})
}

func TestBudgetRuleHistoricalOrderIsPreserved(t *testing.T) {
	in := []BudgetRule{
		canonBudget("b", 1, nil),
		canonBudget("a", 2, nil),
		canonBudget("a", 1, func(r *BudgetRule) { r.Dimension = BudgetActionAttempts }),
		canonBudget("a", 1, nil),
	}
	got := finalBudgets(in).Effective.BudgetRules
	order := []struct {
		id  string
		rev uint64
		dim BudgetDimension
	}{{"a", 1, BudgetActionAttempts}, {"a", 1, BudgetRunsPerWindow}, {"a", 2, BudgetRunsPerWindow}, {"b", 1, BudgetRunsPerWindow}}
	// (ID, Revision, Dimension) decides first, exactly as before, so existing digests are unchanged.
	for i, o := range order {
		if got[i].ID != o.id || got[i].Revision != o.rev || got[i].Dimension != o.dim {
			t.Fatalf("position %d = %s/%d/%s", i, got[i].ID, got[i].Revision, got[i].Dimension)
		}
	}
}

func TestIdenticalBudgetRulesStayIndependentlyEnforced(t *testing.T) {
	r := canonBudget("dup", 1, nil)
	got := finalBudgets([]BudgetRule{r, r}).Effective.BudgetRules
	if len(got) != 2 {
		t.Fatalf("identical rules were collapsed: %d", len(got))
	}
}

func TestTimeWindowSetOrderIsIndependentOfInputOrder(t *testing.T) {
	// Sets share a first element and members share ID/Revision, but differ in zone, days or hours.
	a := canonWindow("w", 1, nil)
	sets := [][]TimeWindowRule{
		{a},
		{a, canonWindow("w", 1, func(r *TimeWindowRule) { r.TimeZone = "Europe/Amsterdam" })},
		{a, canonWindow("w", 1, func(r *TimeWindowRule) { r.TimeZone = "America/New_York" })},
		{canonWindow("w", 1, func(r *TimeWindowRule) { r.TimeZone = "Europe/Amsterdam" })},
		{canonWindow("w", 1, func(r *TimeWindowRule) { r.EndMinute = 18 * 60 })},
		{canonWindow("w", 1, func(r *TimeWindowRule) { r.Days = []time.Weekday{time.Saturday} })},
		{canonWindow("w", 1, func(r *TimeWindowRule) { r.StartMinute, r.EndMinute, r.CrossMidnight = 22*60, 6*60, AllowCrossMidnight })},
		{canonWindow("w", 2, nil), canonWindow("x", 1, nil)},
		{canonWindow("x", 1, nil), canonWindow("w", 2, nil)}, // same members, other member order
		{canonWindow("w", 1, nil), canonWindow("w", 1, func(r *TimeWindowRule) { r.StartMinute = 8 * 60 })},
	}
	clone := func(in [][]TimeWindowRule) [][]TimeWindowRule {
		out := make([][]TimeWindowRule, len(in))
		for i, s := range in {
			out[i] = make([]TimeWindowRule, len(s))
			for j, r := range s {
				r.Days = append([]time.Weekday(nil), r.Days...)
				out[i][j] = r
			}
		}
		return out
	}
	run := func(in [][]TimeWindowRule) Decision {
		return finalize(Decision{Effective: EffectiveConstraints{TimeWindowSets: clone(in)}})
	}
	want := run(sets)
	if len(want.Effective.TimeWindowSets) != len(sets) {
		t.Fatalf("sets dropped or merged: %d of %d", len(want.Effective.TimeWindowSets), len(sets))
	}
	wantDigest := digestOf(t, want.Effective)
	permutations(7, func(idx []int) {
		in := make([][]TimeWindowRule, 0, len(sets))
		for _, k := range idx {
			in = append(in, sets[k])
		}
		in = append(in, sets[7:]...)
		// also reverse each set's members so inner order varies with the outer one
		if idx[0]%2 == 0 {
			in = clone(in)
			for _, s := range in {
				for l, r := 0, len(s)-1; l < r; l, r = l+1, r-1 {
					s[l], s[r] = s[r], s[l]
				}
			}
		}
		got := run(in)
		if !reflect.DeepEqual(got.Effective.TimeWindowSets, want.Effective.TimeWindowSets) || digestOf(t, got.Effective) != wantDigest {
			t.Fatalf("result depends on input order %v", idx)
		}
	})
}

func TestTimeWindowSetRotationsOfFullInputAreEqual(t *testing.T) {
	a := canonWindow("w", 1, nil)
	sets := [][]TimeWindowRule{{a}, {a, canonWindow("w", 1, func(r *TimeWindowRule) { r.TimeZone = "Europe/Amsterdam" })}, {canonWindow("w", 1, func(r *TimeWindowRule) { r.TimeZone = "Europe/Amsterdam" })}, {canonWindow("x", 1, nil), canonWindow("w", 2, nil)}, {canonWindow("w", 2, nil), canonWindow("x", 1, nil)}, {canonWindow("w", 1, func(r *TimeWindowRule) { r.EndMinute = 18 * 60 })}, {canonWindow("w", 1, func(r *TimeWindowRule) { r.Days = []time.Weekday{time.Saturday} })}, {canonWindow("v", 1, nil)}, {canonWindow("v", 1, func(r *TimeWindowRule) { r.TimeZone = "Asia/Tokyo" })}}
	var want string
	for r := 0; r < len(sets); r++ {
		in := append(append([][]TimeWindowRule(nil), sets[r:]...), sets[:r]...)
		got := digestOf(t, finalize(Decision{Effective: EffectiveConstraints{TimeWindowSets: in}}).Effective)
		if r == 0 {
			want = got
		} else if got != want {
			t.Fatalf("rotation %d changed the digest", r)
		}
	}
}

func TestSameRuleIDsInDifferentSetsAreNotMerged(t *testing.T) {
	s1 := []TimeWindowRule{canonWindow("w", 1, nil)}
	s2 := []TimeWindowRule{canonWindow("w", 1, func(r *TimeWindowRule) { r.TimeZone = "Asia/Tokyo" })}
	got := finalize(Decision{Effective: EffectiveConstraints{TimeWindowSets: [][]TimeWindowRule{s1, s2}}}).Effective.TimeWindowSets
	if len(got) != 2 || got[0][0].TimeZone == got[1][0].TimeZone {
		t.Fatalf("sets collapsed: %+v", got)
	}
}

// Every field of the rule types must take part in the canonical key, so a field added
// later cannot silently become an ordering tie.
func TestCanonicalKeysCoverEveryField(t *testing.T) {
	cover := func(name string, base any, key func(any) string) {
		var walk func(path string, v reflect.Value, root reflect.Value)
		walk = func(path string, v reflect.Value, root reflect.Value) {
			switch v.Kind() {
			case reflect.Struct:
				if v.Type() == reflect.TypeOf(time.Time{}) {
					orig := v.Interface().(time.Time)
					v.Set(reflect.ValueOf(orig.Add(time.Hour)))
					if key(root.Interface()) == key(base) {
						t.Errorf("%s.%s (time) not in canonical key", name, path)
					}
					v.Set(reflect.ValueOf(orig.In(time.FixedZone("x", 3600)))) // same instant, other offset
					if key(root.Interface()) == key(base) {
						t.Errorf("%s.%s (time offset) not in canonical key", name, path)
					}
					v.Set(reflect.ValueOf(orig))
					return
				}
				for i := 0; i < v.NumField(); i++ {
					walk(path+"."+v.Type().Field(i).Name, v.Field(i), root)
				}
			case reflect.Slice:
				if v.Len() == 0 {
					orig := v.Interface()
					v.Set(reflect.Append(v, reflect.Zero(v.Type().Elem())))
					if key(root.Interface()) == key(base) {
						t.Errorf("%s.%s (slice) not in canonical key", name, path)
					}
					v.Set(reflect.ValueOf(orig))
					return
				}
				orig := reflect.ValueOf(v.Interface())
				cp := reflect.MakeSlice(v.Type(), v.Len(), v.Len())
				reflect.Copy(cp, orig)
				v.Set(cp)
				for i := 0; i < v.Len(); i++ {
					walk(path+"[]", v.Index(i), root)
				}
				v.Set(orig)
			default:
				orig := reflect.New(v.Type()).Elem()
				orig.Set(v)
				switch v.Kind() {
				case reflect.String:
					v.SetString(v.String() + "~")
				case reflect.Bool:
					v.SetBool(!v.Bool())
				case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
					v.SetInt(v.Int() + 7)
				case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
					v.SetUint(v.Uint() + 7)
				default:
					t.Fatalf("%s.%s: unhandled kind %s", name, path, v.Kind())
				}
				if key(root.Interface()) == key(base) {
					t.Errorf("%s.%s is not part of the canonical key", name, path)
				}
				v.Set(orig)
			}
		}
		root := reflect.New(reflect.TypeOf(base)).Elem()
		root.Set(reflect.ValueOf(base))
		walk("", root, root)
	}
	budget := canonBudget("id", 1, func(r *BudgetRule) { r.Provenance.CreatedAt = time.Unix(1_700_000_000, 0).UTC() })
	cover("BudgetRule", budget, func(v any) string { return canonicalBudgetRule(v.(BudgetRule)) })
	cover("TimeWindowRule", canonWindow("id", 1, nil), func(v any) string { return canonicalTimeWindowRule(v.(TimeWindowRule)) })
}

func TestCanonicalEncodingIsBoundarySafe(t *testing.T) {
	a := canonBudget("ab", 1, func(r *BudgetRule) { r.PolicyRef = "c" })
	b := canonBudget("a", 1, func(r *BudgetRule) { r.PolicyRef = "bc" })
	if canonicalBudgetRule(a) == canonicalBudgetRule(b) {
		t.Fatal("field boundary shift collided")
	}
	first, second := canonBudget("x", 1, nil), canonBudget("x", 1, nil)
	if canonicalBudgetRule(first) != canonicalBudgetRule(second) {
		t.Fatal("equal rules encode differently")
	}
}
