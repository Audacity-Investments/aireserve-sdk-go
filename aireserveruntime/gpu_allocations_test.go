package aireserveruntime_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/Audacity-Investments/aireserve-sdk-go/aireserveruntime"
	"github.com/Audacity-Investments/aireserve-sdk-go/aireserveruntime/types"
)

const (
	vmID  = "d7011a6a-455b-4337-ac39-8f9a57ba5599"
	vmKey = "d7011a6a-455b-4337-ac39-8f9a57ba559b"
	vmAt  = "2026-12-17T19:10:00Z"
)

func vmQuote(s aireserveruntime.GpuSelection, kind string) map[string]any {
	q := vmPlacement(s)
	q["kind"], q["selection"], q["quoteId"], q["expiresAt"] = kind, s, "signed.quote", vmAt
	return q
}

func vmReceipt(kind, operationID string) map[string]any {
	return map[string]any{
		"accepted": true, "status": "accepted", "resourceType": kind, "resourceId": vmID, "operationId": operationID,
	}
}

func vmAllocation(s aireserveruntime.GpuSelection, kind, status string) map[string]any {
	row := vmPlacement(s)
	row["kind"], row["selection"], row["id"], row["provider"] = kind, s, vmID, "not-public"
	row["name"], row["generation"], row["status"], row["phase"], row["desiredState"] = "trainer", 2, status, status, status
	row["createdAt"], row["readyAt"], row["terminatedAt"], row["checkedAt"] = vmAt, vmAt, nil, vmAt
	row["health"], row["nextActions"], row["failure"] = "healthy", []string{"terminate"}, nil
	nodes := make([]any, s.Nodes)
	for rank := range nodes {
		nodes[rank] = map[string]any{
			"nodeId": fmt.Sprintf("node-%d", rank), "rank": rank, "generation": 3, "hostname": fmt.Sprintf("worker-%d", rank),
			"status": status, "healthy": true, "nextActions": []string{"reboot"}, "startupScript": "succeeded",
			"failure": nil, "privateIp": "not-public", "ssh": map[string]string{"command": "not-public"},
		}
	}
	row["nodes"] = nodes
	row["progress"] = map[string]int{"targetNodes": s.Nodes, "allocatedNodes": s.Nodes, "readyNodes": s.Nodes}
	row["acceptance"] = map[string]any{
		"gpuCount": s.Nodes * s.GpusPerNode, "peerNetworkVerified": true, "fabricVerified": false,
		"ncclBusBandwidthGBps": 440.5, "checkedAt": vmAt,
	}
	row["billing"] = map[string]any{"meteredUsd": "0.001203", "billedSeconds": 2.5, "billingImpact": "Running."}
	if status == "terminated" {
		row["phase"], row["terminatedAt"], row["nextActions"] = "released", vmAt, []string{}
		row["progress"] = map[string]int{"targetNodes": s.Nodes, "allocatedNodes": 0, "readyNodes": 0}
		row["billing"].(map[string]any)["billingImpact"] = "Compute ended."
	}
	return row
}

type allocationAPI interface {
	Quote(context.Context, *aireserveruntime.GpuSelection) (*aireserveruntime.GpuAllocationQuote, error)
	Launch(context.Context, *aireserveruntime.LaunchAllocationInput) (*aireserveruntime.GpuOperation, error)
	Get(context.Context, string) (*aireserveruntime.GpuAllocation, error)
	List(context.Context) ([]aireserveruntime.GpuAllocation, error)
	Terminate(context.Context, string, *string) (*aireserveruntime.GpuOperation, error)
}

func allocationCollection(gpu *aireserveruntime.GpuService, collection string) allocationAPI {
	return map[string]allocationAPI{
		"machines": gpu.Machines, "fleets": gpu.Fleets, "machine-clusters": gpu.MachineClusters,
	}[collection]
}

