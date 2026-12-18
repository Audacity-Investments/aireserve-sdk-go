package aireserveruntime

import (
	"context"
	"net/http"
	"net/url"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/Audacity-Investments/aireserve-sdk-go/aireserveruntime/types"
)

// GpuMachinesService manages a single VM or physical machine.
type GpuMachinesService struct{ gpuAllocations }

// GpuFleetsService manages independent workers, including partial readiness
// and optional replenishment.
type GpuFleetsService struct{ gpuAllocations }

// GpuMachineClustersService manages connected machines released as a group.
type GpuMachineClustersService struct{ gpuAllocations }

type gpuAllocations struct {
	t        *gpuTransport
	resource gpuResource
}

var gpuProducts = map[gpuResource]struct{ kind, deployment string }{
	resourceMachines:        {"machine", "single"},
	resourceFleets:          {"fleet", "fleet"},
	resourceMachineClusters: {"machine_cluster", "cluster"},
}

func (s gpuAllocations) path() string { return "/v1/gpu/" + string(s.resource) }

// Quote prices the complete selection without purchasing capacity. A spot
// order or a replenishing fleet must have a whole-order MaxHourlyPrice.
func (s gpuAllocations) Quote(ctx context.Context, input *GpuSelection) (*GpuAllocationQuote, error) {
	return s.quote(ctx, input, "")
}

// QuoteResize prices the new total worker count for this fleet only.
func (s *GpuFleetsService) QuoteResize(ctx context.Context, fleetID string, input *GpuSelection) (*GpuAllocationQuote, error) {
	fleetID = strings.TrimSpace(fleetID)
	if !validGpuID(fleetID) || input == nil || input.Storage != nil {
		return nil, &types.SdkError{Message: "a resize quote needs a fleet ID and a selection without persistent storage"}
	}
	return s.quote(ctx, input, fleetID)
}

func (s gpuAllocations) quote(ctx context.Context, input *GpuSelection, resizeID string) (*GpuAllocationQuote, error) {
	if err := validateGpuSelection(input); err != nil {
		return nil, err
	}
	if input.Deployment != gpuProducts[s.resource].deployment || (input.Environment == "container" && s.resource != resourceFleets) {
		return nil, &types.SdkError{Message: "GPU selection does not match this collection"}
	}
	// Search can explain unsupported sizes. Both new orders and resize quotes
	// are bounded by the target size, not the stock needed to reach it.
	if input.Environment == "vm" && (s.resource == resourceFleets && input.Nodes > 25 ||
		s.resource == resourceMachineClusters && input.Nodes > 8) {
		return nil, &types.SdkError{Message: "VM quotes support up to 25 fleet workers or 8 cluster nodes"}
	}
	if strings.TrimSpace(input.Accelerator) == "" && input.AcceleratorFamily == "" {
		return nil, &types.SdkError{Message: "a GPU quote needs an accelerator or accelerator family"}
	}
	if input.MaxHourlyPrice == "" && input.PurchasingModel == "spot" {
		return nil, &types.SdkError{Message: "set MaxHourlyPrice for the whole spot order"}
	}
	body := struct {
		GpuSelection
		ResizeFleetID string `json:"resizeFleetId,omitempty"`
	}{*input, resizeID}
	body.AcceleratorFamily = strings.TrimSpace(body.AcceleratorFamily)
	var out GpuAllocationQuote
	if err := s.t.do(ctx, http.MethodPost, s.path()+"/quote", &body, "", &out); err != nil {
		return nil, err
	}
	// The signed quote echoes the entire selection. An alternative, even at
	// a lower price, is never an acceptable replacement for that intent.
	if !validQuoteID(out.QuoteID) || !sameGpuID(out.ResizeFleetID, resizeID) ||
		!reflect.DeepEqual(out.Selection, body.GpuSelection) || !out.matchesProduct(s.resource, false) ||
		!hasGpuStock(body.Nodes, out.CapacityBasis, out.AvailableNodes, deref(out.ObservedAt), out.ExpiresAt, resizeID != "") {
		return nil, &types.SdkError{Message: "GPU quote does not confirm the requested configuration, capacity or price ceiling"}
	}
	return &out, nil
}

