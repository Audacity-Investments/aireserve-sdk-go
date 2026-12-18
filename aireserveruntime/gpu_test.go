package aireserveruntime_test

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Audacity-Investments/aireserve-sdk-go/aireserveruntime"
	"github.com/Audacity-Investments/aireserve-sdk-go/aireserveruntime/types"
)

type seenRequest struct {
	Method, Path string
	Query        map[string]string
	Headers      http.Header
	Body         map[string]interface{}
}

type routeServer struct {
	mu       sync.Mutex
	requests []seenRequest
	routes   map[string]func(w http.ResponseWriter, r *http.Request)
}

func newRouteServer(t *testing.T, routes map[string]func(w http.ResponseWriter, r *http.Request)) (*aireserveruntime.Client, *routeServer) {
	t.Helper()
	rs := &routeServer{routes: routes}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		var body map[string]interface{}
		if len(raw) > 0 {
			_ = json.Unmarshal(raw, &body)
		}
		q := map[string]string{}
		for k, v := range r.URL.Query() {
			q[k] = v[0]
		}
		rs.mu.Lock()
		rs.requests = append(rs.requests, seenRequest{Method: r.Method, Path: r.URL.Path, Query: q, Headers: r.Header.Clone(), Body: body})
		rs.mu.Unlock()
		if h, ok := routes[r.Method+" "+r.URL.Path]; ok {
			h(w, r)
			return
		}
		http.Error(w, "not found", http.StatusNotFound)
	}))
	t.Cleanup(srv.Close)
	return aireserveruntime.New(aireserveruntime.Options{APIKey: "k", BaseURL: srv.URL, MaxRetries: -1}), rs
}

func gpuJSON(status int, body interface{}) func(w http.ResponseWriter, r *http.Request) {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_ = json.NewEncoder(w).Encode(body)
	}
}

func gpuSSE(body string) func(w http.ResponseWriter, r *http.Request) {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write([]byte(body))
	}
}

func (rs *routeServer) last() seenRequest {
	rs.mu.Lock()
	defer rs.mu.Unlock()
	return rs.requests[len(rs.requests)-1]
}

func unknownClusterMatch() map[string]any {
	return map[string]any{
		"environment": "bare_metal", "deployment": "cluster", "purchasingModel": "on_demand",
		"hardware":     map[string]any{"family": "B300", "reportedMemoryGbPerGpu": nil, "nodes": 8, "gpusPerNode": 8, "totalGpus": 64},
		"network":      map[string]any{"interconnect": "infiniband", "scope": "single_fabric"},
		"capabilities": map[string]any{"actions": []string{}}, "capacityBasis": "unknown",
		"availableNodes": nil, "price": nil, "status": "unknown", "reason": "group_unverified", "next": "Check again.",
	}
}

func TestGpuOfferSearchUsesTheFullTopology(t *testing.T) {
	client, rs := newRouteServer(t, map[string]func(http.ResponseWriter, *http.Request){
		"POST /v1/gpu/offers/search": gpuJSON(200, map[string]any{
			"coverage": "complete", "matches": []any{unknownClusterMatch()}, "facets": searchFacets(),
			"excluded": []any{}, "alternatives": []any{},
		}),
	})
	input := &aireserveruntime.GpuSelection{
		Environment: "bare_metal", Deployment: "cluster", PurchasingModel: "on_demand",
		AcceleratorFamily: "B300", Nodes: 8, GpusPerNode: 8, Interconnect: "infiniband",
	}
	result, err := client.Gpu.Offers.Search(context.Background(), input)
	if err != nil || result.Coverage != "complete" || len(result.Matches) != 1 {
		t.Fatalf("search: %v %+v", err, result)
	}
	row := result.Matches[0]
	if row.Hardware.TotalGpus != 64 || row.Network.Scope != "single_fabric" ||
		row.Reason != "group_unverified" || row.Price != nil || row.AvailableNodes != nil {
		t.Fatalf("unknown supply must not claim capacity or a price: %+v", row)
	}
	req := rs.last()
	if req.Method != "POST" || req.Path != "/v1/gpu/offers/search" || req.Headers.Get("Idempotency-Key") != "" ||
		req.Body["environment"] != "bare_metal" || req.Body["deployment"] != "cluster" ||
		req.Body["purchasingModel"] != "on_demand" || req.Body["acceleratorFamily"] != "B300" ||
		req.Body["nodes"] != float64(8) || req.Body["gpusPerNode"] != float64(8) || req.Body["interconnect"] != "infiniband" {
		t.Fatalf("incorrect read-only search: %s %s %v", req.Method, req.Path, req.Body)
	}
}

func TestGpuSearchRefusesIncompleteResult(t *testing.T) {
	client, _ := newRouteServer(t, map[string]func(http.ResponseWriter, *http.Request){
		"POST /v1/gpu/offers/search": gpuJSON(200, map[string]any{"matches": []any{}}),
	})
	if _, err := client.Gpu.Offers.Search(context.Background(), &aireserveruntime.GpuSelection{
		Environment: "container", Deployment: "single", PurchasingModel: "on_demand", Nodes: 1, GpusPerNode: 1,
	}); err == nil {
		t.Fatal("malformed inventory is not an empty market")
	}
}

func TestGpuSearchMatchesFamilyAndPublicLabel(t *testing.T) {
	ctx := context.Background()
	client, _ := newRouteServer(t, map[string]func(http.ResponseWriter, *http.Request){
		"POST /v1/gpu/offers/search": gpuJSON(200, map[string]any{
			"coverage": "complete", "matches": []any{recordedMatch(t, "structured-container-offers")},
			"excluded": []any{}, "alternatives": []any{}, "facets": searchFacets(),
		}),
	})
	for _, family := range []string{"h100", " H100_SXM ", "H100 80GB", "H10"} {
		rows, err := client.Gpu.Offers.Search(ctx, &aireserveruntime.GpuSelection{
			Environment: "container", Deployment: "single", PurchasingModel: "on_demand",
			Nodes: 1, GpusPerNode: 1, AcceleratorFamily: family,
		})
		if err != nil || len(rows.Matches) == 0 || rows.Matches[0].Hardware.Family != "H100" {
			t.Fatalf("family %q: %+v, %v", family, rows, err)
		}
	}
	for _, family := range []string{"B300", "H100 NVL"} {
		rows, err := client.Gpu.Offers.Search(ctx, &aireserveruntime.GpuSelection{
			Environment: "container", Deployment: "single", PurchasingModel: "on_demand",
			Nodes: 1, GpusPerNode: 1, AcceleratorFamily: family,
		})
		if err == nil || rows != nil {
			t.Fatalf("accepted H100 SXM for %q", family)
		}
	}
}