func TestGpuAllocationLifecycle(t *testing.T) {
	for _, tc := range []struct {
		collection, kind, deployment, market string
	}{
		{"machines", "machine", "single", "on_demand"},
		{"fleets", "fleet", "fleet", "on_demand"},
		{"machine-clusters", "machine_cluster", "cluster", "on_demand"},
		{"machines", "machine", "single", "spot"},
		{"fleets", "fleet", "fleet", "spot"},
	} {
		t.Run(tc.collection+"/"+tc.market, func(t *testing.T) {
			s := vmSelection()
			s.Deployment, s.PurchasingModel = tc.deployment, tc.market
			spot := tc.market == "spot"
			switch tc.deployment {
			case "fleet":
				s.Nodes, s.MinReadyNodes, s.MaintainTarget = 3, 2, &spot
			case "cluster":
				s.Nodes, s.Interconnect = 2, "private_network"
			}
			path := "/v1/gpu/" + tc.collection
			quote := vmQuote(s, tc.kind)
			accepted := vmReceipt(tc.kind, "op")
			rate := quote["price"].(map[string]any)["totalRunningUsdPerHour"]
			accepted["price"] = map[string]any{"usdPerHour": rate, "totalRunningUsdPerHour": rate, "quotedUsdPerHour": rate}
			var released atomic.Bool
			client, rs := newRouteServer(t, map[string]func(http.ResponseWriter, *http.Request){
				"POST " + path + "/quote": gpuJSON(200, quote),
				"POST " + path:            gpuJSON(202, accepted),
				"GET /v1/gpu/operations/op": gpuJSON(200, map[string]any{
					"id": "op", "operationId": "op", "resourceId": vmID, "resourceType": tc.kind, "status": "succeeded",
				}),
				"GET " + path + "/" + vmID: func(w http.ResponseWriter, r *http.Request) {
					status := "running"
					if released.Load() {
						status = "terminated"
					}
					gpuJSON(200, vmAllocation(s, tc.kind, status))(w, r)
				},
				"DELETE " + path + "/" + vmID: func(w http.ResponseWriter, r *http.Request) {
					released.Store(true)
					gpuJSON(202, vmReceipt(tc.kind, "op-end"))(w, r)
				},
				"GET /v1/gpu/operations/op-end": gpuJSON(200, map[string]string{"status": "succeeded"}),
			})
			api := allocationCollection(client.Gpu, tc.collection)
			ctx := context.Background()
			q, err := api.Quote(ctx, &s)
			if err != nil || q.QuoteID != "signed.quote" || q.Kind != tc.kind || q.ImageProfile.Driver != "580" ||
				q.Price.TotalRunningUsdPerHour != rate || q.Price.MinimumBillingSeconds != 60 || !reflect.DeepEqual(q.Selection, s) {
				t.Fatalf("quote: %+v, %v", q, err)
			}
			req := rs.last()
			if req.Headers.Get("Idempotency-Key") != "" || req.Body["purchasingModel"] != tc.market ||
				req.Body["maxHourlyPrice"] != s.MaxHourlyPrice || req.Body["minRamGiB"] != float64(64) ||
				(tc.deployment == "fleet" && (req.Body["maintainTarget"] != spot || req.Body["minReadyNodes"] != float64(2))) {
				t.Fatalf("incorrect quote request: %+v", req)
			}
			op, err := api.Launch(ctx, &aireserveruntime.LaunchAllocationInput{
				QuoteID: q.QuoteID, Name: "trainer", SSHKeyIDs: []string{vmKey}, StartupScript: "echo ready",
				Labels: map[string]string{"cost_center": "training-1"}, InterruptionAcknowledged: spot,
				MinimumBillingAcknowledged: true, IdempotencyKey: "intent:123",
			})
			if err != nil || op.ID != "op" || op.ResourceID != vmID || op.ResourceType != tc.kind || op.Price.TotalRunningUsdPerHour != rate {
				t.Fatalf("receipt: %+v, %v", op, err)
			}
			want := map[string]any{
				"quoteId": q.QuoteID, "name": "trainer", "sshKeyIds": []any{vmKey}, "startupScript": "echo ready",
				"labels": map[string]any{"cost_center": "training-1"}, "minimumBillingAcknowledged": true,
			}
			if spot {
				want["interruptionAcknowledged"] = true
			}
			if req = rs.last(); !reflect.DeepEqual(req.Body, want) || req.Headers.Get("Idempotency-Key") != "intent:123" || op.IdempotencyKey != "intent:123" {
				t.Fatalf("launch: %+v", req)
			}
			if _, err := op.Wait(ctx, nil); err == nil || rs.count() != 2 {
				t.Fatalf("wrong waiter reached the gateway: %v", err)
			}
			row, err := op.WaitAllocation(ctx, nil)
			if err != nil || row.ID != vmID || row.Status != "running" || row.Progress.ReadyNodes != s.Nodes ||
				row.Billing.MeteredUsd != "0.001203" || row.Billing.BilledSeconds != 2.5 || *row.Acceptance.NCCLBusBandwidthGBps != 440.5 ||
				row.Nodes[0].Generation != 3 || row.Nodes[0].StartupScript != "succeeded" || len(row.Nodes) != s.Nodes || rs.count() != 4 {
				t.Fatalf("readback: %+v, %v", row, err)
			}
			if raw, _ := json.Marshal(row); strings.Contains(string(raw), "not-public") {
				t.Fatal("access or private metadata leaked through resource inspection")
			}
			release, err := api.Terminate(ctx, row.ID, nil)
			if err != nil || release.Price != nil || release.IdempotencyKey == "" {
				t.Fatalf("terminate: %+v, %v", release, err)
			}
			if req = rs.last(); req.Method != "DELETE" || req.Body != nil || req.Headers.Get("Content-Type") != "" ||
				req.Headers.Get("Idempotency-Key") != release.IdempotencyKey {
				t.Fatalf("teardown request: %+v", req)
			}
			final, err := release.WaitAllocation(ctx, nil)
			if err != nil || final.Status != "terminated" || final.TerminatedAt == nil || final.Billing.BillingImpact != "Compute ended." || rs.count() != 7 {
				t.Fatalf("confirmed release: %+v, %v", final, err)
			}
		})
	}
}

