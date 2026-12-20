//go:build windows

package main

import (
	"bytes"
	"encoding/json"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/moby/moby/api/types/events"

	"github.com/quasidock/runwhp/internal/dockerapi"
)

// docker29 is what Docker 29.10.2 printed for the command cmd, as S1 of
// iteration 54 captured it in testdata/docker29/file.
func docker29(t *testing.T, file, cmd string) string {
	t.Helper()
	b, err := os.ReadFile("testdata/docker29/" + file)
	if err != nil {
		t.Fatal(err)
	}
	s := strings.ReplaceAll(string(b), "\r\n", "\n")
	_, after, ok := strings.Cut(s, "$ "+cmd+"\n")
	if !ok {
		t.Fatalf("%s has no %q", file, cmd)
	}
	out, _, _ := strings.Cut(after, "[exit ")
	return out
}

// TestWriteInfo prints Docker's own info as docker info printed it: runwhp
// lists no CLI plugins, so the client's end at Debug Mode.
func TestWriteInfo(t *testing.T) {
	var v infoView
	if err := json.Unmarshal([]byte(docker29(t, "b-info.txt", "docker info --format json")), &v); err != nil {
		t.Fatal(err)
	}
	var out, stderr bytes.Buffer
	writeInfo(&out, &stderr, v)
	want := docker29(t, "b-info.txt", "docker info")
	head, server, _ := strings.Cut(want, "\nServer:\n")
	head = strings.Join(strings.Split(head, "\n")[:4], "\n") + "\n"
	if got := out.String(); got != head+"\nServer:\n"+server {
		t.Errorf("info:\n%s\nwant\n%s", got, head+"\nServer:\n"+server)
	}
	if stderr.Len() != 0 {
		t.Errorf("warnings: %q", stderr.String())
	}

	v.Warnings = []string{"WARNING: one", "WARNING: two"}
	stderr.Reset()
	writeInfo(&out, &stderr, v)
	if stderr.String() != "WARNING: one\nWARNING: two\n" {
		t.Errorf("warnings: %q", stderr.String())
	}

	for format, want := range map[string]string{
		"{{.ServerVersion}} {{.Driver}} {{json .Plugins}}": docker29(t, "b-info.txt", "docker info --format {{.ServerVersion}} {{.Driver}} {{json .Plugins}}"),
		"{{.NCPU}}": docker29(t, "b-info.txt", "docker system info --format {{.NCPU}}"),
	} {
		out.Reset()
		if err := writeTemplate(&out, format, v); err != nil || out.String() != want {
			t.Errorf("%s: %v, %q, want %q", format, err, out.String(), want)
		}
	}
	err := writeTemplate(&out, "{{", v)
	if _, ok := err.(formatError); !ok || err.Error() != "template parsing error: template: :1: unclosed action" {
		t.Errorf("{{: %T %v", err, err)
	}
	if exitWith(err) != 64 {
		t.Error("a format that does not parse does not exit 64")
	}
}

func TestWriteVersion(t *testing.T) {
	var v versionView
	if err := json.Unmarshal([]byte(docker29(t, "b-info.txt", "docker version --format json")), &v); err != nil {
		t.Fatal(err)
	}
	for format, cmd := range map[string]string{
		"": "docker version",
		"{{.Server.Version}} {{.Client.Version}} {{.Client.APIVersion}}": "docker version --format {{.Server.Version}} {{.Client.Version}} {{.Client.APIVersion}}",
	} {
		var out bytes.Buffer
		if err := writeVersion(&out, format, v); err != nil {
			t.Fatal(err)
		}
		if want := docker29(t, "b-info.txt", cmd); out.String() != want {
			t.Errorf("%q:\n%s\nwant\n%s", format, out.String(), want)
		}
	}

	// runwhp's own: the API version it serves, not downgraded.
	c := newClientVersion(true)
	if c.Platform.Name != "runwhp" || c.APIVersion != dockerapi.APIVersion || c.APIVersion != c.DefaultAPIVersion || c.Os != "windows" {
		t.Errorf("client %+v", c)
	}
	if c := newClientVersion(false); c.APIVersion != "" {
		t.Errorf("info's client has an API version: %+v", c)
	}
	var out bytes.Buffer
	if err := writeVersion(&out, "{{.Nope", v); exitWith(err) != 64 || !strings.HasPrefix(err.Error(), "template parsing error: ") {
		t.Errorf("bad format: %v", err)
	}
}

// TestEventWriter prints Docker's events as docker events printed them.
func TestEventWriter(t *testing.T) {
	local := time.Local
	time.Local = time.FixedZone("", 7*3600)
	defer func() { time.Local = local }()

	jsonOut := docker29(t, "b-ev.txt", "docker events --since 1797597358 --until 1797597359 --filter label=i54 --format json")
	var ms []events.Message
	for _, line := range strings.Split(strings.TrimSpace(jsonOut), "\n") {
		var m events.Message
		if err := json.Unmarshal([]byte(line), &m); err != nil {
			t.Fatal(err)
		}
		ms = append(ms, m)
	}
	run := func(format string, f dockerapi.EventFilter) string {
		t.Helper()
		var out bytes.Buffer
		write, err := eventWriter(&out, format)
		if err != nil {
			t.Fatal(err)
		}
		for _, m := range ms {
			if f.Match(m) {
				if err := write(m); err != nil {
					t.Fatal(err)
				}
			}
		}
		return out.String()
	}
	for _, c := range []struct {
		format string
		filter dockerapi.EventFilter
		cmd    string
	}{
		{"", nil, "docker events --since 1797597358 --until 1797597359 --filter label=i54"},
		{"", dockerapi.EventFilter{"event": {"start"}}, "docker events --since 1797597358 --until 1797597359 --filter label=i54 --filter event=start"},
		{"json", nil, "docker events --since 1797597358 --until 1797597359 --filter label=i54 --format json"},
		{"{{.Action}}", dockerapi.EventFilter{"type": {"container"}}, "docker system events --since 1797597358 --until 1797597359 --filter label=i54 --filter type=container --format {{.Action}}"},
	} {
		if got, want := run(c.format, c.filter), docker29(t, "b-ev.txt", c.cmd); got != want {
			t.Errorf("%q %v:\n%s\nwant\n%s", c.format, c.filter, got, want)
		}
	}

	format := "{{.Type}} {{.Action}} {{.Actor.Attributes.name}} {{.Status}} {{.ID}} {{.From}} {{.Scope}} {{.TimeNano}}"
	_, err := eventWriter(&bytes.Buffer{}, format)
	want := strings.TrimSpace(docker29(t, "b-ev.txt", "docker events --since 1797597358 --until 1797597359 --filter label=i54 --format "+format))
	if err == nil || err.Error() != want || exitWith(err) != 64 {
		t.Errorf("format error %v, want %s", err, want)
	}
}

func TestSecurityOption(t *testing.T) {
	name, opts := securityOption("name=seccomp,profile=builtin")
	if name != "seccomp" || len(opts) != 1 || opts[0] != [2]string{"profile", "builtin"} {
		t.Errorf("%q %q", name, opts)
	}
	if name, opts := securityOption("name=vm"); name != "vm" || len(opts) != 0 {
		t.Errorf("%q %q", name, opts)
	}
}
