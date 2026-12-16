//go:build windows && compose

package main

import (
	"reflect"
	"testing"

	"github.com/compose-spec/compose-go/v2/types"

	"github.com/quasidock/runwhp/internal/container"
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

func TestCreatesFirst(t *testing.T) {
	ports := &container.Config{Networks: []container.Attachment{{Network: "n1", Name: "front"}}}
	for _, tc := range []struct {
		why  string
		s    types.ServiceConfig
		old  *container.Config
		want bool
	}{
		{"ports alone", types.ServiceConfig{}, ports, true},
		{"a volume", types.ServiceConfig{}, &container.Config{Volumes: []container.Volume{{Name: "data"}}}, false},
		{"its own address", types.ServiceConfig{}, &container.Config{Networks: []container.Attachment{{Network: "n1", IPv4: "172.30.0.9"}}}, false},
		{"its own IPv6 address", types.ServiceConfig{}, &container.Config{Networks: []container.Attachment{{Network: "n1", IPv6: "fd5e::9"}}}, false},
		{"in a service's network", types.ServiceConfig{ContainerSpec: types.ContainerSpec{NetworkMode: "service:db"}}, ports, false},
		{"in a container's network", types.ServiceConfig{ContainerSpec: types.ContainerSpec{NetworkMode: "container:abc"}}, ports, false},
		{"host network mode is no member", types.ServiceConfig{ContainerSpec: types.ContainerSpec{NetworkMode: "bridge"}}, ports, true},
	} {
		if got := createsFirst(tc.s, tc.old); got != tc.want {
			t.Errorf("%s: %v", tc.why, got)
		}
	}
}