func recordedMatch(t *testing.T, scenario string) map[string]any {
	t.Helper()
	for _, e := range loadScenarios(t, scenario) {
		if e.Request.Path != "/v1/gpu/offers/search" {
			continue
		}
		var result struct {
			Matches []map[string]any `json:"matches"`
		}
		if err := json.Unmarshal(e.Response.Body, &result); err != nil || len(result.Matches) == 0 {
			t.Fatalf("no match in %s fixture: %v", scenario, err)
		}
		return result.Matches[0]
	}
	t.Fatalf("no search exchange in %s", scenario)
	return nil
}

func TestGpuSearchDistinguishesMissingPriceFieldsFromZeroAndNull(t *testing.T) {
	for _, tc := range []struct {
		name, field string
		value       any
		omit, valid bool
	}{
		{"zero minimum", "minimumBillingSeconds", 0, false, true},
		{"absent minimum", "minimumBillingSeconds", nil, true, false},
		{"null minimum", "minimumBillingSeconds", nil, false, false},
		{"negative minimum", "minimumBillingSeconds", -1, false, false},
		{"unknown powered off", "poweredOffUsdPerHour", nil, false, true},
		{"absent powered off", "poweredOffUsdPerHour", nil, true, false},
		{"invalid powered off", "poweredOffUsdPerHour", "", false, false},
		{"priced powered off", "poweredOffUsdPerHour", "0.010000", false, true},
		{"absent egress", "egressUsdPerGb", nil, true, true},
		{"valid egress", "egressUsdPerGb", "0.000000", false, true},
		{"null egress", "egressUsdPerGb", nil, false, false},
		{"empty egress", "egressUsdPerGb", "", false, false},
		{"malformed egress", "egressUsdPerGb", "garbage", false, false},
		{"short egress", "egressUsdPerGb", "0.15", false, false},
		{"valid ceiling", "maxHourlyPrice", "3.25", false, true},
		{"null ceiling", "maxHourlyPrice", nil, false, false},
		{"zero ceiling", "maxHourlyPrice", "0.000000", false, false},
		{"invalid ceiling", "maxHourlyPrice", "free", false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			row := recordedMatch(t, "structured-container-offers")
			price := row["price"].(map[string]any)
			if tc.omit {
				delete(price, tc.field)
			} else {
				price[tc.field] = tc.value
			}
			client, _ := newRouteServer(t, map[string]func(http.ResponseWriter, *http.Request){
				"POST /v1/gpu/offers/search": gpuJSON(200, map[string]any{
					"coverage": "complete", "facets": searchFacets(), "excluded": []any{}, "alternatives": []any{},
					"matches": []any{row},
				}),
			})
			result, err := client.Gpu.Offers.Search(context.Background(), &aireserveruntime.GpuSelection{
				Environment: "container", Deployment: "single", PurchasingModel: "on_demand",
				Nodes: 1, GpusPerNode: 1, Accelerator: "H100_80GB",
			})
			if !tc.valid {
				var sdk *types.SdkError
				if result != nil || !errors.As(err, &sdk) || sdk.Retryable {
					t.Fatalf("expected a nonretryable price error, got %v", err)
				}
				return
			}
			if err != nil || result == nil || len(result.Matches) != 1 || result.Matches[0].Price == nil {
				t.Fatalf("expected a priced match, got %v", err)
			}
			got := result.Matches[0].Price
			if got.MinimumBillingSeconds != 0 || (got.PoweredOffUsdPerHour == nil) != (price["poweredOffUsdPerHour"] == nil) {
				t.Fatal("minimum billing or powered-off price changed during decoding")
			}
			if got.PoweredOffUsdPerHour != nil && *got.PoweredOffUsdPerHour != price["poweredOffUsdPerHour"] {
				t.Fatal("explicit powered-off price was lost")
			}
			if tc.field == "maxHourlyPrice" && got.MaxHourlyPrice != tc.value {
				t.Fatal("explicit ceiling was lost")
			}
			if tc.field == "egressUsdPerGb" && !tc.omit && got.EgressUsdPerGb != tc.value {
				t.Fatal("explicit egress price was lost")
			}
		})
	}
}

func TestGpuSearchRejectsANullOverwritingAPrice(t *testing.T) {
	for _, field := range []string{"egressUsdPerGb", "maxHourlyPrice", "totalRunningUsdPerHour", "minimumBillingSeconds"} {
		t.Run(field, func(t *testing.T) {
			row := recordedMatch(t, "structured-container-offers")
			price := row["price"].(map[string]any)
			price["egressUsdPerGb"] = "0.010000"
			price["maxHourlyPrice"] = "3.25"
			raw, err := json.Marshal(price)
			if err != nil {
				t.Fatal(err)
			}
			// A map alone can't represent a repeated JSON key.
			row["price"] = json.RawMessage(string(raw[:len(raw)-1]) + `,"` + field + `":null}`)
			client, _ := newRouteServer(t, map[string]func(http.ResponseWriter, *http.Request){
				"POST /v1/gpu/offers/search": gpuJSON(200, map[string]any{
					"coverage": "complete", "facets": searchFacets(), "excluded": []any{}, "alternatives": []any{},
					"matches": []any{row},
				}),
			})
			got, err := client.Gpu.Offers.Search(context.Background(), &aireserveruntime.GpuSelection{
				Environment: "container", Deployment: "single", PurchasingModel: "on_demand",
				Nodes: 1, GpusPerNode: 1, Accelerator: "H100_80GB",
			})
			var sdk *types.SdkError
			if got != nil || !errors.As(err, &sdk) || sdk.Retryable {
				t.Fatalf("expected a nonretryable price error, got %v", err)
			}
		})
	}
}

