package aireserveruntime_test

import (
	"context"
	"errors"
	"maps"
	"net/http"
	"strings"
	"testing"

	"github.com/Audacity-Investments/aireserve-sdk-go/aireserveruntime"
	"github.com/Audacity-Investments/aireserve-sdk-go/aireserveruntime/types"
)

// Run the same placement through discovery, signed quote and both resource
// reads. Only a new volume ID may appear between quote and handover.
func checkMachineTerms(t *testing.T, s aireserveruntime.GpuSelection, placement map[string]any, offerOK, readOK bool) {
	t.Helper()
	match := maps.Clone(placement)
	match["status"], match["reason"], match["next"], match["expiresAt"] = "available", "eligible", "Quote.", vmAt
	quote := vmQuote(s, "machine")
	maps.Copy(quote, placement)
	row := vmAllocation(s, "machine", "running")
	maps.Copy(row, placement)
	client, _ := newRouteServer(t, map[string]func(http.ResponseWriter, *http.Request){
		"POST /v1/gpu/offers/search": gpuJSON(200, map[string]any{
			"coverage": "complete", "facets": searchFacets(), "matches": []any{match}, "excluded": []any{}, "alternatives": []any{},
		}),
		"POST /v1/gpu/machines/quote":  gpuJSON(200, quote),
		"GET /v1/gpu/machines/" + vmID: gpuJSON(200, row),
		"GET /v1/gpu/machines":         gpuJSON(200, map[string]any{"data": []any{row}}),
	})
	check := func(method string, ok, got bool, err error) {
		t.Helper()
		var sdk *types.SdkError
		if got != ok || ok && err != nil || !ok && (!errors.As(err, &sdk) || sdk.Retryable) {
			t.Errorf("%s: got result=%t, err=%v; want success=%t", method, got, err, ok)
		}
	}
	ctx := context.Background()
	search, err := client.Gpu.Offers.Search(ctx, &s)
	check("Search", offerOK, search != nil, err)
	q, err := client.Gpu.Machines.Quote(ctx, &s)
	check("Quote", offerOK, q != nil, err)
	m, err := client.Gpu.Machines.Get(ctx, vmID)
	check("Get", readOK, m != nil, err)
	rows, err := client.Gpu.Machines.List(ctx)
	check("List", readOK, rows != nil, err)
}

func vmDiskPlacement(s aireserveruntime.GpuSelection) map[string]any {
	row := vmPlacement(s)
	row["storage"] = map[string]any{
		"class": "disk", "scope": "per_machine", "requestedGiB": 100, "allocatedGiB": 128,
		"billableGiB": 128, "stepGiB": 32, "mountPath": "/data", "growable": true, "survivesTerminate": true,
	}
	p := row["price"].(map[string]any)
	p["storageUsdPerHour"], p["afterTerminateUsdPerHour"], p["totalRunningUsdPerHour"] = "0.250000", "0.250000", "2.350000"
	return row
}

func TestGpuVolumeTermsAcrossSearchQuoteAndReadback(t *testing.T) {
	const volume = "04d28fb1-81b2-4851-9d91-11fa82a99720"
	grow := true
	minimum := aireserveruntime.GpuSelectionStorage{Class: "disk", MinGiB: 100, Growable: &grow}
	exact := aireserveruntime.GpuSelectionStorage{Class: "disk", SizeGiB: 128}
	existing := aireserveruntime.GpuSelectionStorage{Class: "disk", VolumeID: strings.ToUpper(volume)}
	shared := aireserveruntime.GpuSelectionStorage{Class: "shared", MinGiB: 100}
	for _, tc := range []struct {
		name            string
		request         aireserveruntime.GpuSelectionStorage
		override        map[string]any
		cap             string
		offerOK, readOK bool
	}{
		{"rounded minimum", minimum, nil, "2.35", true, true},
		{"new ID on minimum", minimum, map[string]any{"volumeId": volume}, "2.35", false, true},
		{"new ID on exact", exact, map[string]any{"volumeId": volume, "requestedGiB": 128}, "2.35", false, true},
		{"new storage counts towards cap", minimum, map[string]any{"volumeId": volume}, "2.349999", false, false},
		{"original volume excluded", existing, map[string]any{"volumeId": volume}, "2.10", true, true},
		{"original volume over cap", existing, map[string]any{"volumeId": volume}, "2.099999", false, false},
		{"original volume missing", existing, nil, "2.35", false, false},
		{"original volume replaced", existing, map[string]any{"volumeId": vmKey}, "2.35", false, false},
		{"different class", minimum, map[string]any{"class": "shared", "scope": "group"}, "2.35", false, false},
		{"wrong disk scope", minimum, map[string]any{"scope": "group"}, "2.35", false, false},
		{"shared group", shared, map[string]any{"class": "shared", "scope": "group"}, "2.35", true, true},
		{"wrong shared scope", shared, map[string]any{"class": "shared"}, "2.35", false, false},
		{"not persistent", minimum, map[string]any{"survivesTerminate": false}, "2.35", false, false},
		{"not growable", minimum, map[string]any{"growable": false}, "2.35", false, false},
		{"below minimum", minimum, map[string]any{"allocatedGiB": 96}, "2.35", false, false},
		{"invalid billable size", minimum, map[string]any{"billableGiB": 0}, "2.35", false, false},
		{"invalid allocation step", minimum, map[string]any{"stepGiB": 10_000_001}, "2.35", false, false},
		{"changed request", minimum, map[string]any{"requestedGiB": 99}, "2.35", false, false},
		{"rounded exact", exact, map[string]any{"requestedGiB": 128, "allocatedGiB": 160}, "2.35", false, false},
		{"new ID cannot hide lost growth", minimum, map[string]any{"volumeId": volume, "growable": false}, "2.35", false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := vmSelection()
			s.Storage, s.MaxHourlyPrice = &tc.request, tc.cap
			row := vmDiskPlacement(s)
			maps.Copy(row["storage"].(map[string]any), tc.override)
			checkMachineTerms(t, s, row, tc.offerOK, tc.readOK)
		})
	}
}

