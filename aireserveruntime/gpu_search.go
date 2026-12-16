package aireserveruntime

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"regexp"
	"strings"

	"github.com/Audacity-Investments/aireserve-sdk-go/aireserveruntime/types"
)

// GpuSelection specifies a complete machine, fleet or cluster. MaxHourlyPrice
// is the USD ceiling for the entire selection, not for a single card.
type GpuSelection struct {
	Environment       string               `json:"environment"`
	Deployment        string               `json:"deployment"`
	PurchasingModel   string               `json:"purchasingModel"`
	Nodes             int                  `json:"nodes"`
	GpusPerNode       int                  `json:"gpusPerNode"`
	Accelerator       string               `json:"accelerator,omitempty"`
	AcceleratorFamily string               `json:"acceleratorFamily,omitempty"`
	MinMemoryGb       int                  `json:"minMemoryGb,omitempty"`
	Region            string               `json:"region,omitempty"`
	Interconnect      string               `json:"interconnect,omitempty"`
	OSProfile         string               `json:"osProfile,omitempty"`
	Image             string               `json:"image,omitempty"`
	DiskGb            int                  `json:"diskGb,omitempty"`
	Storage           *GpuSelectionStorage `json:"storage,omitempty"`
	MaxHourlyPrice    string               `json:"maxHourlyPrice,omitempty"`
	MinReadyNodes     int                  `json:"minReadyNodes,omitempty"`
	MaintainTarget    *bool                `json:"maintainTarget,omitempty"`
	ReservationID     string               `json:"reservationId,omitempty"`
}

// GpuSelectionStorage uses exactly one of SizeGiB, MinGiB and VolumeID.
type GpuSelectionStorage struct {
	Class    string `json:"class"`
	SizeGiB  int    `json:"sizeGiB,omitempty"`
	MinGiB   int    `json:"minGiB,omitempty"`
	VolumeID string `json:"volumeId,omitempty"`
	Growable *bool  `json:"growable,omitempty"`
}

// GpuSearchMatch describes the requested topology. A nil price or node count
// means unknown, not free or sold out. Search does not reserve stock.
type GpuSearchMatch struct {
	Environment      string   `json:"environment"`
	Deployment       string   `json:"deployment"`
	PurchasingModel  string   `json:"purchasingModel"`
	Accelerator      *string  `json:"accelerator"`
	Region           *string  `json:"region"`
	Status           string   `json:"status"`
	Reason           string   `json:"reason"`
	Next             string   `json:"next"`
	CapacityBasis    string   `json:"capacityBasis"`
	AvailableNodes   *int     `json:"availableNodes"`
	ObservedAt       *string  `json:"observedAt"`
	ExpiresAt        *string  `json:"expiresAt"`
	EstimatedMinutes *float64 `json:"estimatedMinutes,omitempty"`
	Hardware         struct {
		Family                 string   `json:"family"`
		Nodes                  int      `json:"nodes"`
		GpusPerNode            int      `json:"gpusPerNode"`
		TotalGpus              int      `json:"totalGpus"`
		ReportedMemoryGbPerGpu *float64 `json:"reportedMemoryGbPerGpu"`
		CPUCores               *float64 `json:"cpuCores,omitempty"`
		RAMGb                  *float64 `json:"ramGb,omitempty"`
		LocalNVMeGiB           *int     `json:"localNvmeGiB,omitempty"`
	} `json:"hardware"`
	Network struct {
		Interconnect *string  `json:"interconnect"`
		Scope        string   `json:"scope"`
		RailsPerNode *int     `json:"railsPerNode,omitempty"`
		GbpsPerRail  *float64 `json:"gbpsPerRail,omitempty"`
	} `json:"network"`
	Storage *struct {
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
	} `json:"storage"`
	ImageProfile *struct {
		ID       string `json:"id"`
		Version  string `json:"version"`
		OS       string `json:"os"`
		Kernel   string `json:"kernel"`
		Driver   string `json:"driver"`
		CUDA     string `json:"cuda"`
		NCCL     string `json:"nccl"`
		Toolkit  string `json:"toolkit"`
		Compiler string `json:"compiler"`
	} `json:"imageProfile,omitempty"`
	Capabilities struct {
		SSH     bool     `json:"ssh"`
		Events  bool     `json:"events"`
		Logs    bool     `json:"logs"`
		Exec    bool     `json:"exec"`
		Console bool     `json:"console"`
		Metrics bool     `json:"metrics"`
		Actions []string `json:"actions"`
	} `json:"capabilities"`
	Price *struct {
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
	} `json:"price"`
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
		StorageClasses   []string `json:"storageClasses"`
	} `json:"facets"`
}