func TestGpuSearchValidatesEachMatch(t *testing.T) {
	input := &aireserveruntime.GpuSelection{
		Environment: "container", Deployment: "single", PurchasingModel: "on_demand", Nodes: 1, GpusPerNode: 1,
	}
	match := func(nodes, available int, price any) map[string]any {
		row := recordedMatch(t, "structured-container-offers")
		row["status"], row["availableNodes"], row["price"] = "sold_out", available, price
		row["hardware"].(map[string]any)["nodes"] = nodes
		return row
	}
	soldOut := match(1, 0, nil)
	unpriced := match(1, 1, nil)
	unpriced["status"] = "available"
	missingCaps := match(1, 0, nil)
	delete(missingCaps, "capabilities")
	missingPrice := match(1, 0, nil)
	delete(missingPrice, "price")
	free := recordedMatch(t, "structured-container-offers")
	free["price"].(map[string]any)["totalRunningUsdPerHour"] = "0.000000"
	for _, tc := range []struct {
		name    string
		matches []any
		invalid bool
	}{
		{"empty", []any{}, false},
		{"known zero", []any{soldOut}, false},
		{"null after valid row", []any{soldOut, nil}, true},
		{"empty object", []any{map[string]any{}}, true},
		{"zero requested nodes", []any{match(0, 0, nil)}, true},
		{"negative stock", []any{match(1, -1, nil)}, true},
		{"empty price", []any{match(1, 0, map[string]any{})}, true},
		{"incomplete price", []any{match(1, 0, map[string]any{"totalRunningUsdPerHour": "1.000000"})}, true},
		{"missing capabilities", []any{missingCaps}, true},
		{"missing nullable price", []any{missingPrice}, true},
		{"available without a price", []any{unpriced}, true},
		{"available with zero total", []any{free}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			client, _ := newRouteServer(t, map[string]func(http.ResponseWriter, *http.Request){
				"POST /v1/gpu/offers/search": gpuJSON(200, map[string]any{
					"coverage": "partial", "matches": tc.matches, "excluded": []any{}, "alternatives": []any{},
					"facets": searchFacets(),
				}),
			})
			got, err := client.Gpu.Offers.Search(context.Background(), input)
			if tc.invalid {
				var sdkErr *types.SdkError
				if got != nil || !errors.As(err, &sdkErr) {
					t.Fatalf("invalid match returned %+v, %v", got, err)
				}
				return
			}
			if err != nil || got.Matches == nil || len(got.Matches) != len(tc.matches) {
				t.Fatalf("search: %+v, %v", got, err)
			}
			if len(got.Matches) > 0 && (got.Matches[0].AvailableNodes == nil || *got.Matches[0].AvailableNodes != 0 || got.Matches[0].Price != nil) {
				t.Fatal("expected a known zero count and unknown price")
			}
		})
	}
}

func searchFacets() map[string]any {
	return map[string]any{
		"environments": []string{}, "deployments": []string{}, "purchasingModels": []string{}, "interconnects": []string{},
		"gpusPerNode": []int{}, "nodes": []int{}, "regions": []string{}, "memoryGb": []int{}, "storageClasses": []string{},
	}
}

func TestGpuSearchRequiresAllFacets(t *testing.T) {
	for name := range searchFacets() {
		t.Run(name, func(t *testing.T) {
			facets := searchFacets()
			delete(facets, name)
			client, _ := newRouteServer(t, map[string]func(http.ResponseWriter, *http.Request){
				"POST /v1/gpu/offers/search": gpuJSON(200, map[string]any{
					"coverage": "complete", "matches": []any{}, "excluded": []any{}, "alternatives": []any{}, "facets": facets,
				}),
			})
			got, err := client.Gpu.Offers.Search(context.Background(), &aireserveruntime.GpuSelection{
				Environment: "vm", Deployment: "single", PurchasingModel: "on_demand", Nodes: 1, GpusPerNode: 1,
			})
			if got != nil || err == nil {
				t.Fatal("an absent facet must not be reported as an empty list")
			}
		})
	}
}

func TestGpuSearchChecksTheRequestedShape(t *testing.T) {
	for _, tc := range []struct {
		name, environment, deployment, market, network string
		nodes, perNode, total                          int
	}{
		{"other environment", "vm", "cluster", "on_demand", "infiniband", 8, 8, 64},
		{"other deployment", "bare_metal", "fleet", "on_demand", "infiniband", 8, 8, 64},
		{"other market", "bare_metal", "cluster", "spot", "infiniband", 8, 8, 64},
		{"other network", "bare_metal", "cluster", "on_demand", "private_network", 8, 8, 64},
		{"other family", "bare_metal", "cluster", "on_demand", "infiniband", 8, 8, 64},
		{"other nodes", "bare_metal", "cluster", "on_demand", "infiniband", 4, 8, 32},
		{"other per node", "bare_metal", "cluster", "on_demand", "infiniband", 8, 4, 32},
		{"invalid total", "bare_metal", "cluster", "on_demand", "infiniband", 8, 8, 63},
		{"overflow", "bare_metal", "cluster", "on_demand", "infiniband", math.MaxInt, 3, math.MaxInt - 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			in := &aireserveruntime.GpuSelection{Environment: "bare_metal", Deployment: "cluster", PurchasingModel: "on_demand",
				Nodes: 8, GpusPerNode: 8, Interconnect: "infiniband", AcceleratorFamily: "B300"}
			if tc.nodes == math.MaxInt {
				in.Nodes, in.GpusPerNode = tc.nodes, tc.perNode
			}
			match := unknownClusterMatch()
			match["environment"], match["deployment"], match["purchasingModel"] = tc.environment, tc.deployment, tc.market
			match["network"].(map[string]any)["interconnect"] = tc.network
			hardware := match["hardware"].(map[string]any)
			hardware["nodes"], hardware["gpusPerNode"], hardware["totalGpus"] = tc.nodes, tc.perNode, tc.total
			if tc.name == "other family" {
				hardware["family"] = "H100"
			}
			client, _ := newRouteServer(t, map[string]func(http.ResponseWriter, *http.Request){
				"POST /v1/gpu/offers/search": gpuJSON(200, map[string]any{
					"coverage": "complete", "matches": []any{match}, "excluded": []any{}, "alternatives": []any{}, "facets": searchFacets(),
				}),
			})
			if got, err := client.Gpu.Offers.Search(context.Background(), in); got != nil || err == nil {
				t.Fatalf("inconsistent GPU offer returned: %+v, %v", got, err)
			}
		})
	}
}

func TestGpuPlacementPreservesHardwareAndCapabilities(t *testing.T) {
	client, rs := newRouteServer(t, map[string]func(http.ResponseWriter, *http.Request){
		"POST /v1/gpu/instances/quote": gpuJSON(200, map[string]any{
			"quoteId": "quote", "runtime": map[string]string{"image": "example/pytorch:2.8"},
			"host":         map[string]float64{"cpuCores": 7.68},
			"capabilities": map[string]bool{"exec": false, "metrics": true, "growable": true},
		}),
	})
	q, err := client.Gpu.Instances.Quote(context.Background(), &aireserveruntime.InstanceRequest{
		Accelerator: "A100_40GB", Storage: &aireserveruntime.GpuStorageRequest{PersistentGb: 100, Growable: true},
	})
	if err != nil || q.Host == nil || q.Host.CPUCores == nil || *q.Host.CPUCores != 7.68 ||
		q.Runtime.Image != "example/pytorch:2.8" || q.Capabilities.Exec || !q.Capabilities.Metrics || !q.Capabilities.Growable {
		t.Fatalf("missing placement details: %v %+v", err, q)
	}
	if storage, ok := rs.last().Body["storage"].(map[string]any); !ok || storage["growable"] != true {
		t.Fatal("the quote lost the growth requirement")
	}
}

