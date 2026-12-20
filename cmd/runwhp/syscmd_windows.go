//go:build windows

package main

import (
	"fmt"
	"io"
	"maps"
	"os"
	"runtime"
	"slices"
	"strings"
	"text/tabwriter"
	"text/template"
	"time"

	"github.com/docker/cli/templates"
	"github.com/docker/go-units"
	"github.com/moby/moby/api/types/events"
	"github.com/moby/moby/api/types/system"

	"github.com/quasidock/runwhp/internal/container"
	"github.com/quasidock/runwhp/internal/dockerapi"
)

// clientPlatform names runwhp where Docker's CLI names its edition.
var clientPlatform = &platformInfo{"runwhp"}

type platformInfo struct {
	Name string `json:"Name,omitempty"`
}

// clientVersion is runwhp as docker version's Client describes the CLI,
// with docker/cli's JSON names.
type clientVersion struct {
	Platform          *platformInfo `json:"Platform,omitempty"`
	Version           string        `json:"Version,omitempty"`
	APIVersion        string        `json:"ApiVersion,omitempty"`
	DefaultAPIVersion string        `json:"DefaultAPIVersion,omitempty"`
	GitCommit         string        `json:"GitCommit,omitempty"`
	GoVersion         string        `json:"GoVersion,omitempty"`
	Os                string        `json:"Os,omitempty"`
	Arch              string        `json:"Arch,omitempty"`
	BuildTime         string        `json:"BuildTime,omitempty"`
	Context           string        `json:"Context"`
}

// newClientVersion is runwhp as a client; info leaves out the API
// version, as docker info does, having asked no daemon for it.
func newClientVersion(api bool) clientVersion {
	v := clientVersion{Platform: clientPlatform, Version: versionString(), DefaultAPIVersion: dockerapi.APIVersion,
		GitCommit: gitCommit(), GoVersion: runtime.Version(), Os: "windows", Arch: "amd64",
		BuildTime: ansicTime(buildTime()), Context: "default"}
	if api {
		v.APIVersion = dockerapi.APIVersion
	}
	return v
}

// clientInfo is runwhp as docker info's ClientInfo describes the CLI.
type clientInfo struct {
	Debug bool
	clientVersion
	Plugins  []any
	Warnings []string
}

// infoView is what info prints and its templates see: the Engine API's
// info, and runwhp as its client.
type infoView struct {
	system.Info
	ClientInfo *clientInfo `json:",omitempty"`
}

const infoUsage = `Usage: runwhp info [-f FORMAT]

Describe runwhp and its store as Docker's info describes Docker: the
containers and images, the kernel guests boot, the host's processors and
the memory guests may take. -f takes json or a Go template, with Docker's
fields and functions. Also: runwhp system info.
`

func cmdInfo(args []string, stdout io.Writer) int {
	fs := newFlags("info", infoUsage)
	var format string
	fs.StringVar(&format, "f", "", "")
	fs.StringVar(&format, "format", "", "")
	if parseFlags(fs, args) != nil || fs.NArg() > 0 {
		fs.Usage()
		return 2
	}
	root, err := storeRoot()
	if err != nil {
		errorf("%v", err)
		return 1
	}
	v := infoView{Info: systemInfo(root, 0), ClientInfo: &clientInfo{clientVersion: newClientVersion(false), Plugins: []any{}}}
	if format != "" {
		return exitWith(writeTemplate(stdout, format, v))
	}
	writeInfo(stdout, os.Stderr, v)
	return 0
}

// formatError is a format that does not parse: Docker's CLI exits 64
// for it, before anything is printed.
type formatError struct{ msg string }

func (e formatError) Error() string { return e.msg }

// exitWith prints err, if any, and gives the exit code Docker's CLI gives
// for it.
func exitWith(err error) int {
	if err == nil {
		return 0
	}
	errorf("%v", err)
	if _, ok := err.(formatError); ok {
		return 64
	}
	return 1
}

