//go:build windows && compose

package main

import (
	"reflect"
	"testing"

	"github.com/compose-spec/compose-go/v2/types"
)

func TestRestartDependents(t *testing.T) {
	p := &types.Project{Services: types.Services{
		"db":    {Name: "db"},
		"web":   {Name: "web", WorkloadSpec: types.WorkloadSpec{DependsOn: types.DependsOnConfig{"db": {Condition: types.ServiceConditionStarted, Restart: true}}}},
		"api":   {Name: "api", WorkloadSpec: types.WorkloadSpec{DependsOn: types.DependsOnConfig{"db": {Condition: types.ServiceConditionHealthy, Restart: true}, "web": {}}}},
		"side":  {Name: "side", WorkloadSpec: types.WorkloadSpec{DependsOn: types.DependsOnConfig{"db": {Condition: types.ServiceConditionStarted}}}},
		"proxy": {Name: "proxy", WorkloadSpec: types.WorkloadSpec{DependsOn: types.DependsOnConfig{"web": {Restart: true}}}},
	}}
	for name, want := range map[string][]string{
		"db":    {"api", "web"}, // not side, without restart: true; not proxy, which depends on web
		"web":   {"proxy"},
		"proxy": nil,
	} {
		if got := restartDependents(p, name); !reflect.DeepEqual(got, want) {
			t.Errorf("%s: %v, want %v", name, got, want)
		}
	}
}
