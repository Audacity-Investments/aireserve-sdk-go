package aireserveruntime

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/Audacity-Investments/aireserve-sdk-go/aireserveruntime/types"
)

// GpuSelection specifies a complete machine, fleet or cluster. The purchasing
// model is explicit; MaxHourlyPrice is the USD ceiling for the whole order.
type GpuSelection = types.GpuSelection

// GpuSelectionStorage uses exactly one of SizeGiB, MinGiB and VolumeID.
type GpuSelectionStorage = types.GpuSelectionStorage

// GpuHardware describes the entire order and per-machine hardware. Missing
// facts are unknown. RAMGb and RAMGiB are distinct units.
type GpuHardware struct {
	Family                 string   `json:"family"`
	Nodes                  int      `json:"nodes"`
	GpusPerNode            int      `json:"gpusPerNode"`
	TotalGpus              int      `json:"totalGpus"`
	ReportedMemoryGbPerGpu *float64 `json:"reportedMemoryGbPerGpu"`
	CPUCores               *float64 `json:"cpuCores,omitempty"`
	RAMGb                  *float64 `json:"ramGb,omitempty"`
	LocalNVMeGiB           *int     `json:"localNvmeGiB,omitempty"`
	VCPUs                  *int     `json:"vcpus,omitempty"`
	RAMGiB                 *int     `json:"ramGiB,omitempty"`
	BootDiskGiB            *int     `json:"bootDiskGiB,omitempty"`
	BootDiskClass          string   `json:"bootDiskClass,omitempty"`
}

// GpuNetwork describes a network guarantee, not connection addresses.
type GpuNetwork struct {
	Interconnect *string  `json:"interconnect"`
	Scope        string   `json:"scope"`
	RailsPerNode *int     `json:"railsPerNode,omitempty"`
	GbpsPerRail  *float64 `json:"gbpsPerRail,omitempty"`
	PublicIP     string   `json:"publicIp,omitempty"`
	Egress       string   `json:"egress,omitempty"`
	PeerAccess   string   `json:"peerAccess,omitempty"`
}

// GpuAllocationStorage distinguishes requested, allocated and billable sizes.
type GpuAllocationStorage struct {
	Class             string `json:"class"`
	RequestedGiB      int    `json:"requestedGiB"`
	AllocatedGiB      int    `json:"allocatedGiB"`
	BillableGiB       int    `json:"billableGiB"`
	StepGiB           int    `json:"stepGiB"`
	MountPath         string `json:"mountPath"`
	Growable          bool   `json:"growable"`
	SurvivesTerminate bool   `json:"survivesTerminate"`
	Scope             string `json:"scope"`
	VolumeID          string `json:"volumeId,omitempty"`
}

// GpuImageProfile pins the machine's OS and GPU software versions.
type GpuImageProfile struct {
	ID       string `json:"id"`
	Version  string `json:"version"`
	OS       string `json:"os"`
	Kernel   string `json:"kernel"`
	Driver   string `json:"driver"`
	CUDA     string `json:"cuda"`
	NCCL     string `json:"nccl"`
	Toolkit  string `json:"toolkit"`
	Compiler string `json:"compiler"`
}

// GpuAllocationCapabilities describes the features of this placement.
type GpuAllocationCapabilities struct {
	SSH            bool     `json:"ssh"`
	Events         bool     `json:"events"`
	Logs           bool     `json:"logs"`
	Exec           bool     `json:"exec"`
	Console        bool     `json:"console"`
	Metrics        bool     `json:"metrics"`
	Actions        []string `json:"actions"`
	Labels         *bool    `json:"labels,omitempty"`
	StartupScript  *bool    `json:"startupScript,omitempty"`
	MaintainTarget *bool    `json:"maintainTarget,omitempty"`
}

// GpuAllocationPrice keeps every rate in decimal USD. A nil powered-off rate
// is unknown, not a promise that billing stops.
type GpuAllocationPrice struct {
	ComputeUsdPerHour        string  `json:"computeUsdPerHour"`
	BootAndNetworkUsdPerHour string  `json:"bootAndNetworkUsdPerHour"`
	StorageUsdPerHour        string  `json:"storageUsdPerHour"`
	TotalRunningUsdPerHour   string  `json:"totalRunningUsdPerHour"`
	AfterTerminateUsdPerHour string  `json:"afterTerminateUsdPerHour"`
	PerGpuUsdPerHour         string  `json:"perGpuUsdPerHour"`
	MinimumBillingSeconds    int     `json:"minimumBillingSeconds"`
	PoweredOffUsdPerHour     *string `json:"poweredOffUsdPerHour"`
	MaxHourlyPrice           string  `json:"maxHourlyPrice,omitempty"`
	EgressUsdPerGb           string  `json:"egressUsdPerGb,omitempty"`
}