func TestGpuStorageAndCapCannotDisappearOnReadback(t *testing.T) {
	s := vmSelection()
	s.MaxHourlyPrice = "2.35"
	s.Storage = &aireserveruntime.GpuSelectionStorage{Class: "disk", MinGiB: 100}
	checkMachineTerms(t, s, vmPlacement(s), false, false)
	withoutRate := vmDiskPlacement(s)
	withoutRate["price"] = vmPlacement(s)["price"]
	checkMachineTerms(t, s, withoutRate, false, false)
	increasedCap := vmDiskPlacement(s)
	increasedCap["price"].(map[string]any)["maxHourlyPrice"] = "2.350001"
	checkMachineTerms(t, s, increasedCap, false, false)
	s.Storage = nil
	checkMachineTerms(t, s, vmDiskPlacement(s), false, false)
}

func TestGpuVolumeHandoverPersistsThroughRelease(t *testing.T) {
	s := vmSelection()
	s.Storage = &aireserveruntime.GpuSelectionStorage{Class: "disk", MinGiB: 100}
	for _, status := range []string{"provisioning", "running", "terminated"} {
		t.Run(status, func(t *testing.T) {
			row := vmAllocation(s, "machine", status)
			maps.Copy(row, vmDiskPlacement(s))
			row["storage"].(map[string]any)["volumeId"] = vmKey
			if status == "provisioning" {
				row["readyAt"] = nil
			}
			client, _ := newRouteServer(t, map[string]func(http.ResponseWriter, *http.Request){
				"GET /v1/gpu/machines/" + vmID: gpuJSON(200, row),
			})
			got, err := client.Gpu.Machines.Get(context.Background(), vmID)
			if status == "provisioning" {
				if got != nil || err == nil {
					t.Fatal("accepted an assigned volume before handover")
				}
				return
			}
			if err != nil || got.Storage.VolumeID != vmKey || got.Selection.Storage.VolumeID != "" || got.Selection.Storage.MinGiB != 100 {
				t.Fatalf("lost assigned ID or changed original selection: %+v, %v", got, err)
			}
		})
	}
}

func TestGpuExactAcceleratorMemoryFloor(t *testing.T) {
	for _, tc := range []struct {
		name, exact string
		minimum     int
		reported    any
		ok          bool
	}{
		{"exact below floor", "B300_288GB", 0, 270, false},
		{"exact unknown", "B300_288GB", 0, nil, false},
		{"exact floor", "B300_288GB", 0, 288, true},
		{"stricter explicit minimum", "B300_288GB", 300, 288, false},
		{"family only", "", 270, 270, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := vmSelection()
			s.Accelerator, s.MinMemoryGb = tc.exact, tc.minimum
			if tc.exact == "" {
				s.AcceleratorFamily = "B300"
			}
			row := vmPlacement(s)
			row["accelerator"] = nil
			if tc.exact != "" {
				row["accelerator"] = tc.exact
			}
			h := row["hardware"].(map[string]any)
			h["family"], h["reportedMemoryGbPerGpu"] = "B300", tc.reported
			checkMachineTerms(t, s, row, tc.ok, tc.ok)
		})
	}
}

func TestGpuVMQuoteLimitsDoNotBlockDiscovery(t *testing.T) {
	for _, tc := range []struct {
		deployment, collection, kind, network string
		maxNodes                              int
	}{
		{"fleet", "fleets", "fleet", "", 25},
		{"cluster", "machine-clusters", "machine_cluster", "private_network", 8},
	} {
		t.Run(tc.deployment, func(t *testing.T) {
			s := vmSelection()
			s.Deployment, s.Nodes, s.Interconnect, s.MaxHourlyPrice = tc.deployment, tc.maxNodes, tc.network, "60"
			quote := vmQuote(s, tc.kind)
			quote["availableNodes"] = tc.maxNodes
			client, rs := newRouteServer(t, map[string]func(http.ResponseWriter, *http.Request){
				"POST /v1/gpu/" + tc.collection + "/quote": gpuJSON(200, quote),
				"POST /v1/gpu/offers/search": gpuJSON(200, map[string]any{
					"coverage": "complete", "facets": searchFacets(), "matches": []any{}, "alternatives": []any{},
					"excluded": []any{map[string]string{"reason": "unsupported", "message": "Choose fewer nodes."}},
				}),
			})
			ctx := context.Background()
			api := client.Gpu.Fleets.Quote
			if tc.deployment == "cluster" {
				api = client.Gpu.MachineClusters.Quote
			}
			if _, err := api(ctx, &s); err != nil {
				t.Fatal(err)
			}
			s.Nodes++
			before := rs.count()
			if _, err := api(ctx, &s); err == nil || rs.count() != before {
				t.Fatal("oversized quote reached the gateway")
			}
			if tc.deployment == "fleet" {
				if _, err := client.Gpu.Fleets.QuoteResize(ctx, vmID, &s); err == nil || rs.count() != before {
					t.Fatal("oversized resize reached the gateway")
				}
			}
			if got, err := client.Gpu.Offers.Search(ctx, &s); err != nil || len(got.Excluded) != 1 || got.Excluded[0].Reason != "unsupported" {
				t.Fatalf("discovery could not explain unsupported size: %+v, %v", got, err)
			}
		})
	}
}
