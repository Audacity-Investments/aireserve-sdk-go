package aireserveruntime_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"reflect"
	"strings"
	"testing"

	"github.com/Audacity-Investments/aireserve-sdk-go/aireserveruntime"
	"github.com/Audacity-Investments/aireserve-sdk-go/aireserveruntime/types"
)

func vmSelection() aireserveruntime.GpuSelection {
	return aireserveruntime.GpuSelection{
		Environment: "vm", Deployment: "single", PurchasingModel: "on_demand",
		Nodes: 1, GpusPerNode: 1, Accelerator: "H100_80GB", OSProfile: "ubuntu-gpu",
		MinMemoryGb: 80, MinVCPUs: 8, MinRAMGiB: 64, MinBootDiskGiB: 100, MinLocalNVMeGiB: 256,
		PublicIP: "static", MaxHourlyPrice: "12.10",
	}
}

func vmProfile() map[string]any {
	return map[string]any{
		"id": "ubuntu-gpu", "version": "v2", "os": "Linux", "kernel": "6.8", "driver": "580",
		"cuda": "13", "nccl": "2", "toolkit": "13.0", "compiler": "gcc", "providerId": "not-public",
	}
}

func vmPlacement(s aireserveruntime.GpuSelection) map[string]any {
	network := map[string]any{"scope": "independent", "interconnect": nil, "publicIp": "static", "egress": "internet", "peerAccess": "isolated"}
	if s.Deployment == "cluster" {
		network["interconnect"], network["scope"], network["peerAccess"] = s.Interconnect, "private", "cluster"
	}
	total := s.Nodes * s.GpusPerNode
	return map[string]any{
		"environment": s.Environment, "deployment": s.Deployment, "purchasingModel": s.PurchasingModel,
		"accelerator": "H100_80GB", "region": "europe", "storage": nil, "network": network, "imageProfile": vmProfile(),
		"capacityBasis": "pool_count", "availableNodes": 6, "observedAt": "2026-12-17T19:00:00Z", "estimatedMinutes": 8,
		"hardware": map[string]any{
			"family": "H100", "reportedMemoryGbPerGpu": 80, "nodes": s.Nodes, "gpusPerNode": s.GpusPerNode, "totalGpus": total,
			"vcpus": 12, "ramGiB": 128, "bootDiskGiB": 120, "bootDiskClass": "ssd", "localNvmeGiB": 512, "sku": "not-public",
		},
		"capabilities": map[string]any{
			"ssh": true, "events": true, "logs": false, "exec": false, "console": false, "metrics": false,
			"actions": []string{"reboot", "replace"}, "labels": true, "startupScript": true, "maintainTarget": s.Deployment == "fleet",
		},
		"price": map[string]any{
			"computeUsdPerHour": fmt.Sprintf("%d.000000", 2*total), "bootAndNetworkUsdPerHour": "0.100000",
			"storageUsdPerHour": "0.000000", "totalRunningUsdPerHour": fmt.Sprintf("%d.100000", 2*total),
			"afterTerminateUsdPerHour": "0.000000", "perGpuUsdPerHour": "2.000000",
			"minimumBillingSeconds": 60, "poweredOffUsdPerHour": nil, "egressUsdPerGb": "0.010000",
			"maxHourlyPrice": s.MaxHourlyPrice,
		},
	}
}

func TestGpuVMSearchPreservesRequirementsAndFacets(t *testing.T) {
	s := vmSelection()
	row := vmPlacement(s)
	row["status"], row["reason"], row["next"], row["expiresAt"] = "available", "eligible", "Quote.", "2026-12-17T19:01:00Z"
	facets := searchFacets()
	facets["memoryGb"], facets["publicIps"], facets["maintainTarget"] = []int{80}, []string{"static", "dynamic"}, false
	client, rs := newRouteServer(t, map[string]func(http.ResponseWriter, *http.Request){
		"POST /v1/gpu/offers/search": gpuJSON(200, map[string]any{
			"coverage": "partial", "matches": []any{row}, "excluded": []any{}, "alternatives": []any{}, "facets": facets,
		}),
	})
	got, err := client.Gpu.Offers.Search(context.Background(), &s)
	if err != nil || got.Coverage != "partial" || len(got.Matches) != 1 {
		t.Fatalf("search: %+v, %v", got, err)
	}
	req := rs.last()
	if req.Headers.Get("Idempotency-Key") != "" || req.Body["minVcpus"] != float64(8) || req.Body["minRamGiB"] != float64(64) ||
		req.Body["minBootDiskGiB"] != float64(100) || req.Body["minLocalNvmeGiB"] != float64(256) || req.Body["publicIp"] != "static" {
		t.Fatalf("VM requirements not sent: %v", req.Body)
	}
	if !reflect.DeepEqual(got.Facets.MemoryGb, []int{80}) || !reflect.DeepEqual(got.Facets.PublicIPs, []string{"static", "dynamic"}) ||
		got.Facets.MaintainTarget == nil || *got.Facets.MaintainTarget {
		t.Fatalf("facets: %+v", got.Facets)
	}
	m := got.Matches[0]
	if *m.Hardware.VCPUs != 12 || *m.Hardware.RAMGiB != 128 || *m.Hardware.BootDiskGiB != 120 ||
		m.Hardware.BootDiskClass != "ssd" || *m.Hardware.LocalNVMeGiB != 512 ||
		m.Network.PublicIP != "static" || m.Network.Egress != "internet" || m.Network.PeerAccess != "isolated" ||
		!*m.Capabilities.Labels || !*m.Capabilities.StartupScript || *m.Capabilities.MaintainTarget {
		t.Fatalf("VM attributes: %+v", m)
	}
}

