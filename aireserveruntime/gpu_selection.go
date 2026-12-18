package aireserveruntime

import (
	"regexp"
	"slices"
	"strings"

	"github.com/Audacity-Investments/aireserve-sdk-go/aireserveruntime/types"
)

var (
	gpuFamily  = regexp.MustCompile(`^[A-Za-z0-9_ ]{1,40}$`)
	gpuProfile = regexp.MustCompile(`^[a-z0-9][a-z0-9.-]{0,79}$`)
)

// Discovery can omit an accelerator and a price ceiling. A quote has stricter
// requirements. Neither path defaults, changes, or retries a purchase model.
func validateGpuSelection(s *GpuSelection) error {
	if s == nil || !slices.Contains([]string{"vm", "container", "bare_metal"}, s.Environment) {
		return &types.SdkError{Message: "choose a GPU environment"}
	}
	switch s.PurchasingModel {
	case "on_demand":
	case "spot":
		if s.Environment != "vm" || (s.Deployment != "single" && s.Deployment != "fleet") {
			return &types.SdkError{Message: "spot requires a single VM or VM fleet"}
		}
	default:
		return &types.SdkError{Message: "choose an explicit GPU purchasing model: on_demand or spot"}
	}
	if !slices.Contains([]string{"single", "fleet", "cluster"}, s.Deployment) ||
		s.Nodes < 1 || s.Nodes > 1024 || (s.Deployment == "single") != (s.Nodes == 1) ||
		s.GpusPerNode < 1 || s.GpusPerNode > 16 {
		return &types.SdkError{Message: "invalid GPU deployment, node count or GPUs per node"}
	}
	if (s.Deployment == "cluster") != (s.Interconnect != "") ||
		(s.Interconnect != "" && !slices.Contains([]string{"private_network", "rdma", "infiniband", "roce"}, s.Interconnect)) {
		return &types.SdkError{Message: "choose an interconnect for clusters only"}
	}
	if (s.Deployment != "fleet" && (s.MinReadyNodes != 0 || s.MaintainTarget != nil)) ||
		s.MinReadyNodes < 0 || s.MinReadyNodes > s.Nodes {
		return &types.SdkError{Message: "partial readiness and replenishment require a valid fleet target"}
	}
	if s.MaintainTarget != nil && *s.MaintainTarget && s.PurchasingModel != "spot" {
		return &types.SdkError{Message: "automatic replacement is only available for a spot VM fleet"}
	}
	if s.AcceleratorFamily != "" && (s.Accelerator != "" || !gpuFamily.MatchString(strings.TrimSpace(s.AcceleratorFamily))) {
		return &types.SdkError{Message: "choose one accelerator or accelerator family"}
	}
	if s.MaxHourlyPrice != "" && (!gpuSearchBudget.MatchString(s.MaxHourlyPrice) || gpuMicros(s.MaxHourlyPrice) == 0) {
		return &types.SdkError{Message: "MaxHourlyPrice must be positive decimal USD with up to six fractional digits"}
	}
	if s.MinMemoryGb < 0 || s.MinMemoryGb > 2048 || s.DiskGb < 0 || s.DiskGb > 1024 {
		return &types.SdkError{Message: "invalid GPU memory or container disk size"}
	}
	if (s.Environment != "container" && (s.Image != "" || s.DiskGb != 0)) ||
		(s.OSProfile != "" && (s.Environment == "container" || !gpuProfile.MatchString(s.OSProfile))) {
		return &types.SdkError{Message: "use Image and DiskGb for containers, OSProfile for machines"}
	}
	if s.Environment != "vm" && (s.MinVCPUs != 0 || s.MinRAMGiB != 0 || s.MinBootDiskGiB != 0 || s.MinLocalNVMeGiB != 0 || s.PublicIP != "") {
		return &types.SdkError{Message: "vCPU, RAM, boot disk, local NVMe and public IP requirements are VM-only"}
	}
	if s.MinVCPUs < 0 || s.MinVCPUs > 4096 || !validOptionalGiB(s.MinRAMGiB) ||
		!validOptionalGiB(s.MinBootDiskGiB) || !validOptionalGiB(s.MinLocalNVMeGiB) ||
		(s.PublicIP != "" && s.PublicIP != "static" && s.PublicIP != "dynamic") {
		return &types.SdkError{Message: "choose positive VM sizes and a static or dynamic public IP"}
	}
	if disk := s.Storage; disk != nil {
		if (disk.Class != "disk" && disk.Class != "shared") ||
			(s.Deployment == "fleet" && (disk.Class != "disk" || disk.VolumeID != "")) ||
			(s.Deployment == "cluster" && disk.Class != "shared") {
			return &types.SdkError{Message: "use independent disks for fleets and shared storage for clusters"}
		}
		choices := 0
		for _, supplied := range []bool{disk.SizeGiB != 0, disk.MinGiB != 0, disk.VolumeID != ""} {
			if supplied {
				choices++
			}
		}
		if choices != 1 || !validOptionalGiB(disk.SizeGiB) || !validOptionalGiB(disk.MinGiB) ||
			(disk.VolumeID != "" && strings.TrimSpace(disk.VolumeID) == "") {
			return &types.SdkError{Message: "choose exactly one positive SizeGiB, MinGiB or VolumeID"}
		}
	}
	return nil
}

func validOptionalGiB(size int) bool { return size >= 0 && size <= 10_000_000 }