func TestGpuInventoryPreservesUnknownCountsAndMeteredUsage(t *testing.T) {
	client, _ := newRouteServer(t, map[string]func(http.ResponseWriter, *http.Request){
		"GET /v1/gpu/offers": gpuJSON(200, map[string]any{"data": []any{map[string]any{
			"host":        map[string]any{"cpuCores": map[string]float64{"min": 7.68, "max": 32}},
			"priceLadder": []any{map[string]any{"usdPerHour": "4.288888", "units": nil}},
		}}}),
		"GET /v1/gpu/instances/i": gpuJSON(200, map[string]any{
			"billing": map[string]any{"meteredUsd": "0.100001", "billedSeconds": 58},
			"readyAt": "2026-11-09T12:30:00Z",
			"failure": map[string]string{"code": "no_capacity", "next": "Change the region."},
		}),
	})
	offers, err := client.Gpu.Offers.List(context.Background(), nil)
	if err != nil || len(offers) != 1 || offers[0].Host == nil || offers[0].Host.CPUCores == nil ||
		offers[0].Host.CPUCores.Min != 7.68 || len(offers[0].PriceLadder) != 1 || offers[0].PriceLadder[0].Units != nil {
		t.Fatalf("incomplete inventory: %v %+v", err, offers)
	}
	row, err := client.Gpu.Instances.Get(context.Background(), "i")
	if err != nil || row.Billing == nil || row.Billing.MeteredUsd != "0.100001" || row.Billing.BilledSeconds != 58 ||
		row.ReadyAt == nil || row.TerminatedAt != nil || row.Failure == nil || row.Failure.Code != "no_capacity" {
		t.Fatalf("incomplete instance: %v %+v", err, row)
	}
}

func TestGpuLaunchIsProviderHiddenAndIdempotent(t *testing.T) {
	client, rs := newRouteServer(t, map[string]func(http.ResponseWriter, *http.Request){
		"POST /v1/gpu/instances": gpuJSON(202, map[string]string{"operationId": "op-1", "resourceId": "i-1"}),
	})
	op, err := client.Gpu.Instances.Launch(context.Background(), &aireserveruntime.InstanceRequest{Accelerator: "H100_80GB", MaxHourlyPrice: "3.00", Storage: &aireserveruntime.GpuStorageRequest{PersistentGb: 500}})
	if err != nil {
		t.Fatal(err)
	}
	if op.ID != "op-1" || op.ResourceID != "i-1" {
		t.Fatalf("unexpected handle %+v", op)
	}
	req := rs.last()
	if !strings.HasPrefix(req.Headers.Get("Idempotency-Key"), "sdk-instance-launch-") {
		t.Fatalf("idempotency key %q", req.Headers.Get("Idempotency-Key"))
	}
	for _, forbidden := range []string{"provider", "dataCenterId", "cloud", "tenancy"} {
		if _, ok := req.Body[forbidden]; ok {
			t.Fatalf("body carries %s", forbidden)
		}
	}
	if req.Body["accelerator"] != "H100_80GB" || req.Body["maxHourlyPrice"] != "3.00" {
		t.Fatalf("body %v", req.Body)
	}
	if _, err := client.Gpu.Instances.Launch(context.Background(), &aireserveruntime.InstanceRequest{Accelerator: "H100_80GB"}); err == nil {
		t.Fatal("launch without a ceiling or quote must fail client-side")
	}
}

func TestGpuQuotedLaunchPreservesWorkloadAndCeiling(t *testing.T) {
	client, rs := newRouteServer(t, map[string]func(http.ResponseWriter, *http.Request){
		"POST /v1/gpu/instances": gpuJSON(202, map[string]string{"operationId": "op-1", "resourceId": "i-1"}),
		"POST /v1/gpu/clusters":  gpuJSON(202, map[string]string{"operationId": "op-2", "resourceId": "c-1"}),
	})
	ctx := context.Background()
	for _, key := range []string{"mine", "not-valid here", strings.Repeat("x", 181)} {
		if _, err := client.Gpu.Instances.Launch(ctx, &aireserveruntime.InstanceRequest{QuoteID: "q", IdempotencyKey: key}); err == nil {
			t.Fatal("accepted invalid GPU idempotency key")
		}
	}
	if len(rs.requests) != 0 {
		t.Fatal("invalid intent reached the gateway")
	}
	_, err := client.Gpu.Instances.Launch(ctx, &aireserveruntime.InstanceRequest{QuoteID: "q", MaxHourlyPrice: "0.000001", Accelerator: "H100_80GB", DiskGb: 50, SSHPublicKey: "ssh-ed25519 AAAA", Env: map[string]string{"A": "1"}, IdempotencyKey: "mine:001"})
	if err != nil {
		t.Fatal(err)
	}
	req := rs.last()
	if req.Headers.Get("Idempotency-Key") != "mine:001" {
		t.Fatalf("caller key not honoured")
	}
	if _, ok := req.Body["accelerator"]; ok {
		t.Fatal("priced fields must not accompany a quoteId")
	}
	if req.Body["quoteId"] != "q" || req.Body["sshPublicKey"] != "ssh-ed25519 AAAA" || req.Body["maxHourlyPrice"] != "0.000001" {
		t.Fatalf("body %v", req.Body)
	}
	if _, err := client.Gpu.Clusters.Launch(ctx, &aireserveruntime.ClusterRequest{QuoteID: "qc", Nodes: 8, MaxHourlyPrice: "2.750001"}); err != nil {
		t.Fatal(err)
	}
	if req := rs.last(); req.Body["nodes"] != nil || req.Body["maxHourlyPrice"] != "2.750001" || req.Body["quoteId"] != "qc" {
		t.Fatalf("cluster quote lost its ceiling: %v", req.Body)
	}
}

