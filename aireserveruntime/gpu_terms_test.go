package aireserveruntime_test

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"strings"
	"testing"

	"github.com/Audacity-Investments/aireserve-sdk-go/aireserveruntime"
	"github.com/Audacity-Investments/aireserve-sdk-go/aireserveruntime/types"
)

// Run the same placement through discovery, signed quote and both resource
// reads. Existing allocations don't need fresh stock and may have a new disk ID.
func checkMachineTerms(t *testing.T, s aireserveruntime.GpuSelection, placement map[string]any, offerOK, readOK bool) {
	t.Helper()
	product := map[string]struct{ kind, collection string }{
		"single": {"machine", "machines"}, "fleet": {"fleet", "fleets"}, "cluster": {"machine_cluster", "machine-clusters"},
	}[s.Deployment]
	path := "/v1/gpu/" + product.collection
	match := map[string]any{"status": "available", "reason": "eligible", "next": "Quote.", "expiresAt": vmAt}
	maps.Copy(match, placement)
	quote := vmQuote(s, product.kind)
	maps.Copy(quote, placement)
	row := vmAllocation(s, product.kind, "running")
	maps.Copy(row, placement)
	client, _ := newRouteServer(t, map[string]func(http.ResponseWriter, *http.Request){
		"POST /v1/gpu/offers/search": gpuJSON(200, map[string]any{
			"coverage": "complete", "facets": searchFacets(), "matches": []any{match}, "excluded": []any{}, "alternatives": []any{},
		}),
		"POST " + path + "/quote":  gpuJSON(200, quote),
		"GET " + path + "/" + vmID: gpuJSON(200, row),
		"GET " + path:              gpuJSON(200, map[string]any{"data": []any{row}}),
	})
	check := func(method string, ok, got bool, err error) {
		t.Helper()
		var sdk *types.SdkError
		if got != ok || ok && err != nil || !ok && (!errors.As(err, &sdk) || sdk.Retryable) {
			t.Errorf("%s: got result=%t, err=%v; want success=%t", method, got, err, ok)
		}
	}
	ctx := context.Background()
	api := allocationCollection(client.Gpu, product.collection)
	search, err := client.Gpu.Offers.Search(ctx, &s)
	check("Search", offerOK, search != nil, err)
	q, err := api.Quote(ctx, &s)
	check("Quote", offerOK, q != nil, err)
	m, err := api.Get(ctx, vmID)
	check("Get", readOK, m != nil, err)
	rows, err := api.List(ctx)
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
	fixed := aireserveruntime.GpuSelectionStorage{Class: "disk", MinGiB: 100}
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
		{"new ID on minimum", fixed, map[string]any{"volumeId": volume, "growable": false}, "2.35", false, true},
		{"new ID on exact", exact, map[string]any{"volumeId": volume, "growable": false, "requestedGiB": 128}, "2.35", false, true},
		{"new ID on growable volume", minimum, map[string]any{"volumeId": volume}, "2.35", false, false},
		{"invalid new ID", fixed, map[string]any{"volumeId": "opaque", "growable": false}, "2.35", false, false},
		{"new storage counts towards cap", fixed, map[string]any{"volumeId": volume, "growable": false}, "2.349999", false, false},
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
		{"billed for unallocated space", minimum, map[string]any{"billableGiB": 160}, "2.35", false, false},
		{"billed below allocation", minimum, map[string]any{"billableGiB": 96}, "2.35", false, false},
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

func TestGpuNewDiskRatesAndCeilings(t *testing.T) {
	for _, tc := range []struct {
		name, requested, stated, retained string
		ok                                bool
	}{
		{"caller cap alone includes new disk", "2.349999", "", "0.250000", false},
		{"caller cap at total", "2.35", "", "0.250000", true},
		{"stated cap alone includes new disk", "", "2.349999", "0.250000", false},
		{"equivalent caps", "2.35", "2.350000", "0.250000", true},
		{"different caps above total", "3", "2.99", "0.250000", false},
		{"wrong retained rate", "3", "3", "0.249999", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := vmSelection()
			s.Storage = &aireserveruntime.GpuSelectionStorage{Class: "disk", MinGiB: 100}
			s.MaxHourlyPrice = tc.requested
			row := vmDiskPlacement(s)
			price := row["price"].(map[string]any)
			price["afterTerminateUsdPerHour"] = tc.retained
			if tc.stated == "" {
				delete(price, "maxHourlyPrice")
			} else {
				price["maxHourlyPrice"] = tc.stated
			}
			checkMachineTerms(t, s, row, tc.ok, tc.ok)
		})
	}
}