// GpuSearchMatch describes the requested topology. A nil price or node count
// means unknown, not free or sold out. Search does not reserve stock.
type GpuSearchMatch struct {
	Environment      string                    `json:"environment"`
	Deployment       string                    `json:"deployment"`
	PurchasingModel  string                    `json:"purchasingModel"`
	Accelerator      *string                   `json:"accelerator"`
	Region           *string                   `json:"region"`
	Status           string                    `json:"status"`
	Reason           string                    `json:"reason"`
	Next             string                    `json:"next"`
	CapacityBasis    string                    `json:"capacityBasis"`
	AvailableNodes   *int                      `json:"availableNodes"`
	ObservedAt       *string                   `json:"observedAt"`
	ExpiresAt        *string                   `json:"expiresAt"`
	EstimatedMinutes *float64                  `json:"estimatedMinutes,omitempty"`
	Hardware         GpuHardware               `json:"hardware"`
	Network          GpuNetwork                `json:"network"`
	Storage          *GpuAllocationStorage     `json:"storage"`
	ImageProfile     *GpuImageProfile          `json:"imageProfile,omitempty"`
	Capabilities     GpuAllocationCapabilities `json:"capabilities"`
	Price            *GpuAllocationPrice       `json:"price"`
}

// GpuSearchResult keeps unavailable, partial and unverified results distinct.
type GpuSearchResult struct {
	Coverage     string           `json:"coverage"`
	Matches      []GpuSearchMatch `json:"matches"`
	Alternatives []GpuSelection   `json:"alternatives"`
	Excluded     []struct {
		Reason  string `json:"reason"`
		Message string `json:"message"`
	} `json:"excluded"`
	Facets struct {
		Environments     []string `json:"environments"`
		Deployments      []string `json:"deployments"`
		PurchasingModels []string `json:"purchasingModels"`
		Interconnects    []string `json:"interconnects"`
		GpusPerNode      []int    `json:"gpusPerNode"`
		Nodes            []int    `json:"nodes"`
		Regions          []string `json:"regions"`
		MemoryGb         []int    `json:"memoryGb"`
		StorageClasses   []string `json:"storageClasses"`
		PublicIPs        []string `json:"publicIps,omitempty"`
		MaintainTarget   *bool    `json:"maintainTarget,omitempty"`
	} `json:"facets"`
}

// Search checks the specified environment, topology and market without
// purchasing or holding capacity.
func (s *GpuOffersService) Search(ctx context.Context, input *GpuSelection) (*GpuSearchResult, error) {
	if err := validateGpuSelection(input); err != nil {
		return nil, err
	}
	selection := *input
	var out GpuSearchResult
	if err := s.t.do(ctx, http.MethodPost, "/v1/gpu/offers/search", &selection, "", &out); err != nil {
		return nil, err
	}
	f := &out.Facets
	if (out.Coverage != "complete" && out.Coverage != "partial") || out.Matches == nil ||
		out.Alternatives == nil || out.Excluded == nil || f.Environments == nil || f.Deployments == nil ||
		f.PurchasingModels == nil || f.Interconnects == nil || f.GpusPerNode == nil || f.Nodes == nil ||
		f.Regions == nil || f.MemoryGb == nil || f.StorageClasses == nil {
		return nil, &types.SdkError{Message: "incomplete GPU offer search response"}
	}
	for _, model := range f.PurchasingModels {
		if model != "on_demand" && model != "spot" {
			return nil, &types.SdkError{Message: "invalid GPU purchasing model facet"}
		}
	}
	for _, address := range f.PublicIPs {
		if address != "static" && address != "dynamic" {
			return nil, &types.SdkError{Message: "invalid GPU public IP facet"}
		}
	}
	for _, size := range f.MemoryGb {
		if size <= 0 {
			return nil, &types.SdkError{Message: "invalid GPU memory facet"}
		}
	}
	for i := range out.Alternatives {
		if err := validateGpuSelection(&out.Alternatives[i]); err != nil {
			return nil, &types.SdkError{Message: "invalid GPU offer alternative", Err: err}
		}
	}
	for i := range out.Matches {
		if !out.Matches[i].validFor(&selection) {
			return nil, &types.SdkError{Message: fmt.Sprintf("invalid GPU offer search match at index %d", i)}
		}
	}
	return &out, nil
}