func TestGpuErrorsMapToTypedExceptions(t *testing.T) {
	client, _ := newRouteServer(t, map[string]func(http.ResponseWriter, *http.Request){
		"POST /v1/gpu/instances/quote": gpuJSON(409, map[string]interface{}{"error": map[string]interface{}{"message": "No capacity.", "type": "invalid_request_error", "code": "no_capacity",
			"details": map[string]interface{}{"reason": "price_ceiling", "cheapestEligibleUsdPerHour": "3.420000", "alternatives": []map[string]interface{}{{"region": "united_states", "totalRunningUsdPerHour": "2.890000"}}}}}),
		"POST /v1/gpu/instances":        gpuJSON(409, map[string]interface{}{"error": map[string]interface{}{"message": "Changed.", "type": "invalid_request_error", "code": "price_changed"}}),
		"DELETE /v1/gpu/volumes/v-1":    gpuJSON(409, map[string]interface{}{"error": map[string]interface{}{"message": "In use.", "type": "invalid_request_error", "code": "volume_in_use"}}),
		"GET /v1/gpu/instances/missing": gpuJSON(404, map[string]interface{}{"error": map[string]interface{}{"message": "Nope.", "type": "invalid_request_error", "code": "not_found"}}),
		"POST /v1/gpu/clusters/quote":   gpuJSON(409, map[string]interface{}{"error": map[string]interface{}{"message": "Expired.", "type": "invalid_request_error", "code": "quote_expired"}}),
	})
	ctx := context.Background()
	_, err := client.Gpu.Instances.Quote(ctx, &aireserveruntime.InstanceRequest{Accelerator: "H100_80GB", MaxHourlyPrice: "0.50"})
	var nc *types.NoCapacityError
	if !errors.As(err, &nc) || nc.Reason != "price_ceiling" || nc.CheapestEligibleUsdPerHour != "3.420000" || len(nc.Alternatives) != 1 {
		t.Fatalf("no_capacity mapping: %#v", err)
	}
	_, err = client.Gpu.Instances.Launch(ctx, &aireserveruntime.InstanceRequest{QuoteID: "q"})
	var pc *types.PriceChangedError
	if !errors.As(err, &pc) {
		t.Fatalf("price_changed mapping: %#v", err)
	}
	var qe *types.QuoteExpiredError
	if errors.As(err, &qe) {
		t.Fatal("price_changed must not be a QuoteExpiredError")
	}
	_, err = client.Gpu.Volumes.Delete(ctx, "v-1", nil)
	var ve *types.ValidationException
	if !errors.As(err, &ve) {
		t.Fatalf("volume_in_use mapping: %#v", err)
	}
	_, err = client.Gpu.Instances.Get(ctx, "missing")
	var nf *types.ResourceNotFoundException
	if !errors.As(err, &nf) {
		t.Fatalf("not_found mapping: %#v", err)
	}
	_, err = client.Gpu.Clusters.Quote(ctx, &aireserveruntime.ClusterRequest{Accelerator: "H200_141GB", Nodes: 2})
	if !errors.As(err, &qe) {
		t.Fatalf("quote_expired mapping: %#v", err)
	}
}

func TestGpuWaitFollowsTheOperationThenReadsTheResource(t *testing.T) {
	polls := 0
	client, _ := newRouteServer(t, map[string]func(http.ResponseWriter, *http.Request){
		"POST /v1/gpu/volumes": gpuJSON(202, map[string]string{"operationId": "op-v", "resourceId": "v-1"}),
		"GET /v1/gpu/operations/op-v": func(w http.ResponseWriter, r *http.Request) {
			polls++
			status := "in_progress"
			if polls > 1 {
				status = "succeeded"
			}
			gpuJSON(200, map[string]string{"id": "op-v", "status": status})(w, r)
		},
		"GET /v1/gpu/volumes/v-1": gpuJSON(200, map[string]interface{}{"id": "v-1", "name": "w", "status": "ready", "region": "europe", "sizeGb": 500, "hourlyRateUsd": "0.048000", "createdAt": "t"}),
		"GET /v1/gpu/operations/op-f": gpuJSON(200, map[string]interface{}{"id": "op-f", "status": "failed", "errorMessage": "growth_rejected:validation",
			"failure": map[string]string{"code": "growth_rejected:validation", "actor": "provider", "message": "cannot grow", "next": "make a new one"}}),
	})
	ctx := context.Background()
	op, err := client.Gpu.Volumes.Create(ctx, &aireserveruntime.CreateVolumeInput{Name: "w", Region: "europe", SizeGb: 500, AcknowledgeHourlyBilling: true})
	if err != nil {
		t.Fatal(err)
	}
	vol, err := op.WaitVolume(ctx, &aireserveruntime.WaitOptions{PollInterval: 1})
	if err != nil || vol.SizeGb != 500 {
		t.Fatalf("wait: %v %+v", err, vol)
	}
	if _, err := client.Gpu.Volumes.Create(ctx, &aireserveruntime.CreateVolumeInput{Name: "w", Region: "europe", SizeGb: 500}); err == nil {
		t.Fatal("create without the billing acknowledgement must fail client-side")
	}
	_, err = client.Gpu.Operations.Wait(ctx, "op-f", &aireserveruntime.WaitOptions{PollInterval: 1})
	var failed *types.OperationFailedError
	if !errors.As(err, &failed) || failed.Failure == nil || failed.Failure.Actor != "provider" || failed.Message != "cannot grow" {
		t.Fatalf("failure: %#v", err)
	}
}

func TestGpuWaitBudgetCoversEveryReadAndBackoff(t *testing.T) {
	for _, stage := range []string{"poll", "sleep", "resource"} {
		t.Run(stage, func(t *testing.T) {
			// Stop the handler when the request's own deadline cuts it off.
			slow := func(w http.ResponseWriter, r *http.Request) {
				select {
				case <-r.Context().Done():
				case <-time.After(2 * time.Second):
					gpuJSON(200, map[string]string{"status": "succeeded"})(w, r)
				}
			}
			poll := gpuJSON(200, map[string]string{"status": "succeeded"})
			if stage == "poll" {
				poll = slow
			} else if stage == "sleep" {
				poll = gpuJSON(200, map[string]string{"status": "in_progress"})
			}
			client, _ := newRouteServer(t, map[string]func(http.ResponseWriter, *http.Request){
				"POST /v1/gpu/instances":      gpuJSON(202, map[string]string{"operationId": "op-w", "resourceId": "i-w"}),
				"GET /v1/gpu/operations/op-w": poll,
				"GET /v1/gpu/instances/i-w":   slow,
			})
			ctx := context.Background()
			op, err := client.Gpu.Instances.Launch(ctx, &aireserveruntime.InstanceRequest{QuoteID: "q"})
			if err != nil {
				t.Fatal(err)
			}
			start := time.Now()
			opts := &aireserveruntime.WaitOptions{Timeout: 120, PollInterval: 3000}
			if stage == "resource" {
				_, err = op.Wait(ctx, opts)
			} else {
				_, err = client.Gpu.Operations.Wait(ctx, op.ID, opts)
			}
			var timeout *types.OperationTimeoutError
			if !errors.As(err, &timeout) || timeout.OperationID != op.ID || time.Since(start) >= time.Second {
				t.Fatalf("wait spent %s and returned %v", time.Since(start), err)
			}
		})
	}
}

func TestGpuWaitKeepsCallerCancellation(t *testing.T) {
	client, _ := newRouteServer(t, nil)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err := client.Gpu.Operations.Wait(ctx, "op-w", nil)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("caller cancellation became %v", err)
	}
}