func TestGpuInvalidSelectionsDoNotReachTheGateway(t *testing.T) {
	client, rs := newRouteServer(t, nil)
	for name, change := range map[string]func(*aireserveruntime.GpuSelection){
		"omitted market": func(s *aireserveruntime.GpuSelection) { s.PurchasingModel = "" },
		"unknown market": func(s *aireserveruntime.GpuSelection) { s.PurchasingModel = "other" },
		"spot cluster": func(s *aireserveruntime.GpuSelection) {
			s.Deployment, s.Nodes, s.Interconnect, s.PurchasingModel = "cluster", 2, "private_network", "spot"
		},
		"container VM constraints": func(s *aireserveruntime.GpuSelection) { s.Environment, s.OSProfile = "container", "" },
		"physical VM constraints":  func(s *aireserveruntime.GpuSelection) { s.Environment = "bare_metal" },
		"negative cpu":             func(s *aireserveruntime.GpuSelection) { s.MinVCPUs = -1 },
		"negative ram":             func(s *aireserveruntime.GpuSelection) { s.MinRAMGiB = -1 },
		"negative boot":            func(s *aireserveruntime.GpuSelection) { s.MinBootDiskGiB = -1 },
		"negative nvme":            func(s *aireserveruntime.GpuSelection) { s.MinLocalNVMeGiB = -1 },
		"invalid address":          func(s *aireserveruntime.GpuSelection) { s.PublicIP = "both" },
		"invalid limit":            func(s *aireserveruntime.GpuSelection) { s.MaxHourlyPrice = "0.000000" },
		"invalid precision":        func(s *aireserveruntime.GpuSelection) { s.MaxHourlyPrice = "1.0000001" },
		"container image":          func(s *aireserveruntime.GpuSelection) { s.Image = "image" },
		"not a fleet":              func(s *aireserveruntime.GpuSelection) { s.MinReadyNodes = 1 },
		"multiple storage sizes": func(s *aireserveruntime.GpuSelection) {
			s.Storage = &aireserveruntime.GpuSelectionStorage{Class: "disk", SizeGiB: 10, MinGiB: 5}
		},
	} {
		t.Run(name, func(t *testing.T) {
			s := vmSelection()
			change(&s)
			var sdk *types.SdkError
			if _, err := client.Gpu.Offers.Search(context.Background(), &s); !errors.As(err, &sdk) || sdk.Retryable || rs.count() != 0 {
				t.Fatalf("invalid selection: %v after %d requests", err, rs.count())
			}
		})
	}
}

func gpuFailure() map[string]any {
	return map[string]any{
		"code": "no_capacity", "actor": "provider", "message": "No stock.", "next": "Try a different size.",
		"phase": "verifying", "reason": "insufficient_nodes", "reference": "ref-1",
		"retryable": true, "retryAfterSeconds": 90, "billingImpact": "No new charges.",
		"memberIds": []string{"node-1"}, "alternatives": []any{vmSelection()},
	}
}