// The gateway accepts case-insensitive prefixes of families, IDs and public
// labels. The two SXM labels aren't prefixes of their normalized IDs.
func (h *GpuHardware) matchesFamily(accelerator *string, requested string) bool {
	normalize := func(s string) string {
		return strings.ReplaceAll(strings.ToUpper(strings.TrimSpace(s)), "_", " ")
	}
	family, prefix := normalize(h.Family), normalize(requested)
	if family == "" {
		return false
	}
	if accelerator == nil {
		return strings.HasPrefix(family, prefix)
	}
	matches := func(s string) bool {
		return strings.HasPrefix(s, family) && strings.HasPrefix(s, prefix)
	}
	return matches(normalize(*accelerator)) ||
		(*accelerator == "H100_80GB" && matches("H100 SXM")) ||
		(*accelerator == "H200_141GB" && matches("H200 SXM"))
}

var (
	gpuSearchUSD    = regexp.MustCompile(`^[0-9]{1,9}\.[0-9]{6}$`)
	gpuSearchBudget = regexp.MustCompile(`^[0-9]{1,7}(\.[0-9]{1,6})?$`)
	gpuModelMemory  = regexp.MustCompile(`_([0-9]+)GB$`)
	gpuClock        = regexp.MustCompile(`T\d\d:\d\d:\d\d(\.\d+)?(Z|[+-]([01]\d|2[0-3]):[0-5]\d)$`)
)

// A null JSON value leaves a previously decoded Go string untouched. Decode
// each supplied optional rate from its final raw value, not that stale string.
func validOptionalRate(raw json.RawMessage, pattern *regexp.Regexp) bool {
	if raw == nil {
		return true
	}
	var value *string
	return json.Unmarshal(raw, &value) == nil && value != nil && pattern.MatchString(*value)
}

// UnmarshalJSON distinguishes missing fields from explicitly unknown facts.
func (m *GpuSearchMatch) UnmarshalJSON(data []byte) error {
	type match GpuSearchMatch
	var wire struct {
		match
		Price json.RawMessage `json:"price"`
	}
	// An explicit null clears the pointer. Omission leaves an invalid zero.
	wire.Hardware.ReportedMemoryGbPerGpu = new(float64)
	if err := json.Unmarshal(data, &wire); err != nil {
		return err
	}
	if reported := wire.Hardware.ReportedMemoryGbPerGpu; reported != nil && *reported <= 0 {
		return fmt.Errorf("missing or invalid GPU memory report")
	}
	if len(wire.Price) == 0 {
		return fmt.Errorf("missing GPU search price")
	}
	if err := json.Unmarshal(wire.Price, &wire.match.Price); err != nil {
		return err
	}
	*m = GpuSearchMatch(wire.match)
	return nil
}

// UnmarshalJSON checks the same billing terms on matches, quotes and resources.
// A missing minimum cannot become zero, nor a missing powered-off rate null.
func (p *GpuAllocationPrice) UnmarshalJSON(data []byte) error {
	type price GpuAllocationPrice
	var out price
	if err := json.Unmarshal(data, &out); err != nil {
		return err
	}
	var fields struct {
		Compute    *string         `json:"computeUsdPerHour"`
		Boot       *string         `json:"bootAndNetworkUsdPerHour"`
		Storage    *string         `json:"storageUsdPerHour"`
		Running    *string         `json:"totalRunningUsdPerHour"`
		Retained   *string         `json:"afterTerminateUsdPerHour"`
		PerGPU     *string         `json:"perGpuUsdPerHour"`
		Minimum    *int            `json:"minimumBillingSeconds"`
		PoweredOff json.RawMessage `json:"poweredOffUsdPerHour"`
		Egress     json.RawMessage `json:"egressUsdPerGb"`
		Ceiling    json.RawMessage `json:"maxHourlyPrice"`
	}
	if err := json.Unmarshal(data, &fields); err != nil {
		return err
	}
	for _, rate := range []*string{fields.Compute, fields.Boot, fields.Storage, fields.Running, fields.Retained, fields.PerGPU} {
		if rate == nil || !gpuSearchUSD.MatchString(*rate) {
			return fmt.Errorf("invalid GPU rate")
		}
	}
	if fields.Minimum == nil || *fields.Minimum < 0 || fields.PoweredOff == nil ||
		(out.PoweredOffUsdPerHour != nil && !gpuSearchUSD.MatchString(*out.PoweredOffUsdPerHour)) {
		return fmt.Errorf("incomplete GPU billing terms")
	}
	if !validOptionalRate(fields.Egress, gpuSearchUSD) {
		return fmt.Errorf("invalid GPU egress rate")
	}
	if !validOptionalRate(fields.Ceiling, gpuSearchBudget) || (fields.Ceiling != nil && strings.Trim(out.MaxHourlyPrice, "0.") == "") {
		return fmt.Errorf("invalid GPU price ceiling")
	}
	*p = GpuAllocationPrice(out)
	return nil
}