func TestGpuGrowLogsRecoveryClusterSurface(t *testing.T) {
	client, rs := newRouteServer(t, map[string]func(http.ResponseWriter, *http.Request){
		"PATCH /v1/gpu/volumes/v-1":          gpuJSON(202, map[string]string{"operationId": "op-g", "resourceId": "v-1"}),
		"GET /v1/gpu/instances/i-1/logs":     gpuSSE("id: 1\ndata: {\"ts\":\"t\",\"source\":\"system\",\"line\":\"pull\"}\n\n"),
		"GET /v1/gpu/clusters/c-1/logs":      gpuSSE("id: 1\ndata: {\"ts\":\"t\",\"source\":\"container\",\"line\":\"rank 3\"}\n\n"),
		"PUT /v1/gpu/instances/i-1/recovery": gpuJSON(202, map[string]string{"operationId": "op-p", "resourceId": "i-1"}),
		"POST /v1/gpu/clusters":              gpuJSON(202, map[string]string{"operationId": "op-c", "resourceId": "c-1"}),
		"POST /v1/gpu/clusters/c-1/recover":  gpuJSON(202, map[string]string{"operationId": "op-cr", "resourceId": "c-1"}),
		"DELETE /v1/gpu/clusters/c-1":        gpuJSON(202, map[string]string{"operationId": "op-ct", "resourceId": "c-1"}),
		"POST /v1/gpu/ssh-keys":              gpuJSON(202, map[string]string{"operationId": "op-k", "resourceId": "key-1"}),
		"GET /v1/gpu/ssh-keys":               gpuJSON(200, map[string]interface{}{"data": []map[string]string{{"id": "key-1", "name": "laptop", "fingerprint": "SHA256:abc", "publicKey": "ssh-ed25519 AAAA", "state": "active", "createdAt": "t"}}}),
		"POST /v1/gpu/templates":             gpuJSON(202, map[string]string{"operationId": "op-t", "resourceId": "tpl-1"}),
		"GET /v1/gpu/usage":                  gpuJSON(200, map[string]interface{}{"data": []map[string]string{{"id": "ch-1", "resourceType": "pod", "resourceId": "i-1", "kind": "compute", "status": "captured", "amountUsd": "3.420000"}}, "nextCursor": "c2"}),
	})
	ctx := context.Background()
	if _, err := client.Gpu.Volumes.Grow(ctx, "v-1", &aireserveruntime.GrowVolumeInput{SizeGb: 750, MaxHourlyPrice: "0.06"}); err != nil {
		t.Fatal(err)
	}
	if req := rs.last(); req.Body["sizeGb"] != float64(750) || req.Body["maxHourlyPrice"] != "0.06" || req.Body["quoteId"] != nil {
		t.Fatalf("grow body %v", req.Body)
	}

	stream, err := client.Gpu.Instances.Logs(ctx, "i-1", &aireserveruntime.GpuLogOptions{Tail: 10, Source: "system", Since: "2026-10-12T20:00:00Z"})
	if err != nil {
		t.Fatal(err)
	}
	var lines []string
	for e := range stream.Events() {
		lines = append(lines, e.Line)
	}
	if stream.Err() != nil || len(lines) != 1 || lines[0] != "pull" {
		t.Fatalf("logs: %v %v", stream.Err(), lines)
	}
	if q := rs.last().Query; q["tail"] != "10" || q["source"] != "system" || q["since"] != "2026-10-12T20:00:00.000Z" {
		t.Fatalf("log query %v", q)
	}
	if _, err := client.Gpu.Instances.Logs(ctx, "i-1", &aireserveruntime.GpuLogOptions{Source: "kernel"}); err == nil {
		t.Fatal("unknown source must be refused client-side")
	}
	cstream, err := client.Gpu.Clusters.Logs(ctx, "c-1", &aireserveruntime.GpuLogOptions{Node: 3, Tail: 5})
	if err != nil {
		t.Fatal(err)
	}
	for range cstream.Events() {
	}
	if q := rs.last().Query; q["node"] != "3" || q["tail"] != "5" {
		t.Fatalf("cluster log query %v", q)
	}

	if _, err := client.Gpu.Instances.SetRecovery(ctx, "i-1", aireserveruntime.RecoveryPolicy{Mode: "restart", MaxAttempts: 3}, nil); err != nil {
		t.Fatal(err)
	}
	if req := rs.last(); req.Body["mode"] != "restart" || req.Body["maxAttempts"] != float64(3) {
		t.Fatalf("recovery body %v", req.Body)
	}
	if _, err := client.Gpu.Instances.SetRecovery(ctx, "i-1", aireserveruntime.RecoveryPolicy{Mode: "sometimes"}, nil); err == nil {
		t.Fatal("bad recovery mode must be refused")
	}

	if _, err := client.Gpu.Clusters.Launch(ctx, &aireserveruntime.ClusterRequest{Accelerator: "H200_141GB", Nodes: 2, MaxHourlyPrice: "100", SSHPublicKey: "ssh-ed25519 AAAA"}); err != nil {
		t.Fatal(err)
	}
	if req := rs.last(); req.Body["nodes"] != float64(2) || req.Body["registryCredentialId"] != nil || !strings.HasPrefix(req.Headers.Get("Idempotency-Key"), "sdk-cluster-launch-") {
		t.Fatalf("cluster launch %v", req.Body)
	}
	if _, err := client.Gpu.Clusters.Launch(ctx, &aireserveruntime.ClusterRequest{Accelerator: "H200_141GB", Nodes: 2}); err == nil {
		t.Fatal("cluster launch without a ceiling or quote must fail client-side")
	}
	if _, err := client.Gpu.Clusters.Recover(ctx, "c-1", nil); err != nil {
		t.Fatal(err)
	}
	if _, err := client.Gpu.Clusters.Terminate(ctx, "c-1", nil); err != nil {
		t.Fatal(err)
	}

	key, err := client.Gpu.SshKeys.Add(ctx, "laptop", "ssh-ed25519 AAAA", nil)
	if err != nil || key.Fingerprint != "SHA256:abc" {
		t.Fatalf("ssh key: %v %+v", err, key)
	}
	if _, err := client.Gpu.Templates.Create(ctx, &aireserveruntime.TemplateInput{Name: "vllm", ImageName: "vllm/vllm-openai:v0.11.0", Env: map[string]string{"HF_TOKEN": "x"}}); err != nil {
		t.Fatal(err)
	}
	if req := rs.last(); req.Body["containerDiskGb"] != float64(10) || req.Body["imageName"] != "vllm/vllm-openai:v0.11.0" {
		t.Fatalf("template body %v", req.Body)
	}
	usage, err := client.Gpu.Usage.List(ctx, "")
	if err != nil || usage.Charges[0].AmountUsd != "3.420000" || usage.NextCursor != "c2" {
		t.Fatalf("usage: %v %+v", err, usage)
	}
}

// --- Fixture corpus replay (SPEC §10) -------------------------------------

