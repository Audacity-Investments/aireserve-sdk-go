package aireserveruntime_test

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/Audacity-Investments/aireserve-sdk-go/aireserveruntime/types"
)

func TestGpuMachineImageAndResourceInspection(t *testing.T) {
	const cursor = "a+b/c?d=e&f"
	twoPages := func(row any) func(http.ResponseWriter, *http.Request) {
		return func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Query().Get("cursor") {
			case "":
				gpuJSON(200, map[string]any{"data": []any{}, "nextCursor": cursor})(w, r)
			case cursor:
				gpuJSON(200, map[string]any{"data": []any{row}})(w, r)
			default:
				t.Errorf("corrupt cursor %s", r.URL.RawQuery)
				w.WriteHeader(400)
			}
		}
	}
	s := vmSelection()
	s.Deployment, s.Nodes = "fleet", 2
	fleet := vmAllocation(s, "fleet", "degraded")
	fleet["failure"] = gpuFailure()
	fleet["nodes"].([]any)[0].(map[string]any)["failure"] = gpuFailure()
	client, _ := newRouteServer(t, map[string]func(http.ResponseWriter, *http.Request){
		"GET /v1/gpu/machine-images":   twoPages(vmProfile()),
		"GET /v1/gpu/fleets":           twoPages(fleet),
		"GET /v1/gpu/fleets/" + vmID:   gpuJSON(200, fleet),
		"GET /v1/gpu/machines":         twoPages(fleet),
		"GET /v1/gpu/machine-clusters": gpuJSON(200, map[string]any{"data": []any{}, "nextCursor": "again"}),
	})
	ctx := context.Background()
	images, err := client.Gpu.MachineImages.List(ctx)
	if err != nil || len(images) != 1 || images[0].Version != "v2" || images[0].ID != s.OSProfile || images[0].CUDA != "13" {
		t.Fatalf("machine images: %+v, %v", images, err)
	}
	rows, err := client.Gpu.Fleets.List(ctx)
	if err != nil || len(rows) != 1 || rows[0].ID != vmID || rows[0].Failure == nil || rows[0].Failure.MemberIDs[0] != "node-1" {
		t.Fatalf("fleet list: %+v, %v", rows, err)
	}
	row, err := client.Gpu.Fleets.Get(ctx, vmID)
	if err != nil || row.Nodes[0].Failure == nil || row.Nodes[0].Failure.BillingImpact != "No new charges." ||
		row.Nodes[0].Failure.Alternatives[0].MinBootDiskGiB != 100 {
		t.Fatalf("member failure: %+v, %v", row, err)
	}
	if rows, err := client.Gpu.Machines.List(ctx); rows != nil || err == nil {
		t.Fatal("machine list accepted a fleet")
	}
	if rows, err := client.Gpu.MachineClusters.List(ctx); rows != nil || err == nil {
		t.Fatal("cursor cycle returned a partial list")
	}
}

func TestGpuBillingReadbackDistinguishesZeroFromMissing(t *testing.T) {
	for _, tc := range []struct {
		name, field string
		omit        bool
	}{
		{"zero seconds", "", false},
		{"missing seconds", "billedSeconds", true},
		{"null seconds", "billedSeconds", false},
		{"missing impact", "billingImpact", true},
		{"null impact", "billingImpact", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			row := vmAllocation(vmSelection(), "machine", "running")
			billing := row["billing"].(map[string]any)
			billing["billedSeconds"] = 0
			if tc.omit {
				delete(billing, tc.field)
			} else if tc.field != "" {
				billing[tc.field] = nil
			}
			client, _ := newRouteServer(t, map[string]func(http.ResponseWriter, *http.Request){
				"GET /v1/gpu/machines/" + vmID: gpuJSON(200, row),
			})
			m, err := client.Gpu.Machines.Get(context.Background(), vmID)
			if tc.field == "" {
				if err != nil || m.Billing.BilledSeconds != 0 || m.Billing.BillingImpact != "Running." {
					t.Fatalf("valid zero: %+v, %v", m, err)
				}
			} else {
				var sdk *types.SdkError
				if m != nil || !errors.As(err, &sdk) || sdk.Retryable {
					t.Fatalf("incomplete billing: %+v, %v", m, err)
				}
			}
		})
	}
}