// All inputs are validated decimal strings with at most nine integer and six
// fractional digits, so they fit exactly in a signed count of microdollars.
func gpuMicros(usd string) int64 {
	whole, fraction, _ := strings.Cut(usd, ".")
	if len(fraction) > 6 {
		return 0
	}
	value, _ := strconv.ParseInt(whole+fraction+strings.Repeat("0", 6-len(fraction)), 10, 64)
	return value
}

// The gateway prices the whole order in integer microdollars, truncating
// only when dividing compute (not boot or storage) across all GPUs.
func (p *GpuAllocationPrice) matches(s *GpuSelection, totalGpus int) bool {
	if p == nil || totalGpus <= 0 {
		return false
	}
	total := gpuMicros(p.TotalRunningUsdPerHour)
	compute := gpuMicros(p.ComputeUsdPerHour)
	storage := gpuMicros(p.StorageUsdPerHour)
	if compute <= 0 || total != compute+gpuMicros(p.BootAndNetworkUsdPerHour)+storage ||
		gpuMicros(p.PerGpuUsdPerHour) != compute/int64(totalGpus) ||
		(storage > 0) != (s.Storage != nil) || gpuMicros(p.AfterTerminateUsdPerHour) != storage {
		return false
	}
	// Only a volume named in the original selection already bills separately.
	// A new volume still counts toward the cap after acquiring its ID.
	if s.Storage != nil && s.Storage.VolumeID != "" {
		total -= storage
	}
	limit := s.MaxHourlyPrice
	if p.MaxHourlyPrice != "" {
		if limit != "" && gpuMicros(limit) != gpuMicros(p.MaxHourlyPrice) {
			return false
		}
		limit = p.MaxHourlyPrice
	}
	return limit == "" || total <= gpuMicros(limit)
}

func gpuRegionCovers(requested, actual string) bool {
	return requested == "" || requested == actual ||
		requested == "north_america" && (actual == "united_states" || actual == "canada") ||
		requested == "asia_pacific" && actual == "oceania"
}

func validGpuTimestamp(value string) bool {
	// time.Parse also accepts single-digit hours, comma fractions and +24:00.
	value = strings.ToUpper(value)
	if !gpuClock.MatchString(value) {
		return false
	}
	_, err := time.Parse(time.RFC3339Nano, value)
	return err == nil
}

// Only new offers and quotes need stock evidence. For a scoped resize the
// gateway knows the current fleet size and checks just the delta, possibly zero.
func hasGpuStock(nodes int, basis string, count *int, observedAt, expiresAt string, resize bool) bool {
	if !slices.Contains([]string{"exact_group", "pool_count", "single_node"}, basis) ||
		(nodes > 1 && (basis == "single_node" || count == nil)) {
		return false
	}
	// The gateway assesses freshness. Do not compare its times to the client clock.
	return validGpuTimestamp(observedAt) && validGpuTimestamp(expiresAt) &&
		(count == nil || *count >= nodes || resize && *count >= 0)
}

// Only alternatives may change the requested shape.
func (m *GpuSearchMatch) validFor(s *GpuSelection) bool {
	if m.Status == "available" && !hasGpuStock(s.Nodes, m.CapacityBasis, m.AvailableNodes, deref(m.ObservedAt), deref(m.ExpiresAt), false) {
		return false
	}
	return slices.Contains([]string{"available", "limited", "sold_out", "unknown", "stale", "unavailable", "unsupported"}, m.Status) &&
		m.Reason != "" && m.Next != "" && m.CapacityBasis != "" && m.Capabilities.supports(s) &&
		m.Environment == s.Environment && m.Deployment == s.Deployment && m.PurchasingModel == s.PurchasingModel &&
		gpuRegionCovers(s.Region, deref(m.Region)) && m.Hardware.matches(s, m.Accelerator, m.Status != "available") &&
		m.Network.matches(s) && m.Storage.matches(s.Storage, false) &&
		(s.OSProfile == "" || m.ImageProfile != nil && m.ImageProfile.ID == s.OSProfile) &&
		(m.AvailableNodes == nil || *m.AvailableNodes >= 0) &&
		(m.Price == nil && m.Status != "available" || m.Price.matches(s, m.Hardware.TotalGpus))
}