// writeTemplate runs format, json or a Go template, on data, as Docker's
// info does.
func writeTemplate(w io.Writer, format string, data any) error {
	if format == "json" {
		format = "{{json .}}"
	}
	tmpl, err := templates.Parse(format)
	if err != nil {
		return formatError{"template parsing error: " + err.Error()}
	}
	err = tmpl.Execute(w, data)
	io.WriteString(w, "\n")
	return err
}

// writeInfo prints v as docker info prints Docker's, line for line as
// docker/cli 29's prettyPrintInfo, warnings to stderr.
func writeInfo(w, stderr io.Writer, v infoView) {
	ln := func(a ...any) { fmt.Fprintln(w, a...) }
	nonEmpty := func(label, value string) {
		if value != "" {
			fmt.Fprintln(w, label, value)
		}
	}
	c := v.ClientInfo
	ln("Client:", c.Platform.Name)
	nonEmpty(" Version:   ", c.Version)
	ln(" Context:   ", c.Context)
	ln(" Debug Mode:", c.Debug)
	ln()

	i := v.Info
	ln("Server:")
	ln(" Containers:", i.Containers)
	ln("  Running:", i.ContainersRunning)
	ln("  Paused:", i.ContainersPaused)
	ln("  Stopped:", i.ContainersStopped)
	ln(" Images:", i.Images)
	nonEmpty(" Server Version:", i.ServerVersion)
	nonEmpty(" Storage Driver:", i.Driver)
	for _, pair := range i.DriverStatus {
		fmt.Fprintf(w, "  %s: %s\n", pair[0], pair[1])
	}
	for _, pair := range i.SystemStatus {
		fmt.Fprintf(w, " %s: %s\n", pair[0], pair[1])
	}
	nonEmpty(" Logging Driver:", i.LoggingDriver)
	nonEmpty(" Cgroup Driver:", i.CgroupDriver)
	nonEmpty(" Cgroup Version:", i.CgroupVersion)
	ln(" Plugins:")
	ln("  Volume:", strings.Join(i.Plugins.Volume, " "))
	ln("  Network:", strings.Join(i.Plugins.Network, " "))
	if len(i.Plugins.Authorization) != 0 {
		ln("  Authorization:", strings.Join(i.Plugins.Authorization, " "))
	}
	ln("  Log:", strings.Join(i.Plugins.Log, " "))
	if len(i.CDISpecDirs) > 0 {
		ln(" CDI spec directories:")
		for _, d := range i.CDISpecDirs {
			fmt.Fprintf(w, "  %s\n", d)
		}
	}
	for n, d := range i.DiscoveredDevices {
		if n == 0 {
			ln(" Discovered Devices:")
		}
		fmt.Fprintf(w, "  %s: %s\n", d.Source, d.ID)
	}
	ln(" Swarm:", i.Swarm.LocalNodeState)
	if len(i.Runtimes) > 0 {
		ln(" Runtimes:", strings.Join(slices.Sorted(maps.Keys(i.Runtimes)), " "))
		ln(" Default Runtime:", i.DefaultRuntime)
	}
	if i.OSType == "linux" {
		ln(" Init Binary:", i.InitBinary)
		ln(" containerd version:", i.ContainerdCommit.ID)
		ln(" runc version:", i.RuncCommit.ID)
		ln(" init version:", i.InitCommit.ID)
		if len(i.SecurityOptions) > 0 {
			ln(" Security Options:")
			for _, o := range i.SecurityOptions {
				name, opts := securityOption(o)
				ln("  " + name)
				for _, kv := range opts {
					if kv[0] == "profile" {
						ln("   Profile:", kv[1])
					}
				}
			}
		}
	}
	nonEmpty(" Kernel Version:", i.KernelVersion)
	nonEmpty(" Operating System:", i.OperatingSystem)
	nonEmpty(" OSType:", i.OSType)
	nonEmpty(" Architecture:", i.Architecture)
	ln(" CPUs:", i.NCPU)
	ln(" Total Memory:", units.BytesSize(float64(i.MemTotal)))
	nonEmpty(" Name:", i.Name)
	nonEmpty(" ID:", i.ID)
	ln(" Docker Root Dir:", i.DockerRootDir)
	ln(" Debug Mode:", i.Debug)
	if i.Debug {
		ln("  File Descriptors:", i.NFd)
		ln("  Goroutines:", i.NGoroutines)
		ln("  System Time:", i.SystemTime)
		ln("  EventsListeners:", i.NEventsListener)
	}
	nonEmpty(" HTTP Proxy:", i.HTTPProxy)
	nonEmpty(" HTTPS Proxy:", i.HTTPSProxy)
	nonEmpty(" No Proxy:", i.NoProxy)
	if len(i.Labels) > 0 {
		ln(" Labels:")
		for _, l := range i.Labels {
			ln("  " + l)
		}
	}
	ln(" Experimental:", i.ExperimentalBuild)
	if r := i.RegistryConfig; r != nil && (len(r.InsecureRegistryCIDRs) > 0 || len(r.IndexConfigs) > 0) {
		ln(" Insecure Registries:")
		for _, ic := range r.IndexConfigs {
			if !ic.Secure {
				ln("  " + ic.Name)
			}
		}
		for _, cidr := range r.InsecureRegistryCIDRs {
			fmt.Fprintf(w, "  %s\n", cidr)
		}
	}
	if r := i.RegistryConfig; r != nil && len(r.Mirrors) > 0 {
		ln(" Registry Mirrors:")
		for _, m := range r.Mirrors {
			ln("  " + m)
		}
	}
	ln(" Live Restore Enabled:", i.LiveRestoreEnabled)
	if i.ProductLicense != "" {
		ln(" Product License:", i.ProductLicense)
	}
	if len(i.DefaultAddressPools) > 0 {
		ln(" Default Address Pools:")
		for _, p := range i.DefaultAddressPools {
			fmt.Fprintf(w, "   Base: %s, Size: %d\n", p.Base, p.Size)
		}
	}
	if f := i.FirewallBackend; f != nil {
		ln(" Firewall Backend:", f.Driver)
		for _, kv := range f.Info {
			fmt.Fprintf(w, "  %s: %s\n", kv[0], kv[1])
		}
	}
	ln()
	for _, warn := range i.Warnings {
		fmt.Fprintln(stderr, warn)
	}
}