func TestGpuDiagnosticsSurviveGetWaitAndRefusal(t *testing.T) {
	failure := gpuFailure()
	client, _ := newRouteServer(t, map[string]func(http.ResponseWriter, *http.Request){
		"GET /v1/gpu/operations/op": gpuJSON(200, map[string]any{
			"id": "op", "operationId": "op", "resourceId": "f", "resourceType": "fleet", "status": "failed", "failure": failure,
		}),
		"POST /v1/gpu/offers/search": gpuJSON(409, map[string]any{
			"error": map[string]any{"code": failure["code"], "message": failure["message"], "details": failure},
		}),
	})
	ctx := context.Background()
	record, err := client.Gpu.Operations.Get(ctx, "op")
	if err != nil || record.Failure == nil {
		t.Fatalf("operation: %+v, %v", record, err)
	}
	f := record.Failure
	if f.Code != "no_capacity" || f.Phase != "verifying" || f.Reason != "insufficient_nodes" || f.Reference != "ref-1" ||
		f.Next != "Try a different size." || f.BillingImpact != "No new charges." || !*f.Retryable || *f.RetryAfterSeconds != 90 ||
		!reflect.DeepEqual(f.MemberIDs, []string{"node-1"}) || !reflect.DeepEqual(f.Alternatives, []aireserveruntime.GpuSelection{vmSelection()}) {
		t.Fatalf("diagnostic: %+v", f)
	}
	_, err = client.Gpu.Operations.Wait(ctx, "op", nil)
	var failed *types.OperationFailedError
	if !errors.As(err, &failed) || failed.OperationID != "op" || failed.ResourceID != "f" || failed.ResourceType != "fleet" ||
		!reflect.DeepEqual(failed.Failure, (*types.OperationFailure)(f)) {
		t.Fatalf("lost failure while polling: %#v", err)
	}
	s := vmSelection()
	_, err = client.Gpu.Offers.Search(ctx, &s)
	var refusal *types.NoCapacityError
	if !errors.As(err, &refusal) || len(refusal.Alternatives) != 0 || !reflect.DeepEqual(refusal.Failure, failed.Failure) {
		t.Fatalf("lost refusal details: %#v", err)
	}
}

func TestGpuNonDiagnosticRefusalsRetainTypedErrorAndRawDetails(t *testing.T) {
	for name, details := range map[string]any{
		"string": "in use", "number": float64(2), "array": []any{"retry"}, "empty": map[string]any{},
		"volume only": map[string]any{"volumeId": vmID},
		"unusable":    map[string]any{"phase": true, "retryable": "no", "retryAfterSeconds": float64(-1)},
	} {
		t.Run(name, func(t *testing.T) {
			client, _ := newRouteServer(t, map[string]func(http.ResponseWriter, *http.Request){
				"DELETE /v1/gpu/volumes/" + vmID: gpuJSON(409, map[string]any{
					"error": map[string]any{"code": "volume_in_use", "message": "Attached.", "details": details},
				}),
			})
			_, err := client.Gpu.Volumes.Delete(context.Background(), vmID, nil)
			var refusal *types.ValidationException
			if !errors.As(err, &refusal) || refusal.Failure != nil || refusal.ErrorCode != "volume_in_use" ||
				!reflect.DeepEqual(refusal.Details, details) || !strings.Contains(refusal.RawBody, `"details":`) {
				t.Fatalf("unexpected refusal: %#v", err)
			}
		})
	}
}

func TestGpuLegacyVolumeRefusalIsNotAnAllocationFailure(t *testing.T) {
	details := map[string]any{
		"reason": "volume_location", "volumeId": vmID, "volumeRegion": "canada",
		"alternatives": []any{map[string]any{"region": "europe", "totalRunningUsdPerHour": "2.100000"}},
	}
	client, _ := newRouteServer(t, map[string]func(http.ResponseWriter, *http.Request){
		"POST /v1/gpu/instances/quote": gpuJSON(409, map[string]any{
			"error": map[string]any{"code": "no_capacity", "message": "Wrong location.", "details": details},
		}),
	})
	_, err := client.Gpu.Instances.Quote(context.Background(), &aireserveruntime.InstanceRequest{Accelerator: "H100_80GB", VolumeID: vmID})
	var refusal *types.NoCapacityError
	if !errors.As(err, &refusal) || refusal.Failure != nil || refusal.Reason != "volume_location" ||
		len(refusal.Alternatives) != 1 || !reflect.DeepEqual(refusal.Details, details) {
		t.Fatalf("unexpected legacy refusal: %#v", err)
	}
}