func (a *GpuAllocationStorage) matches(disk *GpuSelectionStorage, handedOver bool) bool {
	if disk == nil {
		return a == nil
	}
	scope := "per_machine"
	if disk.Class == "shared" {
		scope = "group"
	}
	if a == nil || a.Class != disk.Class || a.Scope != scope || !a.SurvivesTerminate ||
		(disk.Growable != nil && *disk.Growable && !a.Growable) ||
		a.AllocatedGiB < a.RequestedGiB || a.BillableGiB != a.AllocatedGiB {
		return false
	}
	for _, size := range []int{a.RequestedGiB, a.AllocatedGiB, a.StepGiB} {
		if size == 0 || !validOptionalGiB(size) {
			return false
		}
	}
	if disk.VolumeID != "" {
		return sameGpuID(a.VolumeID, disk.VolumeID)
	}
	// New storage is identified by size until delivery. Handover may add
	// an ID, but never replaces the original size or growth requirements.
	if a.VolumeID != "" && (!handedOver || !gpuUUID.MatchString(a.VolumeID)) {
		return false
	}
	if disk.SizeGiB != 0 {
		return a.RequestedGiB == disk.SizeGiB && a.AllocatedGiB == disk.SizeGiB
	}
	return a.RequestedGiB == disk.MinGiB
}

func (c *GpuAllocationCapabilities) supports(s *GpuSelection) bool {
	return c.Actions != nil && (s.MaintainTarget == nil || !*s.MaintainTarget ||
		c.MaintainTarget != nil && *c.MaintainTarget)
}

func (n *GpuNetwork) matches(s *GpuSelection) bool {
	if (n.PublicIP != "" && n.PublicIP != "static" && n.PublicIP != "dynamic") ||
		(s.PublicIP != "" && n.PublicIP != s.PublicIP) || (n.Egress != "" && n.Egress != "internet") {
		return false
	}
	network := deref(n.Interconnect)
	scope, peerAccess := "single_fabric", "cluster"
	if s.Interconnect == "" {
		scope, peerAccess = "independent", "isolated"
	} else if s.Interconnect == "private_network" {
		scope = "private"
	}
	// RDMA is a family of fabrics. Either specific transport can satisfy it.
	return n.Scope == scope && (n.PeerAccess == "" || n.PeerAccess == peerAccess) &&
		(network == s.Interconnect || s.Interconnect == "rdma" && (network == "infiniband" || network == "roce"))
}

func (h *GpuHardware) matches(s *GpuSelection, accelerator *string, allowUnknownMemory bool) bool {
	if (s.Accelerator != "" && deref(accelerator) != s.Accelerator) || !h.matchesFamily(accelerator, s.AcceleratorFamily) {
		return false
	}
	// Division avoids accepting a product that wrapped to a positive integer.
	if h.Nodes != s.Nodes || h.GpusPerNode != s.GpusPerNode || h.Nodes <= 0 || h.GpusPerNode <= 0 ||
		h.TotalGpus <= 0 || h.TotalGpus%h.Nodes != 0 || h.TotalGpus/h.Nodes != h.GpusPerNode {
		return false
	}
	// A returned exact ID promises its memory floor even on a family search.
	// A family-only result has only the caller's explicit memory requirement.
	memory := s.MinMemoryGb
	if match := gpuModelMemory.FindStringSubmatch(deref(accelerator)); match != nil {
		gb, err := strconv.Atoi(match[1])
		if err != nil {
			return false
		}
		memory = max(memory, gb)
	}
	memoryOK := allowUnknownMemory
	if reported := h.ReportedMemoryGbPerGpu; reported != nil {
		memoryOK = *reported > 0 && *reported >= float64(memory)
	}
	meets := func(actual *int, minimum int) bool {
		return actual == nil && minimum == 0 || actual != nil && *actual > 0 && *actual >= minimum
	}
	return memoryOK && meets(h.VCPUs, s.MinVCPUs) && meets(h.RAMGiB, s.MinRAMGiB) &&
		meets(h.BootDiskGiB, s.MinBootDiskGiB) && meets(h.LocalNVMeGiB, s.MinLocalNVMeGiB)
}
