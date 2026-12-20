package dockerfmt

import (
	"cmp"
	"fmt"
	"net"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/distribution/reference"
	"github.com/docker/go-units"
	dcontainer "github.com/moby/moby/api/types/container"
)

// ContainerTable is ps's table, and ContainerTableSize ps -s's.
const (
	ContainerTable     = "table {{.ID}}\t{{.Image}}\t{{.Command}}\t{{.RunningFor}}\t{{.Status}}\t{{.Ports}}\t{{.Names}}"
	ContainerTableSize = ContainerTable + "\t{{.Size}}"
)

// ContainerHeader titles a ContainerContext's columns.
var ContainerHeader = Header{
	"ID": "CONTAINER ID", "Names": "NAMES", "Image": "IMAGE", "Command": "COMMAND",
	"CreatedAt": "CREATED AT", "RunningFor": "CREATED", "Ports": "PORTS", "State": "STATE",
	"Status": "STATUS", "Size": "SIZE", "Labels": "LABELS", "Mounts": "MOUNTS",
	"LocalVolumes": "LOCAL VOLUMES", "Networks": "NETWORKS", "Platform": "PLATFORM",
	"HealthStatus": "HEALTH STATUS",
}

// ContainerContext is a container as ps lists it.
type ContainerContext struct {
	C     dcontainer.Summary
	Trunc bool
	// Now is the time RunningFor counts from.
	Now time.Time
}

func (c *ContainerContext) MarshalJSON() ([]byte, error) { return MarshalJSON(c) }

func (c *ContainerContext) ID() string {
	if c.Trunc {
		return TruncateID(c.C.ID)
	}
	return c.C.ID
}

// Names are the container's names, or, truncated, its first that is no
// link's.
func (c *ContainerContext) Names() string {
	var b strings.Builder
	for i, n := range c.C.Names {
		name := strings.TrimPrefix(n, "/")
		if c.Trunc {
			if !strings.Contains(name, "/") {
				return name
			}
			continue
		}
		if i > 0 {
			b.WriteByte(',')
		}
		b.WriteString(name)
	}
	return b.String()
}

// Image is the image as the container was made from it; truncated, its
// familiar name, without a digest.
func (c *ContainerContext) Image() string {
	if c.C.Image == "" {
		return "<no image>"
	}
	if !c.Trunc {
		return c.C.Image
	}
	if t := TruncateID(c.C.ImageID); t == TruncateID(c.C.Image) {
		return t
	}
	ref, err := reference.ParseNormalizedNamed(c.C.Image)
	if err != nil {
		return c.C.Image
	}
	if _, ok := ref.(reference.Digested); ok {
		var tag string
		if t, ok := ref.(reference.Tagged); ok {
			tag = t.Tag()
		}
		ref = reference.TrimNamed(ref)
		if tag != "" {
			if out, err := reference.WithTag(ref, tag); err == nil {
				ref = out
			}
		}
	}
	return reference.FamiliarString(ref)
}

func (c *ContainerContext) Command() string {
	command := c.C.Command
	if c.Trunc {
		command = Ellipsis(command, 20)
	}
	return strconv.Quote(command)
}

func (c *ContainerContext) CreatedAt() string { return time.Unix(c.C.Created, 0).String() }

func (c *ContainerContext) RunningFor() string {
	return units.HumanDuration(cmp.Or(c.Now, time.Now()).UTC().Sub(time.Unix(c.C.Created, 0))) + " ago"
}

// Platform is the image's platform, which runwhp's list does not give.
func (c *ContainerContext) Platform() any {
	if d := c.C.ImageManifestDescriptor; d != nil && d.Platform != nil {
		return d.Platform
	}
	return nil
}

func (c *ContainerContext) Ports() string { return DisplayablePorts(c.C.Ports) }

func (c *ContainerContext) State() string  { return string(c.C.State) }
func (c *ContainerContext) Status() string { return c.C.Status }

func (c *ContainerContext) Size() string {
	srw := units.HumanSizeWithPrecision(float64(c.C.SizeRw), 3)
	if c.C.SizeRootFs > 0 {
		return fmt.Sprintf("%s (virtual %s)", srw, units.HumanSizeWithPrecision(float64(c.C.SizeRootFs), 3))
	}
	return srw
}

func (c *ContainerContext) Labels() string { return joinLabels(c.C.Labels) }

func (c *ContainerContext) Label(name string) string { return c.C.Labels[name] }

func (c *ContainerContext) Mounts() string {
	mounts := make([]string, 0, len(c.C.Mounts))
	for _, m := range c.C.Mounts {
		name := cmp.Or(m.Name, m.Source)
		if c.Trunc {
			name = Ellipsis(name, 15)
		}
		mounts = append(mounts, name)
	}
	return strings.Join(mounts, ",")
}

func (c *ContainerContext) LocalVolumes() string {
	n := 0
	for _, m := range c.C.Mounts {
		if m.Driver == "local" {
			n++
		}
	}
	return strconv.Itoa(n)
}

func (c *ContainerContext) Networks() string {
	if c.C.NetworkSettings == nil {
		return ""
	}
	var names []string
	for k := range c.C.NetworkSettings.Networks {
		names = append(names, k)
	}
	slices.Sort(names)
	return strings.Join(names, ",")
}

func (c *ContainerContext) HealthStatus() string {
	if c.C.Health != nil && c.C.Health.Status != "" {
		return string(c.C.Health.Status)
	}
	return ""
}

// DisplayablePorts are a container's ports as ps shows them: published
// ones as HOST->PORT/PROTO, others PORT/PROTO, runs of them as ranges.
func DisplayablePorts(ports []dcontainer.PortSummary) string {
	type group struct{ first, last uint16 }
	groups := map[string]*group{}
	var result, hostMappings, keys []string
	ports = slices.Clone(ports)
	slices.SortFunc(ports, func(a, b dcontainer.PortSummary) int {
		return cmp.Or(cmp.Compare(a.PrivatePort, b.PrivatePort), a.IP.Compare(b.IP),
			cmp.Compare(a.PublicPort, b.PublicPort), cmp.Compare(a.Type, b.Type))
	})
	for _, p := range ports {
		current := p.PrivatePort
		key := p.Type
		if p.IP.IsValid() {
			if p.PublicPort != current {
				host := net.JoinHostPort(p.IP.String(), strconv.Itoa(int(p.PublicPort)))
				hostMappings = append(hostMappings, fmt.Sprintf("%s->%d/%s", host, p.PrivatePort, p.Type))
				continue
			}
			key = p.IP.String() + "/" + p.Type
		}
		g := groups[key]
		if g == nil {
			groups[key] = &group{current, current}
			keys = append(keys, key)
			continue
		}
		if current == g.last+1 {
			g.last = current
			continue
		}
		result = append(result, formGroup(key, g.first, g.last))
		groups[key] = &group{current, current}
	}
	for _, k := range keys {
		g := groups[k]
		result = append(result, formGroup(k, g.first, g.last))
	}
	return strings.Join(append(result, hostMappings...), ", ")
}

func formGroup(key string, start, last uint16) string {
	ip, proto, ok := strings.Cut(key, "/")
	if !ok {
		ip, proto = "", key
	}
	g := strconv.Itoa(int(start))
	if start != last {
		g = fmt.Sprintf("%s-%d", g, last)
	}
	if ip != "" {
		g = fmt.Sprintf("%s->%s", net.JoinHostPort(ip, g), g)
	}
	return g + "/" + proto
}