func TestGpuRefusalKeepsValidDiagnosticsBesideMalformedFields(t *testing.T) {
	details := map[string]any{
		"phase": 7, "reason": "insufficient_nodes", "reference": "ref-1", "retryable": false, "retryAfterSeconds": 0,
		"memberIds": []any{false, "node-1"}, "cheapestEligibleUsdPerHour": "1.000000",
		"alternatives": []any{"malformed", vmSelection(), map[string]string{"region": "canada", "totalRunningUsdPerHour": "1.000000"}},
	}
	client, _ := newRouteServer(t, map[string]func(http.ResponseWriter, *http.Request){
		"POST /v1/gpu/machines/quote": gpuJSON(409, map[string]any{
			"success": false, "error": map[string]any{"code": "no_capacity", "message": "No stock.", "details": details},
		}),
	})
	s := vmSelection()
	_, err := client.Gpu.Machines.Quote(context.Background(), &s)
	var refusal *types.NoCapacityError
	if !errors.As(err, &refusal) || refusal.Failure == nil || refusal.Reason != "insufficient_nodes" ||
		refusal.CheapestEligibleUsdPerHour != "1.000000" || len(refusal.Alternatives) != 1 {
		t.Fatalf("lost typed capacity details: %#v", err)
	}
	f := refusal.Failure
	if f.Code != "no_capacity" || f.Message != "No stock." || f.Phase != "" || f.Reference != "ref-1" ||
		f.Retryable == nil || *f.Retryable || f.RetryAfterSeconds == nil || *f.RetryAfterSeconds != 0 ||
		!reflect.DeepEqual(f.MemberIDs, []string{"node-1"}) || !reflect.DeepEqual(f.Alternatives, []aireserveruntime.GpuSelection{s}) {
		t.Fatalf("lost valid diagnostics: %+v", f)
	}
}

func TestGpuBadDiagnosticsCannotHideATerminalFailure(t *testing.T) {
	bad := map[string]string{"internal": "not-public"}
	failure := gpuFailure()
	failure["phase"], failure["retryable"], failure["retryAfterSeconds"] = bad, "unknown", -1
	failure["memberIds"], failure["alternatives"] = []any{bad, "node-1"}, []any{bad, vmSelection()}
	client, _ := newRouteServer(t, map[string]func(http.ResponseWriter, *http.Request){
		"GET /v1/gpu/operations/op": gpuJSON(200, map[string]any{"status": "failed", "failure": failure}),
		"GET /v1/gpu/operations/cancel": gpuJSON(200, map[string]any{
			"status": "cancelled", "errorMessage": "Cancelled.", "failure": map[string]any{"code": bad},
		}),
	})
	var failed *types.OperationFailedError
	_, err := client.Gpu.Operations.Wait(context.Background(), "op", nil)
	if !errors.As(err, &failed) || failed.Failure == nil || failed.Message != "No stock." {
		t.Fatalf("expected terminal failure: %v", err)
	}
	f := failed.Failure
	encoded, _ := json.Marshal(f)
	if f.Phase != "" || f.Retryable != nil || f.RetryAfterSeconds != nil || len(f.MemberIDs) != 1 ||
		len(f.Alternatives) != 1 || strings.Contains(string(encoded), "not-public") {
		t.Fatalf("bad diagnostics: %s", encoded)
	}
	_, err = client.Gpu.Operations.Wait(context.Background(), "cancel", nil)
	if !errors.As(err, &failed) || failed.Failure != nil || failed.Message != "Cancelled." {
		t.Fatalf("lost cancellation: %v", err)
	}
}

func TestGpuOperationPreservesDiagnosticsWithoutCode(t *testing.T) {
	for _, tc := range []struct {
		name    string
		details map[string]any
		want    *types.OperationFailure
		message string
	}{
		{"message", map[string]any{"message": "Quota exhausted."}, &types.OperationFailure{Message: "Quota exhausted."}, "Quota exhausted."},
		{"reference", map[string]any{"code": 5, "reference": "ref-1"}, &types.OperationFailure{Reference: "ref-1"}, "GPU operation failed"},
		{"next", map[string]any{"next": "Choose fewer nodes."}, &types.OperationFailure{Next: "Choose fewer nodes."}, "GPU operation failed"},
		{"reason", map[string]any{"reason": "no_stock"}, &types.OperationFailure{Reason: "no_stock"}, "GPU operation failed"},
		{"empty", map[string]any{}, nil, "GPU operation failed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			client, _ := newRouteServer(t, map[string]func(http.ResponseWriter, *http.Request){
				"GET /v1/gpu/operations/op": gpuJSON(200, map[string]any{"status": "failed", "failure": tc.details}),
			})
			_, err := client.Gpu.Operations.Wait(context.Background(), "op", nil)
			var failed *types.OperationFailedError
			if !errors.As(err, &failed) || failed.Message != tc.message || !reflect.DeepEqual(failed.Failure, tc.want) {
				t.Fatalf("unexpected terminal failure: %#v", err)
			}
		})
	}
}