func TestGpuPerCardRateFloorsComputeMicrosAcrossAllNodes(t *testing.T) {
	s := vmSelection()
	s.Deployment, s.Nodes, s.GpusPerNode = "fleet", 3, 2
	for _, rate := range []string{"1.666666", "1.666667", "5.000000"} {
		t.Run(rate, func(t *testing.T) {
			row := vmPlacement(s)
			p := row["price"].(map[string]any)
			p["computeUsdPerHour"], p["totalRunningUsdPerHour"], p["perGpuUsdPerHour"] = "10.000001", "10.100001", rate
			ok := rate == "1.666666" // 10,000,001 microdollars divided by six GPUs, without rounding up.
			checkMachineTerms(t, s, row, ok, ok)
		})
	}
}

func TestGpuVolumeHandoverPersistsThroughRelease(t *testing.T) {
	s := vmSelection()
	s.Storage = &aireserveruntime.GpuSelectionStorage{Class: "disk", MinGiB: 100}
	for _, tc := range []struct {
		name, status string
		override     map[string]any
		ok           bool
	}{
		{"no readiness", "provisioning", map[string]any{"readyAt": nil}, false},
		{"no acceptance", "verifying", map[string]any{"acceptance": nil}, false},
		{"invalid readiness", "running", map[string]any{"readyAt": "not-a-time"}, false},
		{"invalid date", "running", map[string]any{"readyAt": "2026-02-29T00:00:00Z"}, false},
		{"invalid offset", "running", map[string]any{"readyAt": "2026-12-17T19:10:00+24:00"}, false},
		{"invalid hour", "running", map[string]any{"readyAt": "2026-12-17T9:10:00Z"}, false},
		{"fraction and offset", "running", map[string]any{"readyAt": "2026-12-17T14:10:00.123-05:00"}, true},
		{"empty acceptance", "running", map[string]any{"acceptance": map[string]any{}}, false},
		{"invalid check time", "running", map[string]any{"acceptance": map[string]any{"gpuCount": 1, "checkedAt": "today"}}, false},
		{"wrong count", "terminated", map[string]any{"acceptance": map[string]any{"gpuCount": 2, "checkedAt": vmAt}}, false},
		{"delivered", "running", nil, true},
		{"released", "terminated", nil, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			row := vmAllocation(s, "machine", tc.status)
			maps.Copy(row, vmDiskPlacement(s))
			row["storage"].(map[string]any)["volumeId"] = vmKey
			row["storage"].(map[string]any)["growable"] = false
			maps.Copy(row, tc.override)
			client, _ := newRouteServer(t, map[string]func(http.ResponseWriter, *http.Request){
				"GET /v1/gpu/machines/" + vmID: gpuJSON(200, row),
			})
			got, err := client.Gpu.Machines.Get(context.Background(), vmID)
			if !tc.ok {
				if got != nil || err == nil {
					t.Fatal("accepted an assigned volume without verified handover")
				}
				return
			}
			if err != nil || got.Storage.VolumeID != vmKey || got.Selection.Storage.VolumeID != "" || got.Selection.Storage.MinGiB != 100 {
				t.Fatalf("lost assigned ID or changed original selection: %+v, %v", got, err)
			}
		})
	}
}

func TestGpuSharedVolumeRequiresClusterHandover(t *testing.T) {
	for _, tc := range []struct {
		name, link string
		override   map[string]any
		ok         bool
	}{
		{"private", "private_network", nil, true},
		{"missing peer check", "private_network", map[string]any{"peerNetworkVerified": false}, false},
		{"partial proof", "private_network", map[string]any{"gpuCount": 1}, false},
		{"verified fabric", "infiniband", nil, true},
		{"unverified fabric", "infiniband", map[string]any{"fabricVerified": false}, false},
		{"no bandwidth", "infiniband", map[string]any{"ncclBusBandwidthGBps": nil}, false},
		{"zero bandwidth", "infiniband", map[string]any{"ncclBusBandwidthGBps": 0}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := vmSelection()
			s.Deployment, s.Nodes, s.Interconnect = "cluster", 2, tc.link
			s.Storage = &aireserveruntime.GpuSelectionStorage{Class: "shared", MinGiB: 100}
			row := vmDiskPlacement(s)
			row["price"].(map[string]any)["totalRunningUsdPerHour"] = "4.350000"
			disk := row["storage"].(map[string]any)
			disk["volumeId"], disk["class"], disk["scope"], disk["growable"] = vmKey, "shared", "group", false
			proof := map[string]any{
				"gpuCount": 2, "peerNetworkVerified": true, "fabricVerified": false, "ncclBusBandwidthGBps": nil, "checkedAt": vmAt,
			}
			if tc.link == "infiniband" {
				row["network"].(map[string]any)["scope"] = "single_fabric"
				proof["fabricVerified"], proof["ncclBusBandwidthGBps"] = true, 440.5
			}
			maps.Copy(proof, tc.override)
			row["acceptance"] = proof
			checkMachineTerms(t, s, row, false, tc.ok)
		})
	}
}