// securityOption splits an Engine API security option, name=NAME,K=V...,
// into its name and options, as docker info lists them.
func securityOption(o string) (string, [][2]string) {
	var name string
	var opts [][2]string
	for _, part := range strings.Split(o, ",") {
		k, v, _ := strings.Cut(part, "=")
		if k == "name" {
			name = v
		} else if k != "" {
			opts = append(opts, [2]string{k, v})
		}
	}
	return name, opts
}

// versionView is what version prints and its templates see.
type versionView struct {
	Client clientVersion
	Server *system.VersionResponse
}

const versionUsage = `Usage: runwhp version [-f FORMAT]

Print runwhp's version as Docker's version prints Docker's: runwhp as the
client, and as the server the Engine it stands for, with runwhp itself as
a component. -f takes json or a Go template.
`

func cmdVersion(args []string, stdout io.Writer) int {
	fs := newFlags("version", versionUsage)
	var format string
	fs.StringVar(&format, "f", "", "")
	fs.StringVar(&format, "format", "", "")
	if parseFlags(fs, args) != nil || fs.NArg() > 0 {
		fs.Usage()
		return 2
	}
	server := systemVersion()
	v := versionView{Client: newClientVersion(true), Server: &server}
	return exitWith(writeVersion(stdout, format, v))
}