func TestGpuSpotQuotesCannotChangeMarketShapeOrCeiling(t *testing.T) {
	s := vmSelection()
	s.PurchasingModel = "spot"
	for name, change := range map[string]func(map[string]any){
		"changed market":    func(q map[string]any) { q["purchasingModel"] = "on_demand" },
		"changed selection": func(q map[string]any) { q["selection"] = vmSelection() },
		"other shape":       func(q map[string]any) { q["hardware"].(map[string]any)["vcpus"] = 1 },
		"other IP":          func(q map[string]any) { q["network"].(map[string]any)["publicIp"] = "dynamic" },
		"other product":     func(q map[string]any) { q["kind"] = "fleet" },
		"invalid ID":        func(q map[string]any) { q["quoteId"] = " " },
		"missing rate":      func(q map[string]any) { delete(q["price"].(map[string]any), "poweredOffUsdPerHour") },
		"over cap": func(q map[string]any) {
			p := q["price"].(map[string]any)
			p["computeUsdPerHour"], p["perGpuUsdPerHour"], p["totalRunningUsdPerHour"] = "12.000001", "12.000001", "12.100001"
		},
		"increased limit": func(q map[string]any) { q["price"].(map[string]any)["maxHourlyPrice"] = "12.11" },
		"decreased limit": func(q map[string]any) { q["price"].(map[string]any)["maxHourlyPrice"] = "12.09" },
	} {
		t.Run(name, func(t *testing.T) {
			q := vmQuote(s, "machine")
			change(q)
			client, rs := newRouteServer(t, map[string]func(http.ResponseWriter, *http.Request){
				"POST /v1/gpu/machines/quote": gpuJSON(200, q),
			})
			got, err := client.Gpu.Machines.Quote(context.Background(), &s)
			var sdk *types.SdkError
			if got != nil || !errors.As(err, &sdk) || sdk.Retryable || rs.count() != 1 || rs.last().Body["purchasingModel"] != "spot" {
				t.Fatalf("unexpected quote or fallback: %+v, %v", got, err)
			}
		})
	}
}

func TestGpuQuoteExcludesOnlyTheExistingVolumeFromTheLimit(t *testing.T) {
	s := vmSelection()
	s.MaxHourlyPrice = "2.10"
	s.Storage = &aireserveruntime.GpuSelectionStorage{Class: "disk", VolumeID: vmID}
	for _, volume := range []string{vmID, "another-volume"} {
		q := vmQuote(s, "machine")
		q["storage"] = map[string]any{
			"class": "disk", "volumeId": volume, "requestedGiB": 100, "allocatedGiB": 128, "billableGiB": 128,
			"stepGiB": 32, "mountPath": "/data", "growable": true, "scope": "per_machine", "survivesTerminate": true,
		}
		p := q["price"].(map[string]any)
		p["storageUsdPerHour"], p["afterTerminateUsdPerHour"], p["totalRunningUsdPerHour"] = "0.250000", "0.250000", "2.350000"
		client, rs := newRouteServer(t, map[string]func(http.ResponseWriter, *http.Request){
			"POST /v1/gpu/machines/quote": gpuJSON(200, q),
		})
		got, err := client.Gpu.Machines.Quote(context.Background(), &s)
		if volume != vmID {
			if err == nil || got != nil {
				t.Fatal("unrelated storage was excluded from the hourly ceiling")
			}
			continue
		}
		if err != nil || got.Storage == nil || !got.Storage.SurvivesTerminate || got.Storage.BillableGiB != 128 ||
			got.Price.AfterTerminateUsdPerHour != "0.250000" || rs.last().Body["storage"].(map[string]any)["volumeId"] != vmID {
			t.Fatalf("existing storage: %+v, %v", got, err)
		}
	}
}

