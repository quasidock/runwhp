package dockerfmt

import (
	"cmp"
	"strconv"
	"strings"
	"time"

	"github.com/docker/go-units"
	dnetwork "github.com/moby/moby/api/types/network"
	dvolume "github.com/moby/moby/api/types/volume"
)

// NetworkTable is network ls's table.
const NetworkTable = "table {{.ID}}\t{{.Name}}\t{{.Driver}}\t{{.Scope}}"

// NetworkHeader titles a NetworkContext's columns.
var NetworkHeader = Header{
	"ID": "NETWORK ID", "Name": "NAME", "Driver": "DRIVER", "Scope": "SCOPE", "IPv4": "IPV4",
	"IPv6": "IPV6", "Internal": "INTERNAL", "Labels": "LABELS", "CreatedAt": "CREATED AT",
}

// NetworkContext is a network as network ls lists it.
type NetworkContext struct {
	N     dnetwork.Summary
	Trunc bool
}

func (c *NetworkContext) MarshalJSON() ([]byte, error) { return MarshalJSON(c) }

func (c *NetworkContext) ID() string {
	if c.Trunc {
		return TruncateID(c.N.ID)
	}
	return c.N.ID
}

func (c *NetworkContext) Name() string             { return c.N.Name }
func (c *NetworkContext) Driver() string           { return c.N.Driver }
func (c *NetworkContext) Scope() string            { return c.N.Scope }
func (c *NetworkContext) IPv4() string             { return strconv.FormatBool(c.N.EnableIPv4) }
func (c *NetworkContext) IPv6() string             { return strconv.FormatBool(c.N.EnableIPv6) }
func (c *NetworkContext) Internal() string         { return strconv.FormatBool(c.N.Internal) }
func (c *NetworkContext) Labels() string           { return joinLabels(c.N.Labels) }
func (c *NetworkContext) Label(name string) string { return c.N.Labels[name] }
func (c *NetworkContext) CreatedAt() string        { return c.N.Created.String() }

// VolumeTable is volume ls's table.
const VolumeTable = "table {{.Driver}}\t{{.Name}}"

// VolumeHeader titles a VolumeContext's columns.
var VolumeHeader = Header{
	"ID": "ID", "Name": "VOLUME NAME", "Group": "GROUP", "Driver": "DRIVER", "Scope": "SCOPE",
	"Availability": "AVAILABILITY", "Mountpoint": "MOUNTPOINT", "Labels": "LABELS",
	"Links": "LINKS", "Size": "SIZE", "Status": "STATUS",
}

// VolumeContext is a volume as volume ls lists it. runwhp has no cluster
// volumes: their fields are N/A.
type VolumeContext struct{ V dvolume.Volume }

func (c *VolumeContext) MarshalJSON() ([]byte, error) { return MarshalJSON(c) }

func (c *VolumeContext) Name() string             { return c.V.Name }
func (c *VolumeContext) Driver() string           { return c.V.Driver }
func (c *VolumeContext) Scope() string            { return c.V.Scope }
func (c *VolumeContext) Mountpoint() string       { return c.V.Mountpoint }
func (c *VolumeContext) Labels() string           { return joinLabels(c.V.Labels) }
func (c *VolumeContext) Label(name string) string { return c.V.Labels[name] }
func (c *VolumeContext) Group() string            { return "N/A" }
func (c *VolumeContext) Availability() string     { return "N/A" }
func (c *VolumeContext) Status() string           { return "N/A" }

func (c *VolumeContext) Links() string {
	if c.V.UsageData == nil {
		return "N/A"
	}
	return strconv.FormatInt(c.V.UsageData.RefCount, 10)
}

func (c *VolumeContext) Size() string {
	if c.V.UsageData == nil {
		return "N/A"
	}
	return units.HumanSize(float64(c.V.UsageData.Size))
}

// StatsTable is stats' table.
const StatsTable = "table {{.ID}}\t{{.Name}}\t{{.CPUPerc}}\t{{.MemUsage}}\t{{.MemPerc}}\t{{.NetIO}}\t{{.BlockIO}}\t{{.PIDs}}"

// StatsHeader titles a StatsContext's columns.
var StatsHeader = Header{
	"Container": "CONTAINER", "ID": "CONTAINER ID", "Name": "NAME", "CPUPerc": "CPU %",
	"MemUsage": "MEM USAGE / LIMIT", "MemPerc": "MEM %", "NetIO": "NET I/O",
	"BlockIO": "BLOCK I/O", "PIDs": "PIDS",
}

// StatsEntry is a container's use of its resources, as stats shows it.
type StatsEntry struct {
	// Container is the name or ID stats was given for it.
	Container, Name, ID   string
	CPUPercentage         float64
	Memory, MemoryLimit   float64
	MemoryPercentage      float64
	NetworkRx, NetworkTx  float64
	BlockRead, BlockWrite float64
	PidsCurrent           uint64
	IsInvalid             bool
}

// StatsContext is a row of stats.
type StatsContext struct {
	S     StatsEntry
	Trunc bool
}

func (c *StatsContext) MarshalJSON() ([]byte, error) { return MarshalJSON(c) }

func (c *StatsContext) Container() string { return c.S.Container }

func (c *StatsContext) Name() string { return cmp.Or(strings.TrimPrefix(c.S.Name, "/"), "--") }