type exchange struct {
	Scenario string `json:"scenario"`
	Request  struct {
		Method string            `json:"method"`
		Path   string            `json:"path"`
		Query  map[string]string `json:"query"`
	} `json:"request"`
	Response struct {
		Status  int               `json:"status"`
		Headers map[string]string `json:"headers"`
		Body    json.RawMessage   `json:"body"`
	} `json:"response"`
}

func loadScenarios(t *testing.T, names ...string) []exchange {
	t.Helper()
	// aireserve-sdk keeps the corpus at <repo>/fixtures (two levels up from
	// go/aireserveruntime); the aireserve-sdk-go mirror at <repo>/fixtures (one up).
	var raw []byte
	var err error
	for _, candidate := range []string{filepath.Join("..", "..", "fixtures", "gpu", "exchanges.json"), filepath.Join("..", "fixtures", "gpu", "exchanges.json")} {
		if raw, err = os.ReadFile(candidate); err == nil {
			break
		}
	}
	if err != nil {
		t.Fatalf("fixture corpus not present: %v", err)
	}
	var corpus struct {
		Exchanges []exchange `json:"exchanges"`
	}
	if err := json.Unmarshal(raw, &corpus); err != nil {
		t.Fatal(err)
	}
	var out []exchange
	for _, e := range corpus.Exchanges {
		for _, n := range names {
			if e.Scenario == n {
				out = append(out, e)
			}
		}
	}
	return out
}

// replayServer answers each request with the next unused recorded exchange for
// its method + path (exact query preferred); the last match repeats.
func replayServer(t *testing.T, exchanges []exchange) (*aireserveruntime.Client, *routeServer, []exchange) {
	t.Helper()
	used := make([]bool, len(exchanges))
	var mu sync.Mutex
	rs := &routeServer{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		var body map[string]interface{}
		if len(raw) > 0 {
			_ = json.Unmarshal(raw, &body)
		}
		q := map[string]string{}
		for k, v := range r.URL.Query() {
			q[k] = v[0]
		}
		rs.mu.Lock()
		rs.requests = append(rs.requests, seenRequest{Method: r.Method, Path: r.URL.Path, Query: q, Headers: r.Header.Clone(), Body: body})
		rs.mu.Unlock()
		mu.Lock()
		defer mu.Unlock()
		var candidates, exact []int
		for i, e := range exchanges {
			if e.Request.Method != r.Method || e.Request.Path != r.URL.Path {
				continue
			}
			candidates = append(candidates, i)
			if sameQuery(e.Request.Query, q) {
				exact = append(exact, i)
			}
		}
		if len(candidates) == 0 {
			http.Error(w, "no recorded exchange", http.StatusNotFound)
			return
		}
		pool := candidates
		if len(exact) > 0 {
			pool = exact
		}
		index := pool[len(pool)-1]
		for _, i := range pool {
			if !used[i] {
				index = i
				break
			}
		}
		used[index] = true
		resp := exchanges[index].Response
		for k, v := range resp.Headers {
			w.Header().Set(k, v)
		}
		w.WriteHeader(resp.Status)
		var asString string
		if json.Unmarshal(resp.Body, &asString) == nil {
			_, _ = w.Write([]byte(asString))
			return
		}
		_, _ = w.Write(resp.Body)
	}))
	t.Cleanup(srv.Close)
	return aireserveruntime.New(aireserveruntime.Options{APIKey: "k", BaseURL: srv.URL, MaxRetries: -1}), rs, exchanges
}

func sameQuery(a, b map[string]string) bool {
	if len(a) != len(b) {
		return false
	}
	for k, v := range a {
		if b[k] != v {
			return false
		}
	}
	return true
}

func TestFixtureVMRelease(t *testing.T) {
	// Earlier GETs for the same ID are pre-handover or running snapshots.
	// Start replay at the release receipt so WaitAllocation must fetch the final bill.
	rows := loadScenarios(t, "vm-lifecycle")
	for len(rows) > 0 && rows[0].Request.Method != http.MethodDelete {
		rows = rows[1:]
	}
	if len(rows) < 3 {
		t.Fatal("missing VM release, completion or readback")
	}
	id := strings.TrimPrefix(rows[0].Request.Path, "/v1/gpu/machines/")
	client, rs, _ := replayServer(t, rows)
	ctx := context.Background()
	op, err := client.Gpu.Machines.Terminate(ctx, id, nil)
	if err != nil {
		t.Fatal(err)
	}
	final, err := op.WaitAllocation(ctx, &aireserveruntime.WaitOptions{Timeout: 2000})
	if err != nil {
		t.Fatal(err)
	}
	if rs.count() != 3 || rs.last().Path != rows[0].Request.Path || final.ID != id ||
		final.Status != "terminated" || final.Phase != "released" || final.TerminatedAt == nil {
		t.Fatalf("incomplete release: %+v", final)
	}
	var recorded struct {
		Billing aireserveruntime.GpuAllocationBilling `json:"billing"`
	}
	if err := json.Unmarshal(rows[2].Response.Body, &recorded); err != nil {
		t.Fatal(err)
	}
	if final.Billing != recorded.Billing || final.Billing.BillingImpact == "" || final.Billing.MeteredUsd == "" {
		t.Fatalf("missing or incorrect release charges: %+v", final.Billing)
	}
}

