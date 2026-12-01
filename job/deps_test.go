// Copyright 2026 Gavin Carothers
// SPDX-License-Identifier: Apache-2.0

package job

import (
	"reflect"
	"testing"
)

func TestStartable(t *testing.T) {
	svc := func(name string, deps ...Dependency) Service {
		return Service{Name: name, Image: "x", DependsOn: deps}
	}
	set := func(names ...string) map[string]bool {
		m := map[string]bool{}
		for _, n := range names {
			m[n] = true
		}
		return m
	}
	type step struct {
		started, healthy map[string]bool
		want             []string
	}
	cases := map[string]struct {
		job     Job
		initial []string
		steps   []step
	}{
		"chain": {
			job: Job{
				Services: []Service{
					svc("a"),
					svc("b", Dependency{"a", ServiceStarted}),
					svc("c", Dependency{"b", ServiceHealthy}),
				},
				DependsOn: []Dependency{{"c", ServiceStarted}},
			},
			initial: []string{"a", "b"},
			steps: []step{
				{set(), set(), []string{"a"}},
				{set("a", "b"), set("b"), []string{"c"}},
				{set("a", "b", "c"), set("b"), []string{MainContainer}},
				{set("a", "b", "c", MainContainer), set("b"), nil},
			},
		},
		"main waits for every service": {
			job: Job{Services: []Service{
				svc("a"),
				svc("b", Dependency{"a", ServiceHealthy}),
			}},
			initial: []string{"a"},
			steps: []step{
				{set("a"), set(), nil},
				{set("a"), set("a"), []string{"b"}},
				{set("a", "b"), set("a"), []string{MainContainer}},
			},
		},
		"no services": {
			job:     Job{},
			initial: []string{MainContainer},
			steps:   []step{{set(), set(), []string{MainContainer}}},
		},
		"independent services in order": {
			job:     Job{Services: []Service{svc("z"), svc("y")}},
			initial: []string{"z", "y", MainContainer},
			steps:   []step{{set(), set(), []string{"z", "y"}}},
		},
	}
	for name, c := range cases {
		if got := c.job.InitialStarts(); !reflect.DeepEqual(got, c.initial) {
			t.Errorf("%s: InitialStarts() = %q, want %q", name, got, c.initial)
		}
		for _, s := range c.steps {
			if got := c.job.Startable(s.started, s.healthy); !reflect.DeepEqual(got, s.want) {
				t.Errorf("%s: Startable(%v, %v) = %q, want %q", name, s.started, s.healthy, got, s.want)
			}
		}
	}
}