func (a *GpuAllocationTerms) matchesProduct(resource gpuResource, handedOver bool) bool {
	product := gpuProducts[resource]
	s := &a.Selection
	return a.Kind == product.kind && a.Deployment == product.deployment && a.Deployment == s.Deployment &&
		a.Environment == s.Environment && (resource == resourceFleets || a.Environment != "container") &&
		a.PurchasingModel == s.PurchasingModel && (s.PurchasingModel != "spot" || s.MaxHourlyPrice != "") &&
		gpuRegionCovers(s.Region, deref(a.Region)) && a.Hardware.matches(s, a.Accelerator, false) && a.Network.matches(s) &&
		a.Storage.matches(s.Storage, handedOver) && a.Price.matches(s, a.Hardware.TotalGpus) &&
		(s.OSProfile == "" || a.ImageProfile != nil && a.ImageProfile.ID == s.OSProfile) &&
		a.Capabilities.supports(s) && a.CapacityBasis != "" && (a.AvailableNodes == nil || *a.AvailableNodes >= 0)
}

func validQuoteID(id string) bool { return strings.TrimSpace(id) != "" && len(id) <= 65_536 }

var (
	gpuLabel        = regexp.MustCompile(`^[a-z][a-z0-9_-]{0,39}$`)
	gpuBlockedLabel = regexp.MustCompile(`^(air[-_]|aireserve|sk[-_]|constructor$|prototype$)`)
)

func validGpuLabel(value string) bool {
	return gpuLabel.MatchString(value) && !gpuBlockedLabel.MatchString(value)
}

// Launch submits only the reviewed quote ID and launch settings. The gateway
// checks acknowledgements against the signed quote; the SDK never adds them.
func (s gpuAllocations) Launch(ctx context.Context, input *LaunchAllocationInput) (*GpuOperation, error) {
	if input == nil || !validQuoteID(input.QuoteID) {
		return nil, &types.SdkError{Message: "launch requires a reviewed QuoteID"}
	}
	if input.Name != "" && (strings.TrimSpace(input.Name) == "" || utf8.RuneCountInString(strings.TrimSpace(input.Name)) > 120) {
		return nil, &types.SdkError{Message: "choose a name of 1–120 characters"}
	}
	if len(input.SSHKeyIDs) > 20 || utf8.RuneCountInString(input.SSHPublicKey) > 16_384 || utf8.RuneCountInString(input.StartupScript) > 16_384 {
		return nil, &types.SdkError{Message: "GPU launch exceeds the SSH key or startup script limits"}
	}
	for _, id := range input.SSHKeyIDs {
		if !gpuUUID.MatchString(id) {
			return nil, &types.SdkError{Message: "SSHKeyIDs must contain registered key IDs"}
		}
	}
	if len(input.Labels) > 8 {
		return nil, &types.SdkError{Message: "use at most eight GPU labels"}
	}
	for key, value := range input.Labels {
		if !validGpuLabel(key) || !validGpuLabel(value) {
			return nil, &types.SdkError{Message: "use non-sensitive GPU labels starting with a lowercase letter, up to 40 lowercase letters, digits, underscores or hyphens"}
		}
	}
	return s.write(ctx, http.MethodPost, "", "", "launch", input.IdempotencyKey, input)
}

// Action runs an advertised action against the machine's node generation.
func (s *GpuMachinesService) Action(ctx context.Context, id string, input *GpuNodeActionInput) (*GpuOperation, error) {
	return s.action(ctx, id, "", input)
}

// NodeAction acts on one fleet worker, not on the entire fleet.
func (s *GpuFleetsService) NodeAction(ctx context.Context, id, nodeID string, input *GpuNodeActionInput) (*GpuOperation, error) {
	return s.action(ctx, id, nodeID, input)
}