func TestGpuConnectionsAndInventoryRequireCurrentAccess(t *testing.T) {
	const path = "/v1/gpu/machine-clusters/" + vmID
	node := map[string]any{
		"nodeId": "node-1", "rank": 1, "generation": 3, "hostname": "worker-1", "privateIp": "10.0.0.1", "publicIp": nil,
		"ssh": map[string]any{"host": "10.0.0.1", "user": "ubuntu", "port": 22, "command": "ssh worker-1",
			"proxyJump": "ubuntu@192.0.2.1", "hostFingerprint": "SHA256:example"},
	}
	var attempts atomic.Int32
	client, _ := newRouteServer(t, map[string]func(http.ResponseWriter, *http.Request){
		"GET " + path + "/connections": func(w http.ResponseWriter, r *http.Request) {
			body := map[string]any{"available": true, "reason": nil, "next": nil, "primary": node, "nodes": []any{node}}
			if attempts.Add(1) == 1 {
				body["available"], body["reason"], body["next"] = false, "Verifying.", "Retry later."
			}
			gpuJSON(200, body)(w, r)
		},
		"GET " + path + "/inventory": func(w http.ResponseWriter, r *http.Request) {
			gpuJSON(200, map[string]any{"format": r.URL.Query().Get("format"), "contents": "inventory text"})(w, r)
		},
	})
	ctx := context.Background()
	clusters := client.Gpu.MachineClusters
	pending, err := clusters.Connections(ctx, vmID)
	if err != nil || pending.Available || pending.Primary != nil || len(pending.Nodes) != 0 ||
		*pending.Reason != "Verifying." || *pending.Next != "Retry later." {
		t.Fatalf("stale access: %+v, %v", pending, err)
	}
	ready, err := clusters.Connections(ctx, vmID)
	if err != nil || !ready.Available || ready.Primary == nil || ready.Primary.PublicIP != nil || len(ready.Nodes) != 1 ||
		*ready.Primary.PrivateIP != "10.0.0.1" || ready.Primary.SSH.Command != "ssh worker-1" ||
		ready.Primary.SSH.ProxyJump != "ubuntu@192.0.2.1" || ready.Nodes[0].SSH.HostFingerprint != "SHA256:example" {
		t.Fatalf("ready access: %+v, %v", ready, err)
	}
	for _, format := range []string{"", "hosts", "ssh-config", "ansible"} {
		got, err := clusters.Inventory(ctx, vmID, format)
		if format == "" {
			format = "json"
		}
		if err != nil || got.Format != format || got.Contents != "inventory text" {
			t.Fatalf("%s inventory: %+v, %v", format, got, err)
		}
	}
}

func TestGpuIncompleteImagesAccessAndInventoryAreNotUsable(t *testing.T) {
	client, _ := newRouteServer(t, map[string]func(http.ResponseWriter, *http.Request){
		"GET /v1/gpu/machine-images": gpuJSON(200, map[string]any{
			"data": []any{vmProfile(), map[string]string{"id": "missing-version"}},
		}),
		"GET /v1/gpu/machines/m/connections": gpuJSON(200, map[string]any{
			"available": true, "primary": map[string]any{}, "nodes": []any{nil},
		}),
		"GET /v1/gpu/machines/m/inventory": gpuJSON(200, map[string]any{"format": "json", "contents": "[]"}),
	})
	ctx := context.Background()
	if profiles, err := client.Gpu.MachineImages.List(ctx); profiles != nil || err == nil {
		t.Fatal("incomplete profile returned a partial list")
	}
	if access, err := client.Gpu.Machines.Connections(ctx, "m"); access != nil || err == nil {
		t.Fatal("empty endpoints were marked ready")
	}
	if inventory, err := client.Gpu.Machines.Inventory(ctx, "m", "hosts"); inventory != nil || err == nil {
		t.Fatal("inventory format mismatch")
	}
}

