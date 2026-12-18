package aireserveruntime

import (
	"context"
	"encoding/json"
	"errors"
	"net/url"
	"slices"
	"strings"

	"github.com/Audacity-Investments/aireserve-sdk-go/aireserveruntime/types"
)

func (r GpuImageProfile) gpuID() string { return r.ID }
func (r GpuAllocation) gpuID() string   { return r.ID }

// GpuMachineImagesService lists versioned operating system profiles.
type GpuMachineImagesService struct{ t *gpuTransport }

// List returns all maintained images. Use an image's ID as GpuSelection.OSProfile.
func (s *GpuMachineImagesService) List(ctx context.Context) ([]GpuImageProfile, error) {
	images, err := listGpuResources[GpuImageProfile](ctx, s.t, "/v1/gpu/machine-images")
	if err != nil {
		return nil, err
	}
	for _, image := range images {
		if image.Version == "" || image.OS == "" {
			return nil, &types.SdkError{Message: "incomplete GPU machine image"}
		}
	}
	return images, nil
}

func (s gpuAllocations) read(ctx context.Context, id, suffix string, out any) error {
	if !validGpuID(id) {
		return &types.SdkError{Message: "a GPU allocation ID is required"}
	}
	return s.t.get(ctx, s.path()+"/"+url.PathEscape(id)+suffix, out)
}

// List reads all pages of allocations, including released resources.
func (s gpuAllocations) List(ctx context.Context) ([]GpuAllocation, error) {
	rows, err := listGpuResources[GpuAllocation](ctx, s.t, s.path())
	if err != nil {
		return nil, err
	}
	for i := range rows {
		if !rows[i].validFor(s.resource) {
			return nil, &types.SdkError{Message: "invalid GPU allocation in collection"}
		}
	}
	return rows, nil
}

// Get reads one allocation's configuration, members, health and charges.
func (s gpuAllocations) Get(ctx context.Context, id string) (*GpuAllocation, error) {
	var out GpuAllocation
	if err := s.read(ctx, id, "", &out); err != nil {
		return nil, err
	}
	if !sameGpuID(out.ID, id) || !out.validFor(s.resource) {
		return nil, &types.SdkError{Message: "incomplete or mismatched GPU allocation"}
	}
	return &out, nil
}

// UnmarshalJSON distinguishes explicit zero usage from a missing or null
// billing field without changing the public field types.
func (b *GpuAllocationBilling) UnmarshalJSON(data []byte) error {
	var wire struct {
		MeteredUsd    *string  `json:"meteredUsd"`
		BilledSeconds *float64 `json:"billedSeconds"`
		BillingImpact *string  `json:"billingImpact"`
	}
	if err := json.Unmarshal(data, &wire); err != nil {
		return err
	}
	if wire.MeteredUsd == nil || wire.BilledSeconds == nil || wire.BillingImpact == nil {
		return errors.New("incomplete GPU allocation billing")
	}
	*b = GpuAllocationBilling{
		MeteredUsd: *wire.MeteredUsd, BilledSeconds: *wire.BilledSeconds, BillingImpact: *wire.BillingImpact,
	}
	return nil
}

// Only a fixed VM disk or cluster filesystem can acquire an ID at handover.
// The original proof survives release, even when no nodes are still running.
func (a *GpuAllocation) hasVolumeHandover() bool {
	proof := a.Acceptance
	if a.Environment != "vm" || a.Storage == nil || a.Storage.Growable || proof == nil ||
		proof.GPUCount != a.Hardware.TotalGpus || !validGpuTimestamp(deref(a.ReadyAt)) || !validGpuTimestamp(proof.CheckedAt) {
		return false
	}
	if a.Kind == "machine" {
		return a.Storage.Class == "disk"
	}
	if a.Kind != "machine_cluster" || a.Storage.Class != "shared" || !proof.PeerNetworkVerified {
		return false
	}
	return a.Network.Scope == "private" || a.Network.Scope == "single_fabric" && proof.FabricVerified &&
		proof.NCCLBusBandwidthGBps != nil && *proof.NCCLBusBandwidthGBps > 0
}

func (a *GpuAllocation) validFor(resource gpuResource) bool {
	if validateGpuSelection(&a.Selection) != nil || !a.matchesProduct(resource, a.hasVolumeHandover()) ||
		a.Status == "" || a.Generation < 1 || a.Phase == "" || a.Nodes == nil || a.NextActions == nil ||
		a.Progress.TargetNodes < 1 || a.Billing.BilledSeconds < 0 || !gpuSearchUSD.MatchString(a.Billing.MeteredUsd) {
		return false
	}
	for _, n := range a.Nodes {
		if !validGpuID(n.NodeID) || n.Rank < 0 || n.Generation < 1 || n.Status == "" || n.NextActions == nil ||
			!slices.Contains([]string{"none", "pending", "succeeded", "failed"}, n.StartupScript) {
			return false
		}
	}
	return true
}