func TestFixtureMarketplaceLifecycle(t *testing.T) {
	client, rs, _ := replayServer(t, loadScenarios(t, "marketplace-lifecycle"))
	ctx := context.Background()
	fast := &aireserveruntime.WaitOptions{PollInterval: 1}
	op, err := client.Gpu.Instances.Launch(ctx, &aireserveruntime.InstanceRequest{Accelerator: "RTX_4090_24GB", Region: "united_states", MaxHourlyPrice: "0.50", Name: "sd-webui",
		SSHPublicKey: "ssh-ed25519 AAAA fixture", Ports: []aireserveruntime.GpuPort{{Port: 7860, Protocol: "http"}}, PublicPortsAcknowledged: true})
	if err != nil {
		t.Fatal(err)
	}
	instance, err := op.Wait(ctx, fast)
	if err != nil {
		t.Fatal(err)
	}
	if instance.Status != "running" || instance.Accelerator.Model != "RTX_4090_24GB" || instance.Price.UsdPerHour != "0.340000" || !instance.Capabilities.StopPreservesRootDisk || instance.Capabilities.PersistentVolumes {
		t.Fatalf("instance %+v", instance)
	}
	conn, err := client.Gpu.Instances.Connections(ctx, instance.ID)
	if err != nil {
		t.Fatal(err)
	}
	// AIR-1679: the marketplace `ssh -p <port> user@host` shape is structured, not nil.
	if conn.SSH == nil || conn.SSH.Command != "ssh -p 35410 root@198.51.100.7" || conn.SSH.Host != "198.51.100.7" || conn.SSH.Port != 35410 {
		t.Fatalf("ssh %+v", conn.SSH)
	}
	if _, err := client.Gpu.Instances.Get(ctx, instance.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := client.Gpu.Instances.Connections(ctx, instance.ID); err != nil {
		t.Fatal(err)
	}
	stream, err := client.Gpu.Instances.Logs(ctx, instance.ID, &aireserveruntime.GpuLogOptions{Tail: 10, Source: "container"})
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	for e := range stream.Events() {
		n++
		if !strings.Contains(e.Line, "[container] marketplace") {
			t.Fatalf("unexpected line %q", e.Line)
		}
	}
	if n == 0 || stream.Err() != nil {
		t.Fatalf("logs: %d lines, err %v", n, stream.Err())
	}
	for _, step := range []struct {
		run  func() (*aireserveruntime.GpuOperation, error)
		want string
	}{
		{func() (*aireserveruntime.GpuOperation, error) {
			return client.Gpu.Instances.Stop(ctx, instance.ID, nil)
		}, "stopped"},
		{func() (*aireserveruntime.GpuOperation, error) {
			return client.Gpu.Instances.Start(ctx, instance.ID, nil)
		}, "running"},
		{func() (*aireserveruntime.GpuOperation, error) {
			return client.Gpu.Instances.Terminate(ctx, instance.ID, nil)
		}, "terminated"},
	} {
		op, err := step.run()
		if err != nil {
			t.Fatal(err)
		}
		got, err := op.Wait(ctx, fast)
		if err != nil || got.Status != step.want {
			t.Fatalf("want %s: %v %+v", step.want, err, got)
		}
	}
	blob, _ := json.Marshal(rs.requests)
	if lower := strings.ToLower(string(blob)); strings.Contains(lower, "vast") || strings.Contains(lower, "runpod") {
		t.Fatal("a provider name reached the wire")
	}
}

func TestFixtureClusterNoProviderAndQuoteRefusals(t *testing.T) {
	client, rs, _ := replayServer(t, loadScenarios(t, "cluster-no-capacity", "instance-quote-no-capacity"))
	ctx := context.Background()
	_, err := client.Gpu.Clusters.Quote(ctx, &aireserveruntime.ClusterRequest{Accelerator: "RTX_4090_24GB", Nodes: 2, GpusPerNode: 1})
	var nc *types.NoCapacityError
	if !errors.As(err, &nc) || nc.Reason != "no_stock" {
		t.Fatalf("cluster no_capacity: %#v", err)
	}
	if lower := strings.ToLower(nc.Message); strings.Contains(lower, "vast") || strings.Contains(lower, "runpod") {
		t.Fatal("refusal names a provider")
	}
	if rs.last().Body["registryCredentialId"] != nil {
		t.Fatal("cluster quote carried a registry credential")
	}
	_, err = client.Gpu.Instances.Quote(ctx, &aireserveruntime.InstanceRequest{Accelerator: "H100_80GB", MaxHourlyPrice: "0.50"})
	if !errors.As(err, &nc) || nc.Reason != "price_ceiling" || nc.CheapestEligibleUsdPerHour == "" {
		t.Fatalf("instance price_ceiling: %#v", err)
	}
}

func TestFixtureVolumeGrowAndCluster(t *testing.T) {
	client, rs, exchanges := replayServer(t, loadScenarios(t, "volume-grow"))
	ctx := context.Background()
	fast := &aireserveruntime.WaitOptions{PollInterval: 1}
	parts := strings.Split(exchanges[0].Request.Path, "/")
	volumeID := parts[len(parts)-1]
	before, err := client.Gpu.Volumes.Get(ctx, volumeID)
	if err != nil {
		t.Fatal(err)
	}
	_, err = client.Gpu.Volumes.Grow(ctx, volumeID, &aireserveruntime.GrowVolumeInput{SizeGb: 500, MaxHourlyPrice: "0.000001"})
	var nc *types.NoCapacityError
	if !errors.As(err, &nc) || nc.Reason != "price_ceiling" {
		t.Fatalf("grow ceiling: %#v", err)
	}
	if req := rs.last(); req.Method != "PATCH" || req.Body["sizeGb"] != float64(500) || req.Body["maxHourlyPrice"] != "0.000001" {
		t.Fatalf("capped grow request: %v", req.Body)
	}
	after, _ := client.Gpu.Volumes.Get(ctx, volumeID)
	if after.SizeGb != before.SizeGb {
		t.Fatal("a refused grow changed the volume")
	}
	op, err := client.Gpu.Volumes.Grow(ctx, volumeID, &aireserveruntime.GrowVolumeInput{SizeGb: 500})
	if err != nil {
		t.Fatal(err)
	}
	req := rs.last()
	if _, capped := req.Body["maxHourlyPrice"]; req.Method != "PATCH" || req.Body["sizeGb"] != float64(500) || capped {
		t.Fatalf("uncapped grow request: %v", req.Body)
	}
	grown, err := op.WaitVolume(ctx, fast)
	if err != nil || grown.SizeGb != 500 {
		t.Fatalf("grow: %v %+v", err, grown)
	}
	for _, r := range rs.requests {
		if r.Path == "/v1/gpu/quotes" {
			t.Fatal("the SDK must never call the legacy quote route")
		}
	}

	client, rs, _ = replayServer(t, loadScenarios(t, "cluster"))
	quote, err := client.Gpu.Clusters.Quote(ctx, &aireserveruntime.ClusterRequest{Accelerator: "H200_141GB", Nodes: 8, GpusPerNode: 8, Region: "europe", Storage: &aireserveruntime.GpuStorageRequest{PersistentGb: 2000, MountPath: "/workspace"}})
	if err != nil || quote.TotalGpus != 64 {
		t.Fatalf("cluster quote: %v %+v", err, quote)
	}
	cop, err := client.Gpu.Clusters.Launch(ctx, &aireserveruntime.ClusterRequest{QuoteID: quote.QuoteID, SSHPublicKey: "ssh-ed25519 AAAA fixture"})
	if err != nil {
		t.Fatal(err)
	}
	cluster, err := cop.WaitCluster(ctx, fast)
	if err != nil || cluster.Status != "running" {
		t.Fatalf("cluster: %v %+v", err, cluster)
	}
	conn, err := client.Gpu.Clusters.Connections(ctx, cluster.ID)
	if err != nil || conn.Primary == nil || len(conn.Nodes) != 8 {
		t.Fatalf("connections: %v %+v", err, conn)
	}
	stream, err := client.Gpu.Clusters.Logs(ctx, cluster.ID, &aireserveruntime.GpuLogOptions{Node: 5, Tail: 3})
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	for range stream.Events() {
		n++
	}
	if n == 0 || rs.last().Query["node"] != "5" || rs.last().Query["tail"] != "3" {
		t.Fatalf("cluster logs: %d lines, query %v", n, rs.last().Query)
	}
}