// Search checks the specified environment, topology and market. This read-only
// POST creates neither a watch nor a commitment, even if a price is returned.
func (s *GpuOffersService) Search(ctx context.Context, input *GpuSelection) (*GpuSearchResult, error) {
	if input == nil {
		return nil, &types.SdkError{Message: "GPU search needs a selection"}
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
		f.Regions == nil || f.StorageClasses == nil {
		return nil, &types.SdkError{Message: "incomplete GPU offer search response"}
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
func (m *GpuSearchMatch) matchesFamily(requested string) bool {
	normalize := func(s string) string {
		return strings.ReplaceAll(strings.ToUpper(strings.TrimSpace(s)), "_", " ")
	}
	family, prefix := normalize(m.Hardware.Family), normalize(requested)
	if family == "" {
		return false
	}
	if m.Accelerator == nil {
		return strings.HasPrefix(family, prefix)
	}
	matches := func(s string) bool {
		return strings.HasPrefix(s, family) && strings.HasPrefix(s, prefix)
	}
	return matches(normalize(*m.Accelerator)) ||
		(*m.Accelerator == "H100_80GB" && matches("H100 SXM")) ||
		(*m.Accelerator == "H200_141GB" && matches("H200 SXM"))
}

var (
	gpuSearchUSD    = regexp.MustCompile(`^[0-9]{1,9}\.[0-9]{6}$`)
	gpuSearchBudget = regexp.MustCompile(`^[0-9]{1,7}(\.[0-9]{1,6})?$`)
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

// UnmarshalJSON checks price field presence before Go's zero values can
// turn a missing minimum into zero or a missing powered-off rate into null.
// Keep the public field types and preserve an explicitly unpriced watch.
func (m *GpuSearchMatch) UnmarshalJSON(data []byte) error {
	type match GpuSearchMatch
	var wire struct {
		match
		Price json.RawMessage `json:"price"`
	}
	if err := json.Unmarshal(data, &wire); err != nil {
		return err
	}
	if len(wire.Price) == 0 {
		return fmt.Errorf("missing GPU search price")
	}
	if err := json.Unmarshal(wire.Price, &wire.match.Price); err != nil {
		return err
	}
	if p := wire.match.Price; p != nil {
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
		if err := json.Unmarshal(wire.Price, &fields); err != nil {
			return err
		}
		for _, rate := range []*string{fields.Compute, fields.Boot, fields.Storage, fields.Running, fields.Retained, fields.PerGPU} {
			if rate == nil || !gpuSearchUSD.MatchString(*rate) {
				return fmt.Errorf("invalid GPU search rate")
			}
		}
		if fields.Minimum == nil || *fields.Minimum < 0 || fields.PoweredOff == nil ||
			(p.PoweredOffUsdPerHour != nil && !gpuSearchUSD.MatchString(*p.PoweredOffUsdPerHour)) {
			return fmt.Errorf("incomplete GPU search billing terms")
		}
		if !validOptionalRate(fields.Egress, gpuSearchUSD) {
			return fmt.Errorf("invalid GPU search egress rate")
		}
		if !validOptionalRate(fields.Ceiling, gpuSearchBudget) || (fields.Ceiling != nil && strings.Trim(p.MaxHourlyPrice, "0.") == "") {
			return fmt.Errorf("invalid GPU search price ceiling")
		}
	}
	*m = GpuSearchMatch(wire.match)
	return nil
}

// Only alternatives may change the requested shape. RDMA is a family of
// fabrics, so a specific InfiniBand or RoCE match can satisfy that request.
func (m *GpuSearchMatch) validFor(s *GpuSelection) bool {
	if m.Status == "" || m.Environment == "" || m.Deployment == "" || m.PurchasingModel == "" ||
		m.Reason == "" || m.Next == "" || m.CapacityBasis == "" || m.Capabilities.Actions == nil ||
		m.Environment != s.Environment || m.Deployment != s.Deployment || m.PurchasingModel != s.PurchasingModel ||
		(s.Accelerator != "" && deref(m.Accelerator) != s.Accelerator) || !m.matchesFamily(s.AcceleratorFamily) {
		return false
	}
	network := deref(m.Network.Interconnect)
	scope := "single_fabric"
	if s.Interconnect == "" {
		scope = "independent"
	} else if s.Interconnect == "private_network" {
		scope = "private"
	}
	if m.Network.Scope != scope || (network != s.Interconnect && !(s.Interconnect == "rdma" && (network == "infiniband" || network == "roce"))) {
		return false
	}
	// Division avoids accepting a product that wrapped to a positive integer.
	h := &m.Hardware
	if h.Nodes != s.Nodes || h.GpusPerNode != s.GpusPerNode || h.Nodes <= 0 || h.GpusPerNode <= 0 ||
		h.TotalGpus <= 0 || h.TotalGpus%h.Nodes != 0 || h.TotalGpus/h.Nodes != h.GpusPerNode {
		return false
	}
	return (m.AvailableNodes == nil || *m.AvailableNodes >= 0) &&
		(m.Status != "available" || (m.Price != nil && strings.Trim(m.Price.TotalRunningUsdPerHour, "0.") != ""))
}