// WaitAllocation waits for a machine, fleet or machine cluster mutation, then
// reads that same resource, including after termination. Polls, retries and the
// final read share one deadline (one hour by default).
func (op *GpuOperation) WaitAllocation(ctx context.Context, opts *WaitOptions) (*GpuAllocation, error) {
	if _, ok := gpuProducts[op.resource]; !ok {
		return nil, &types.SdkError{Message: "WaitAllocation requires a machine, fleet or machine cluster operation"}
	}
	s := gpuAllocations{op.t, op.resource}
	var out *GpuAllocation
	_, err := op.wait(ctx, opts, func(ctx context.Context) error {
		var err error
		out, err = s.Get(ctx, op.ResourceID)
		return err
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// Connections returns verified access or a reason and next step when pending.
func (s gpuAllocations) Connections(ctx context.Context, id string) (*GpuAllocationConnections, error) {
	var wire struct {
		GpuAllocationConnections
		Available *bool `json:"available"`
	}
	if err := s.read(ctx, id, "/connections", &wire); err != nil {
		return nil, err
	}
	if wire.Available == nil {
		return nil, &types.SdkError{Message: "missing GPU connection readiness"}
	}
	out := &wire.GpuAllocationConnections
	out.Available = *wire.Available
	if !out.Available {
		// Never expose stale endpoints alongside an explicit not-ready signal.
		out.Primary, out.Nodes = nil, []GpuNodeAccess{}
		return out, nil
	}
	if out.Primary == nil || !out.Primary.valid() || len(out.Nodes) == 0 {
		return nil, &types.SdkError{Message: "incomplete GPU connections"}
	}
	for _, node := range out.Nodes {
		if !node.valid() {
			return nil, &types.SdkError{Message: "incomplete GPU node connection"}
		}
	}
	return out, nil
}

func (n *GpuNodeAccess) valid() bool {
	return validGpuID(n.NodeID) && n.Generation > 0 && n.Rank >= 0 && n.Hostname != "" &&
		(n.SSH == nil || n.SSH.Command != "" && n.SSH.User != "" && n.SSH.Host != "" && n.SSH.Port > 0 && n.SSH.Port <= 65535)
}

// Inventory returns the current connection inventory. Format is "json"
// (the default), "hosts", "ssh-config" or "ansible".
func (s gpuAllocations) Inventory(ctx context.Context, id, format string) (*GpuInventory, error) {
	if format == "" {
		format = "json"
	}
	if !slices.Contains([]string{"json", "hosts", "ssh-config", "ansible"}, format) {
		return nil, &types.SdkError{Message: "invalid GPU inventory format"}
	}
	var out GpuInventory
	if err := s.read(ctx, id, "/inventory?format="+format, &out); err != nil {
		return nil, err
	}
	if out.Format != format || out.Contents == "" {
		return nil, &types.SdkError{Message: "incomplete or mismatched GPU inventory"}
	}
	return &out, nil
}

// Events reads a page of lifecycle events after cursor ("" starts at the
// beginning). Keep the cursor as a string and use ResumeCursor between polls.
// Pause before polling again if NextCursor is nil or echoes cursor on an empty page.
func (s gpuAllocations) Events(ctx context.Context, id, cursor string) (*GpuEvents, error) {
	suffix := "/events"
	if cursor != "" {
		if strings.TrimSpace(cursor) == "" {
			return nil, &types.SdkError{Message: "invalid GPU event cursor"}
		}
		suffix += "?cursor=" + url.QueryEscape(cursor)
	}
	// An explicit null ends pagination. An omitted cursor leaves an invalid
	// empty string, so a partial response cannot silently end the stream.
	out := GpuEvents{NextCursor: new(string)}
	if err := s.read(ctx, id, suffix, &out); err != nil {
		return nil, err
	}
	if next := out.NextCursor; out.Data == nil || next != nil &&
		(strings.TrimSpace(*next) == "" || len(out.Data) > 0 && *next == cursor) {
		return nil, &types.SdkError{Message: "invalid GPU event page or cursor"}
	}
	for _, event := range out.Data {
		if strings.TrimSpace(event.Cursor) == "" || event.At == "" || event.Phase == "" {
			return nil, &types.SdkError{Message: "incomplete GPU event"}
		}
	}
	return &out, nil
}