// NodeAction acts on one machine cluster member.
func (s *GpuMachineClustersService) NodeAction(ctx context.Context, id, nodeID string, input *GpuNodeActionInput) (*GpuOperation, error) {
	return s.action(ctx, id, nodeID, input)
}

func (s gpuAllocations) action(ctx context.Context, id, nodeID string, input *GpuNodeActionInput) (*GpuOperation, error) {
	if input == nil || input.ExpectedGeneration < 1 || input.ExpectedGeneration > 1024 ||
		!slices.Contains([]string{"start", "stop", "reboot", "power_off", "power_on", "rebuild", "replace"}, input.Action) {
		return nil, &types.SdkError{Message: "choose an advertised GPU action and its current node generation"}
	}
	if (input.Action == "replace" || input.Action == "rebuild") && !input.DataLossAcknowledged {
		return nil, &types.SdkError{Message: "acknowledge local data loss before replacing or rebuilding a node"}
	}
	suffix := "/actions"
	if s.resource != resourceMachines {
		if !validGpuID(nodeID) {
			return nil, &types.SdkError{Message: "a GPU node ID is required"}
		}
		suffix = "/nodes/" + url.PathEscape(nodeID) + suffix
	}
	return s.write(ctx, http.MethodPost, id, suffix, input.Action, input.IdempotencyKey, input)
}

// Resize applies a reviewed QuoteResize result to the current fleet generation.
func (s *GpuFleetsService) Resize(ctx context.Context, id string, input *ResizeFleetInput) (*GpuOperation, error) {
	if input == nil || !validQuoteID(input.QuoteID) || input.ExpectedGeneration < 1 || input.ExpectedGeneration > 1024 {
		return nil, &types.SdkError{Message: "resize needs a fleet quote and the current generation"}
	}
	return s.write(ctx, http.MethodPatch, id, "", "resize", input.IdempotencyKey, input)
}

// Terminate cancels provisioning or releases the whole allocation. Confirm
// release with WaitAllocation; retained storage can continue billing.
func (s gpuAllocations) Terminate(ctx context.Context, id string, idempotencyKey *string) (*GpuOperation, error) {
	return s.write(ctx, http.MethodDelete, id, "", "terminate", deref(idempotencyKey), nil)
}

func (s gpuAllocations) write(ctx context.Context, method, id, suffix, action, key string, body any) (*GpuOperation, error) {
	path := s.path()
	if action != "launch" {
		if !validGpuID(id) {
			return nil, &types.SdkError{Message: "a GPU allocation ID is required"}
		}
		path += "/" + url.PathEscape(id)
	}
	kind := gpuProducts[s.resource].kind
	prefix := "sdk-" + strings.ReplaceAll(kind, "_", "-") + "-" + action
	a, err := s.t.mutate(ctx, method, path+suffix, body, key, prefix)
	if err != nil {
		return nil, err
	}
	// Unlike older container receipts, every allocation receipt must carry
	// both acceptance fields, the kind, and the ID of the target if known.
	if a.Accepted == nil || a.Status == nil || a.ResourceType != kind || (id != "" && !sameGpuID(a.ResourceID, id)) ||
		(a.Price != nil && !a.Price.valid()) {
		return nil, &GpuMutationError{
			IdempotencyKey: a.IdempotencyKey,
			Err:            &types.SdkError{Message: "incomplete or mismatched GPU allocation receipt"},
		}
	}
	return s.t.operation(a, s.resource, false), nil
}

func (p *GpuLaunchPrice) valid() bool {
	return gpuSearchUSD.MatchString(p.UsdPerHour) && gpuSearchUSD.MatchString(p.TotalRunningUsdPerHour) &&
		(p.QuotedUsdPerHour == "" || gpuSearchUSD.MatchString(p.QuotedUsdPerHour))
}