func (c *StatsContext) ID() string {
	if c.Trunc {
		return TruncateID(c.S.ID)
	}
	return c.S.ID
}

func (c *StatsContext) CPUPerc() string {
	if c.S.IsInvalid {
		return "--"
	}
	return percent(c.S.CPUPercentage)
}

func (c *StatsContext) MemUsage() string {
	if c.S.IsInvalid {
		return "-- / --"
	}
	return units.BytesSize(c.S.Memory) + " / " + units.BytesSize(c.S.MemoryLimit)
}

func (c *StatsContext) MemPerc() string {
	if c.S.IsInvalid {
		return "--"
	}
	return percent(c.S.MemoryPercentage)
}

func (c *StatsContext) NetIO() string {
	if c.S.IsInvalid {
		return "--"
	}
	return units.HumanSizeWithPrecision(c.S.NetworkRx, 3) + " / " + units.HumanSizeWithPrecision(c.S.NetworkTx, 3)
}

func (c *StatsContext) BlockIO() string {
	if c.S.IsInvalid {
		return "--"
	}
	return units.HumanSizeWithPrecision(c.S.BlockRead, 3) + " / " + units.HumanSizeWithPrecision(c.S.BlockWrite, 3)
}

func (c *StatsContext) PIDs() string {
	if c.S.IsInvalid {
		return "--"
	}
	return strconv.FormatUint(c.S.PidsCurrent, 10)
}

func percent(v float64) string { return strconv.FormatFloat(v, 'f', 2, 64) + "%" }

// DiskUsageTable is system df's table.
const DiskUsageTable = "table {{.Type}}\t{{.TotalCount}}\t{{.Active}}\t{{.Size}}\t{{.Reclaimable}}"

// DiskUsageHeader titles a DiskUsageContext's columns.
var DiskUsageHeader = Header{
	"Type": "TYPE", "TotalCount": "TOTAL", "Active": "ACTIVE", "Size": "SIZE", "Reclaimable": "RECLAIMABLE",
}

// DiskUsageContext is a row of system df: what one kind of thing takes.
type DiskUsageContext struct {
	Kind                    string
	Total, ActiveCount      int
	Bytes, ReclaimableBytes int64
	// NoPercent leaves the percentage of the size out of Reclaimable, as
	// Docker's does for its build cache.
	NoPercent bool
}

func (c *DiskUsageContext) MarshalJSON() ([]byte, error) { return MarshalJSON(c) }

func (c *DiskUsageContext) Type() string       { return c.Kind }
func (c *DiskUsageContext) TotalCount() string { return strconv.Itoa(c.Total) }
func (c *DiskUsageContext) Active() string     { return strconv.Itoa(c.ActiveCount) }
func (c *DiskUsageContext) Size() string       { return units.HumanSize(float64(c.Bytes)) }

func (c *DiskUsageContext) Reclaimable() string {
	r := units.HumanSize(float64(c.ReclaimableBytes))
	if c.NoPercent || c.Bytes <= 0 {
		return r
	}
	return r + " (" + strconv.Itoa(int(float64(c.ReclaimableBytes)*100/float64(c.Bytes))) + "%)"
}

// HistoryTable is history's table, and HistoryTableRaw its table with
// -H=false.
const (
	HistoryTable    = "table {{.ID}}\t{{.CreatedSince}}\t{{.CreatedBy}}\t{{.Size}}\t{{.Comment}}"
	HistoryTableRaw = "table {{.ID}}\t{{.CreatedAt}}\t{{.CreatedBy}}\t{{.Size}}\t{{.Comment}}"
)

// HistoryHeader titles a HistoryContext's columns.
var HistoryHeader = Header{
	"ID": "IMAGE", "CreatedSince": "CREATED", "CreatedAt": "CREATED AT", "CreatedBy": "CREATED BY",
	"Size": "SIZE", "Comment": "COMMENT",
}

// HistoryContext is a step of an image's history.
type HistoryContext struct {
	ImageID string
	Created time.Time
	By      string
	Bytes   int64
	Note    string
	Trunc   bool
	Human   bool
	Now     time.Time
}

func (c *HistoryContext) MarshalJSON() ([]byte, error) { return MarshalJSON(c) }

func (c *HistoryContext) ID() string {
	if c.Trunc {
		return TruncateID(c.ImageID)
	}
	return c.ImageID
}

func (c *HistoryContext) CreatedSince() string {
	if !c.Human {
		return c.CreatedAt()
	}
	if !c.Created.After(time.Date(2000, 1, 1, 0, 0, 0, 0, time.UTC)) {
		return "N/A"
	}
	return units.HumanDuration(cmp.Or(c.Now, time.Now()).UTC().Sub(c.Created)) + " ago"
}

func (c *HistoryContext) CreatedAt() string { return c.Created.Format(time.RFC3339) }

func (c *HistoryContext) CreatedBy() string {
	by := strings.ReplaceAll(c.By, "\t", " ")
	if c.Trunc {
		by = Ellipsis(by, 45)
	}
	return by
}

func (c *HistoryContext) Size() string {
	if c.Human {
		return units.HumanSizeWithPrecision(float64(c.Bytes), 3)
	}
	return strconv.FormatInt(c.Bytes, 10)
}

func (c *HistoryContext) Comment() string { return c.Note }