func TestGpuReattachedVolumeKeepsItsIDBeforeHandover(t *testing.T) {
	s := vmSelection()
	s.Storage = &aireserveruntime.GpuSelectionStorage{Class: "disk", VolumeID: vmKey}
	row := vmDiskPlacement(s)
	disk := row["storage"].(map[string]any)
	disk["volumeId"], disk["growable"], disk["requestedGiB"] = vmKey, false, 128
	row["readyAt"], row["acceptance"] = nil, nil
	checkMachineTerms(t, s, row, true, true)
}

func TestGpuExactAcceleratorMemoryFloor(t *testing.T) {
	const model = "B300_288GB"
	for _, tc := range []struct {
		name, exact string
		returned    any
		minimum     int
		reported    any
		ok          bool
	}{
		{"exact below floor", model, model, 0, 270, false},
		{"exact unknown", model, model, 0, nil, false},
		{"exact floor", model, model, 0, 288, true},
		{"stricter explicit minimum", model, model, 300, 288, false},
		{"family without a measurement", "", nil, 0, nil, false},
		{"family only", "", nil, 270, 270, true},
		{"family returned exact below floor", "", model, 270, 270, false},
		{"family returned exact floor", "", model, 270, 288, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := vmSelection()
			s.Accelerator, s.MinMemoryGb = tc.exact, tc.minimum
			if tc.exact == "" {
				s.AcceleratorFamily = "B300"
			}
			row := vmPlacement(s)
			row["accelerator"] = tc.returned
			h := row["hardware"].(map[string]any)
			h["family"], h["reportedMemoryGbPerGpu"] = "B300", tc.reported
			checkMachineTerms(t, s, row, tc.ok, tc.ok)
		})
	}
}

func TestGpuSearchKeepsUnknownMemoryBesideAvailableOffers(t *testing.T) {
	s := vmSelection()
	s.Accelerator, s.MinMemoryGb = "B300_288GB", 270
	match := func(status string, memory any) map[string]any {
		row := vmPlacement(s)
		row["accelerator"], row["status"], row["expiresAt"] = s.Accelerator, status, vmAt
		h := row["hardware"].(map[string]any)
		h["family"], h["reportedMemoryGbPerGpu"] = "B300", memory
		if memory == "omitted" {
			delete(h, "reportedMemoryGbPerGpu")
		}
		row["reason"], row["next"] = "eligible", "Quote."
		if status != "available" {
			row["price"], row["reason"], row["next"] = nil, "unverified", "Check again."
		}
		return row
	}
	for _, tc := range []struct {
		status string
		memory any
		ok     bool
	}{
		{"unknown", nil, true},
		{"unavailable", nil, true},
		{"unknown", "omitted", false},
		{"unknown", 270, false},
		{"available", nil, false},
	} {
		t.Run(tc.status+"/"+fmt.Sprint(tc.memory), func(t *testing.T) {
			client, _ := newRouteServer(t, map[string]func(http.ResponseWriter, *http.Request){
				"POST /v1/gpu/offers/search": gpuJSON(200, map[string]any{
					"coverage": "partial", "facets": searchFacets(), "excluded": []any{}, "alternatives": []any{},
					"matches": []any{match(tc.status, tc.memory), match("available", 288)},
				}),
			})
			got, err := client.Gpu.Offers.Search(context.Background(), &s)
			if !tc.ok {
				if err == nil || got != nil {
					t.Fatal("accepted a contradictory memory report or unverified offer")
				}
			} else if err != nil || len(got.Matches) != 2 || got.Matches[0].Hardware.ReportedMemoryGbPerGpu != nil ||
				got.Matches[0].Status != tc.status || got.Matches[1].Status != "available" {
				t.Fatalf("lost a search result or invented a memory report: %+v, %v", got, err)
			}
		})
	}
}