func TestGpuNodeActionsAndFleetResize(t *testing.T) {
	s := vmSelection()
	s.Nodes, s.Deployment = 3, "fleet"
	quote := vmQuote(s, "fleet")
	// A resize from two workers to three needs only one new worker in stock.
	quote["resizeFleetId"], quote["availableNodes"] = vmID, 1
	client, rs := newRouteServer(t, map[string]func(http.ResponseWriter, *http.Request){
		"POST /v1/gpu/machines/" + vmID + "/actions":                      gpuJSON(202, vmReceipt("machine", "action")),
		"POST /v1/gpu/fleets/" + vmID + "/nodes/node-0/actions":           gpuJSON(202, vmReceipt("fleet", "action")),
		"POST /v1/gpu/machine-clusters/" + vmID + "/nodes/node-1/actions": gpuJSON(202, vmReceipt("machine_cluster", "action")),
		"POST /v1/gpu/fleets/quote":                                       gpuJSON(200, quote),
		"PATCH /v1/gpu/fleets/" + strings.ToUpper(vmID):                   gpuJSON(202, vmReceipt("fleet", "resize")),
	})
	ctx := context.Background()
	gpu := client.Gpu
	keys := make(map[string]bool)
	for kind, run := range map[string]func(*aireserveruntime.GpuNodeActionInput) (*aireserveruntime.GpuOperation, error){
		"machine": func(in *aireserveruntime.GpuNodeActionInput) (*aireserveruntime.GpuOperation, error) {
			return gpu.Machines.Action(ctx, vmID, in)
		},
		"fleet": func(in *aireserveruntime.GpuNodeActionInput) (*aireserveruntime.GpuOperation, error) {
			return gpu.Fleets.NodeAction(ctx, vmID, "node-0", in)
		},
		"machine_cluster": func(in *aireserveruntime.GpuNodeActionInput) (*aireserveruntime.GpuOperation, error) {
			return gpu.MachineClusters.NodeAction(ctx, vmID, "node-1", in)
		},
	} {
		for _, action := range []string{"start", "stop", "reboot", "power_off", "power_on", "replace", "rebuild"} {
			t.Run(kind+"/"+action, func(t *testing.T) {
				input := &aireserveruntime.GpuNodeActionInput{Action: action, ExpectedGeneration: 3}
				want := map[string]any{"action": action, "expectedGeneration": float64(3)}
				if action == "replace" || action == "rebuild" {
					input.DataLossAcknowledged, want["dataLossAcknowledged"] = true, true
				}
				if action == "reboot" {
					input.IdempotencyKey = "reboot:" + kind
				}
				op, err := run(input)
				if err != nil {
					t.Fatal(err)
				}
				req := rs.last()
				key := req.Headers.Get("Idempotency-Key")
				if key == "" || keys[key] || key != op.IdempotencyKey ||
					(input.IdempotencyKey != "" && key != input.IdempotencyKey) ||
					op.ResourceType != kind || !reflect.DeepEqual(req.Body, want) {
					t.Fatalf("action receipt %+v does not match request %+v", op, req)
				}
				keys[key] = true
			})
		}
	}
	q, err := gpu.Fleets.QuoteResize(ctx, " "+strings.ToUpper(vmID)+" ", &s)
	if err != nil || q.ResizeFleetID != vmID || q.AvailableNodes == nil || *q.AvailableNodes != 1 ||
		rs.last().Body["resizeFleetId"] != strings.ToUpper(vmID) || rs.last().Body["nodes"] != float64(3) {
		t.Fatalf("resize quote: %+v, %v", q, err)
	}
	op, err := gpu.Fleets.Resize(ctx, strings.ToUpper(vmID), &aireserveruntime.ResizeFleetInput{
		QuoteID: q.QuoteID, ExpectedGeneration: 2, DataLossAcknowledged: true, IdempotencyKey: "resize:once",
	})
	req := rs.last()
	if err != nil || op.ResourceID != vmID || op.IdempotencyKey != "resize:once" || req.Headers.Get("Idempotency-Key") != op.IdempotencyKey ||
		!reflect.DeepEqual(req.Body, map[string]any{"quoteId": "signed.quote", "expectedGeneration": float64(2), "dataLossAcknowledged": true}) {
		t.Fatalf("resize request: %+v, %v", req, err)
	}
	if _, err := gpu.Fleets.Quote(ctx, &s); err == nil {
		t.Fatal("a resize quote was accepted for a new launch")
	}
}