// versionTemplate is docker/cli 29's default version template.
const versionTemplate = `{{with .Client -}}
Client:{{if ne .Platform nil}}{{if ne .Platform.Name ""}} {{.Platform.Name}}{{end}}{{end}}
 Version:	{{.Version}}
 API version:	{{.APIVersion}}{{if ne .APIVersion .DefaultAPIVersion}} (downgraded from {{.DefaultAPIVersion}}){{end}}
 Go version:	{{.GoVersion}}
 Git commit:	{{.GitCommit}}
 Built:	{{.BuildTime}}
 OS/Arch:	{{.Os}}/{{.Arch}}
 Context:	{{.Context}}
{{- end}}

{{- if ne .Server nil}}{{with .Server}}

Server:{{if ne .Platform.Name ""}} {{.Platform.Name}}{{end}}
 {{- range $component := .Components}}
 {{$component.Name}}:
  {{- if eq $component.Name "Engine" }}
  Version:	{{.Version}}
  API version:	{{index .Details "ApiVersion"}} (minimum version {{index .Details "MinAPIVersion"}})
  Go version:	{{index .Details "GoVersion"}}
  Git commit:	{{index .Details "GitCommit"}}
  Built:	{{index .Details "BuildTime"}}
  OS/Arch:	{{index .Details "Os"}}/{{index .Details "Arch"}}
  Experimental:	{{index .Details "Experimental"}}
  {{- else }}
  Version:	{{$component.Version}}
  {{- $detailsOrder := getDetailsOrder $component}}
  {{- range $key := $detailsOrder}}
  {{$key}}:	{{index $component.Details $key}}
   {{- end}}
  {{- end}}
 {{- end}}
 {{- end}}{{- end}}`

// writeVersion prints v as docker version does: its template, or the
// one format gives, through its tabwriter.
func writeVersion(w io.Writer, format string, v versionView) error {
	switch format {
	case "":
		format = versionTemplate
	case "json":
		format = "{{json .}}"
	}
	tmpl, err := templates.New("version").Funcs(template.FuncMap{"getDetailsOrder": func(c system.ComponentVersion) []string {
		return slices.Sorted(maps.Keys(c.Details))
	}}).Parse(format)
	if err != nil {
		return formatError{"template parsing error: " + err.Error()}
	}
	tw := tabwriter.NewWriter(w, 20, 1, 1, ' ', 0)
	err = tmpl.Execute(tw, v)
	tw.Write([]byte("\n"))
	tw.Flush()
	return err
}

const eventsUsage = `Usage: runwhp events [--since TIME] [--until TIME] [-f FILTER]... [--format FORMAT]

Print what happens to containers as it happens, as Docker's events does:
create, start, die, pause, unpause, rename, health_status and destroy.
runwhp finds them by looking at the store, five times a second; it has no
image, network or volume events, and a change undone between two looks,
a pause and its unpause, is missed.

      --since TIME   first print what containers' states show happened
                     since TIME: a date, Unix seconds, or a duration back
      --until TIME   stop at TIME
  -f, --filter K=V   print only events that match, as Docker's: type,
                     event, container, image, label, scope
      --format FMT   json (an object a line) or a Go template, with
                     Docker's fields and functions
`

// eventsPoll is how often events, and compose events, look at the store:
// often enough that an event shows within 300 ms, and no more, as each
// look reads every container and tries the running ones' locks. A change
// undone within a look, a pause and its unpause, is missed.
const eventsPoll = 200 * time.Millisecond