func TestGpuPlacementChecksActualRegion(t *testing.T) {
	for _, tc := range []struct {
		requested string
		actual    any
		ok        bool
	}{
		{"", nil, true}, {"europe", "europe", true},
		{"north_america", "united_states", true}, {"north_america", "canada", true},
		{"asia_pacific", "oceania", true}, {"oceania", "asia_pacific", false},
		{"canada", "north_america", false}, {"canada", nil, false}, {"europe", "canada", false},
	} {
		t.Run(tc.requested+"/"+fmt.Sprint(tc.actual), func(t *testing.T) {
			s := vmSelection()
			s.Region = tc.requested
			row := vmPlacement(s)
			row["region"] = tc.actual
			checkMachineTerms(t, s, row, tc.ok, tc.ok)
		})
	}
}

func TestGpuPlacementRejectsContradictoryPeerAccess(t *testing.T) {
	for _, deployment := range []string{"single", "fleet", "cluster"} {
		t.Run(deployment, func(t *testing.T) {
			s := vmSelection()
			s.Deployment = deployment
			if deployment != "single" {
				s.Nodes = 2
			}
			contradiction := "cluster"
			if deployment == "cluster" {
				s.Interconnect, contradiction = "private_network", "isolated"
			}
			row := vmPlacement(s)
			network := row["network"].(map[string]any)
			network["peerAccess"] = contradiction
			checkMachineTerms(t, s, row, false, false)
			delete(network, "peerAccess")
			checkMachineTerms(t, s, row, true, true)
		})
	}
}

func TestGpuAvailableAndQuoteNeedStockForTheWholeTarget(t *testing.T) {
	for _, tc := range []struct {
		name     string
		nodes    int
		override map[string]any
		ok       bool
	}{
		{"unquantified single", 1, map[string]any{"capacityBasis": "single_node", "availableNodes": nil}, true},
		{"sold out single", 1, map[string]any{"availableNodes": 0}, false},
		{"unknown basis", 1, map[string]any{"capacityBasis": "unknown"}, false},
		{"no observation", 1, map[string]any{"observedAt": nil}, false},
		{"no expiry", 1, map[string]any{"expiresAt": nil}, false},
		{"no group count", 3, map[string]any{"availableNodes": nil}, false},
		{"single evidence for group", 3, map[string]any{"capacityBasis": "single_node"}, false},
		{"minimum ready only", 3, map[string]any{"availableNodes": 2}, false},
		{"full target", 3, map[string]any{"capacityBasis": "exact_group", "availableNodes": 3}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := vmSelection()
			if tc.nodes > 1 {
				s.Deployment, s.Nodes, s.MinReadyNodes = "fleet", tc.nodes, 2
			}
			placement := vmPlacement(s)
			maps.Copy(placement, tc.override)
			checkMachineTerms(t, s, placement, tc.ok, true)
		})
	}
}

func TestGpuLimitedSearchAndZeroDeltaResize(t *testing.T) {
	s := vmSelection()
	s.Deployment, s.Nodes, s.MinReadyNodes = "fleet", 3, 2
	match := vmPlacement(s)
	match["status"], match["reason"], match["next"] = "limited", "insufficient_nodes", "Choose fewer workers."
	match["price"], match["availableNodes"], match["expiresAt"] = nil, 2, vmAt
	quote := vmQuote(s, "fleet")
	quote["resizeFleetId"], quote["availableNodes"] = vmID, 0
	client, _ := newRouteServer(t, map[string]func(http.ResponseWriter, *http.Request){
		"POST /v1/gpu/offers/search": gpuJSON(200, map[string]any{
			"coverage": "complete", "facets": searchFacets(), "matches": []any{match}, "excluded": []any{}, "alternatives": []any{},
		}),
		"POST /v1/gpu/fleets/quote": gpuJSON(200, quote),
	})
	ctx := context.Background()
	if result, err := client.Gpu.Offers.Search(ctx, &s); err != nil || len(result.Matches) != 1 || result.Matches[0].Status != "limited" {
		t.Fatalf("limited search: %+v, %v", result, err)
	}
	if q, err := client.Gpu.Fleets.QuoteResize(ctx, vmID, &s); err != nil || q.AvailableNodes == nil || *q.AvailableNodes != 0 {
		t.Fatalf("a reduction does not require free workers: %+v, %v", q, err)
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