func TestGpuLabelsAndInvalidRequestsFailBeforeSending(t *testing.T) {
	client, rs := newRouteServer(t, map[string]func(http.ResponseWriter, *http.Request){
		"POST /v1/gpu/machines": gpuJSON(202, vmReceipt("machine", "launch")),
	})
	gpu := client.Gpu
	ctx := context.Background()
	invalid := func(_ any, err error) {
		t.Helper()
		var sdk *types.SdkError
		if !errors.As(err, &sdk) || sdk.Retryable || rs.count() != 0 {
			t.Fatalf("expected a local error, got %v after %d requests", err, rs.count())
		}
	}
	s := vmSelection()
	invalid(gpu.Fleets.Quote(ctx, &s))
	s.PurchasingModel, s.MaxHourlyPrice = "spot", ""
	invalid(gpu.Machines.Quote(ctx, &s))
	s.Deployment, s.Nodes = "fleet", 2
	invalid(gpu.Fleets.Quote(ctx, &s))
	maintain := true
	s.PurchasingModel, s.MaintainTarget, s.MaxHourlyPrice = "on_demand", &maintain, "5.00"
	invalid(gpu.Fleets.Quote(ctx, &s))
	s.MaintainTarget, s.Storage = nil, &aireserveruntime.GpuSelectionStorage{Class: "disk", MinGiB: 100}
	invalid(gpu.Fleets.QuoteResize(ctx, vmID, &s))
	invalid(gpu.Machines.Launch(ctx, &aireserveruntime.LaunchAllocationInput{}))
	invalid(gpu.Machines.Launch(ctx, &aireserveruntime.LaunchAllocationInput{QuoteID: "q", IdempotencyKey: "bad"}))
	invalid(gpu.Machines.Action(ctx, vmID, &aireserveruntime.GpuNodeActionInput{Action: "replace", ExpectedGeneration: 1}))
	invalid(gpu.Machines.Action(ctx, vmID, &aireserveruntime.GpuNodeActionInput{Action: "invalid", ExpectedGeneration: 1}))
	invalid(gpu.Fleets.NodeAction(ctx, vmID, "", &aireserveruntime.GpuNodeActionInput{Action: "stop", ExpectedGeneration: 1}))
	invalid(gpu.MachineClusters.NodeAction(ctx, vmID, "n", &aireserveruntime.GpuNodeActionInput{Action: "rebuild", ExpectedGeneration: 1}))
	invalid(gpu.Fleets.Resize(ctx, vmID, &aireserveruntime.ResizeFleetInput{QuoteID: "q"}))
	invalid(gpu.Machines.Terminate(ctx, "", nil))
	invalid(gpu.Fleets.Get(ctx, ".."))
	invalid(gpu.MachineClusters.Inventory(ctx, vmID, "other"))
	for _, label := range []string{"", "1abc", "A", "two words", "air-test", "air_team", "aireserve", "sk-test", "constructor", "prototype", strings.Repeat("a", 41)} {
		for _, labels := range []map[string]string{{label: "ok"}, {"ok": label}} {
			invalid(gpu.Machines.Launch(ctx, &aireserveruntime.LaunchAllocationInput{QuoteID: "q", Labels: labels}))
		}
	}
	labels := map[string]string{}
	for i := range 9 {
		labels[fmt.Sprintf("tag_%d", i)] = strings.Repeat("b", 40)
	}
	input := &aireserveruntime.LaunchAllocationInput{QuoteID: "q", Labels: labels}
	invalid(gpu.Machines.Launch(ctx, input))
	delete(labels, "tag_8")
	if _, err := gpu.Machines.Launch(ctx, input); err != nil || rs.count() != 1 || len(rs.last().Body["labels"].(map[string]any)) != 8 {
		t.Fatalf("valid boundary labels: %v", err)
	}
}