func cmdEvents(args []string, stdout io.Writer) int {
	fs := newFlags("events", eventsUsage)
	var sinceArg, untilArg, format string
	var filterArgs listFlag
	fs.StringVar(&sinceArg, "since", "", "")
	fs.StringVar(&untilArg, "until", "", "")
	fs.Var(&filterArgs, "f", "")
	fs.Var(&filterArgs, "filter", "")
	fs.StringVar(&format, "format", "", "")
	if parseFlags(fs, args) != nil || fs.NArg() > 0 {
		fs.Usage()
		return 2
	}
	// As Docker's daemon does, keys it does not know filter nothing.
	f := dockerapi.EventFilter{}
	for _, a := range filterArgs {
		k, v, ok := strings.Cut(a, "=")
		if !ok {
			errorf("bad format of filter (expected name=value)")
			return 1
		}
		k = strings.ToLower(strings.TrimSpace(k))
		f[k] = append(f[k], v)
	}
	write, err := eventWriter(stdout, format)
	if err != nil {
		return exitWith(err)
	}
	now := time.Now()
	since, err := parseLogTime(sinceArg, now)
	if err != nil {
		errorf("%v", err)
		return 1
	}
	until, err := parseLogTime(untilArg, now)
	if err != nil {
		errorf("%v", err)
		return 1
	}
	store, ok := openContainers()
	if !ok {
		return 1
	}
	ctx, stop := interruptible()
	defer stop()
	// Without --since, what the store shows now has happened already;
	// with it, an empty start replays each container's create, start and
	// die at the times its state gives them.
	var prev map[string]dockerapi.ContainerSnap
	if since.IsZero() {
		if prev, err = storeSnaps(store, nil); err != nil {
			errorf("%v", err)
			return 1
		}
	}
	for {
		cur, err := storeSnaps(store, prev)
		if err != nil {
			errorf("%v", err)
			return 1
		}
		now := time.Now()
		for _, m := range dockerapi.ContainerEvents(prev, cur, now) {
			t := time.Unix(0, m.TimeNano)
			if !since.IsZero() && t.Before(since) || !until.IsZero() && t.After(until) || !f.Match(m) {
				continue
			}
			if err := write(m); err != nil {
				errorf("%v", err)
				return 1
			}
		}
		prev = cur
		if !until.IsZero() && !now.Before(until) {
			return 0
		}
		wait := eventsPoll
		if !until.IsZero() {
			wait = min(wait, time.Until(until))
		}
		select {
		case <-ctx.Done():
			return 130
		case <-time.After(wait):
		}
	}
}

// storeSnaps are the store's containers as the event watcher remembers
// them, having seen prev last; the Engine API's builder is not among them.
func storeSnaps(store *container.Store, prev map[string]dockerapi.ContainerSnap) (map[string]dockerapi.ContainerSnap, error) {
	cs, err := store.List()
	if err != nil {
		return nil, err
	}
	cur := make(map[string]dockerapi.ContainerSnap, len(cs))
	for _, c := range cs {
		if isBuilder(c) {
			continue
		}
		if s, ok := watchedSnap(prev, c); ok {
			cur[c.ID] = s
		}
	}
	return cur, nil
}

// eventWriter writes an event as Docker's events does for format: a line
// of its time, type, action, actor and attributes, or a template, json
// among them. A template is tried on an empty event first, as Docker's
// CLI does, so a field that is not there fails before any event.
func eventWriter(w io.Writer, format string) (func(events.Message) error, error) {
	switch format {
	case "":
		return func(m events.Message) error {
			_, err := io.WriteString(w, eventLine(m))
			return err
		}, nil
	case "json":
		format = "{{json .}}"
	}
	tmpl, err := templates.Parse(format)
	if err == nil {
		err = tmpl.Execute(io.Discard, &events.Message{})
	}
	if err != nil {
		return nil, formatError{"Error parsing format: " + err.Error()}
	}
	return func(m events.Message) error {
		if err := tmpl.Execute(w, m); err != nil {
			return err
		}
		_, err := io.WriteString(w, "\n")
		return err
	}, nil
}

// eventLine is m as docker events prints it.
func eventLine(m events.Message) string {
	var b strings.Builder
	if m.TimeNano != 0 {
		b.WriteString(time.Unix(0, m.TimeNano).Format("2006-01-02T15:04:05.000000000Z07:00") + " ")
	} else if m.Time != 0 {
		b.WriteString(time.Unix(m.Time, 0).Format("2006-01-02T15:04:05.000000000Z07:00") + " ")
	}
	fmt.Fprintf(&b, "%s %s %s", m.Type, m.Action, m.Actor.ID)
	if attrs := m.Actor.Attributes; len(attrs) > 0 {
		kv := make([]string, 0, len(attrs))
		for _, k := range slices.Sorted(maps.Keys(attrs)) {
			kv = append(kv, k+"="+attrs[k])
		}
		b.WriteString(" (" + strings.Join(kv, ", ") + ")")
	}
	b.WriteString("\n")
	return b.String()
}