func TestGpuEventsResumeAfterEmptyPagesWithoutLosingPrecision(t *testing.T) {
	const c1, c2 = "9007199254740992", "9007199254740993"
	event := func(cursor string) map[string]any {
		return map[string]any{"at": vmAt, "phase": "verifying", "message": "Checking.", "cursor": cursor, "nodeId": "node-1"}
	}
	client, rs := newRouteServer(t, map[string]func(http.ResponseWriter, *http.Request){
		"GET /v1/gpu/machines/" + vmID + "/events": func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Query().Get("cursor") {
			case "":
				gpuJSON(200, map[string]any{"data": []any{event(c1)}, "nextCursor": c1})(w, r)
			case c1:
				gpuJSON(200, map[string]any{"data": []any{event(c2)}, "nextCursor": nil})(w, r)
			case c2:
				gpuJSON(200, map[string]any{"data": []any{}, "nextCursor": nil})(w, r)
			case "2":
				gpuJSON(200, map[string]any{"data": []any{}, "nextCursor": "2"})(w, r)
			case "3":
				gpuJSON(200, map[string]any{"data": []any{event("3")}, "nextCursor": "3"})(w, r)
			case "4":
				gpuJSON(200, map[string]any{"data": []any{}, "nextCursor": " "})(w, r)
			default:
				gpuJSON(200, map[string]any{"data": []any{}})(w, r)
			}
		},
	})
	ctx := context.Background()
	cursor := ""
	for i, want := range []string{c1, c2, c2, c2} {
		page, err := client.Gpu.Machines.Events(ctx, vmID, cursor)
		if err != nil || page.ResumeCursor(cursor) != want || rs.last().Query["cursor"] != cursor ||
			(i == 0) != (page.NextCursor != nil) || (i < 2 && *page.Data[0].NodeID != "node-1") {
			t.Fatalf("page %d after %q: %+v, %v", i, cursor, page, err)
		}
		cursor = page.ResumeCursor(cursor)
	}
	page, err := client.Gpu.Machines.Events(ctx, vmID, "2")
	if err != nil || len(page.Data) != 0 || page.NextCursor == nil || *page.NextCursor != "2" || page.ResumeCursor("2") != "2" {
		t.Fatalf("empty tail lost its cursor: %+v, %v", page, err)
	}
	before := rs.count()
	if _, err := client.Gpu.Machines.Events(ctx, vmID, " "); err == nil || rs.count() != before {
		t.Fatal("blank cursor reached the gateway")
	}
	for _, cursor := range []string{"1", "3", "4"} {
		var sdk *types.SdkError
		if page, err := client.Gpu.Machines.Events(ctx, vmID, cursor); page != nil || !errors.As(err, &sdk) || sdk.Retryable {
			t.Fatalf("accepted invalid nextCursor after %q: %+v, %v", cursor, page, err)
		}
	}
}

func TestGpuOperationStateMustAgreeWithStatusWhenPresent(t *testing.T) {
	for _, tc := range []struct {
		name string
		body map[string]any
		ok   bool
	}{
		{"legacy", map[string]any{"status": "succeeded"}, true},
		{"consistent", map[string]any{"status": "succeeded", "state": "succeeded"}, true},
		{"false success", map[string]any{"status": "succeeded", "state": "failed"}, false},
		{"false failure", map[string]any{"status": "failed", "state": "succeeded"}, false},
		{"empty", map[string]any{"status": "succeeded", "state": ""}, false},
		{"null", map[string]any{"status": "succeeded", "state": nil}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			client, _ := newRouteServer(t, map[string]func(http.ResponseWriter, *http.Request){
				"GET /v1/gpu/operations/op": gpuJSON(200, tc.body),
			})
			record, err := client.Gpu.Operations.Get(context.Background(), "op")
			if tc.ok {
				wantState, _ := tc.body["state"].(string)
				if err != nil || record.Status != "succeeded" || record.State != wantState {
					t.Fatalf("valid operation: %+v, %v", record, err)
				}
			} else {
				var sdk *types.SdkError
				if record != nil || !errors.As(err, &sdk) || sdk.Retryable {
					t.Fatalf("invalid state: %+v, %v", record, err)
				}
			}
		})
	}
}

func TestGpuAllocationWaitRejectsMismatchedReceiptsAndReadbacks(t *testing.T) {
	for _, field := range []string{"id", "operationId", "resourceId", "resourceType", "state", "row.id", "row.kind"} {
		t.Run(field, func(t *testing.T) {
			record := map[string]string{"id": "op", "operationId": "op", "status": "succeeded", "resourceType": "machine", "resourceId": vmID}
			row := vmAllocation(vmSelection(), "machine", "running")
			requests := 2
			if key, isRow := strings.CutPrefix(field, "row."); isRow {
				row[key] = "other"
				requests++
			} else {
				record[field] = "other"
			}
			client, rs := newRouteServer(t, map[string]func(http.ResponseWriter, *http.Request){
				"DELETE /v1/gpu/machines/" + vmID: gpuJSON(202, vmReceipt("machine", "op")),
				"GET /v1/gpu/operations/op":       gpuJSON(200, record),
				"GET /v1/gpu/machines/" + vmID:    gpuJSON(200, row),
			})
			ctx := context.Background()
			op, err := client.Gpu.Machines.Terminate(ctx, vmID, nil)
			if err != nil {
				t.Fatal(err)
			}
			var sdk *types.SdkError
			if result, err := op.WaitAllocation(ctx, nil); result != nil || !errors.As(err, &sdk) || sdk.Retryable || rs.count() != requests {
				t.Fatalf("unexpected result: %+v, %v after %d requests", result, err, rs.count())
			}
		})
	}
}
