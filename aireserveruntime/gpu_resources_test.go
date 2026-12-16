package aireserveruntime_test

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"math"
	"net/http"
	"testing"
	"time"

	"github.com/Audacity-Investments/aireserve-sdk-go/aireserveruntime"
	"github.com/Audacity-Investments/aireserve-sdk-go/aireserveruntime/types"
)

func (rs *routeServer) count() int {
	rs.mu.Lock()
	defer rs.mu.Unlock()
	return len(rs.requests)
}

func TestGpuTemplatePatchPreservesExplicitCollections(t *testing.T) {
	client, rs := newRouteServer(t, map[string]func(http.ResponseWriter, *http.Request){
		"PATCH /v1/gpu/templates/t": gpuJSON(202, map[string]string{"resourceId": "t", "operationId": "op"}),
	})
	inactive := false
	for _, tc := range []struct {
		patch aireserveruntime.TemplateInput
		want  string
	}{
		{aireserveruntime.TemplateInput{Env: map[string]string{}}, `{"env":{}}`},
		{aireserveruntime.TemplateInput{Ports: []aireserveruntime.GpuPort{}, DockerStartCmd: []string{}}, `{"dockerStartCmd":[],"ports":[]}`},
		{aireserveruntime.TemplateInput{Name: "renamed", IsActive: &inactive}, `{"isActive":false,"name":"renamed"}`},
		{aireserveruntime.TemplateInput{
			Env: map[string]string{"A": "1"}, DockerStartCmd: []string{"run"},
			Ports: []aireserveruntime.GpuPort{{Port: 8080, Protocol: "http"}},
		}, `{"dockerStartCmd":["run"],"env":{"A":"1"},"ports":[{"port":8080,"protocol":"http"}]}`},
	} {
		if _, err := client.Gpu.Templates.Update(context.Background(), "t", &tc.patch); err != nil {
			t.Fatal(err)
		}
		if got, _ := json.Marshal(rs.last().Body); string(got) != tc.want {
			t.Errorf("patch = %s, want %s", got, tc.want)
		}
	}
}

func TestGpuInvalidReceiptsKeepTheSentKey(t *testing.T) {
	for _, tc := range []struct {
		name, body, key string
	}{
		{"empty", "", ""},
		{"malformed", `{"operationId":`, "my-intent"},
		{"null", `null`, ""},
		{"empty object", `{}`, "my-intent"},
		{"missing resource", `{"operationId":"op"}`, ""},
		{"missing operation", `{"resourceId":"r"}`, "my-intent"},
		{"blank operation", `{"resourceId":"r","operationId":" "}`, ""},
		{"contradictory receipt", `{"accepted":false,"resourceId":"r","operationId":"op"}`, "my-intent"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			client, rs := newRouteServer(t, map[string]func(http.ResponseWriter, *http.Request){
				"POST /v1/gpu/instances": func(w http.ResponseWriter, r *http.Request) {
					w.WriteHeader(http.StatusAccepted)
					_, _ = io.WriteString(w, tc.body)
				},
			})
			input := &aireserveruntime.InstanceRequest{QuoteID: "quote", IdempotencyKey: tc.key}
			op, err := client.Gpu.Instances.Launch(context.Background(), input)
			var mutation *aireserveruntime.GpuMutationError
			var sdk *types.SdkError
			if op != nil || !errors.As(err, &mutation) || !errors.As(err, &sdk) || sdk.Retryable {
				t.Fatalf("expected a receipt error, got %+v, %v", op, err)
			}
			sent := rs.last().Headers.Get("Idempotency-Key")
			if rs.count() != 1 || sent == "" || mutation.IdempotencyKey != sent || (tc.key != "" && sent != tc.key) {
				t.Fatalf("expected one recoverable write, got %d, key %q, error key %q", rs.count(), sent, mutation.IdempotencyKey)
			}
		})
	}
}

func TestGpuGatewayFailuresKeepTheSentKeyAndCause(t *testing.T) {
	for _, tc := range []struct {
		status int
		key    string
		body   string
	}{
		{502, "", ""},
		{504, "my-intent", `{"error":{"code":"upstream_error"}}`},
		{500, "", "not JSON"},
		{408, "", ""},
		{409, "my-intent", `{"error":{"code":"no_capacity"}}`},
	} {
		t.Run(http.StatusText(tc.status), func(t *testing.T) {
			client, rs := newRouteServer(t, map[string]func(http.ResponseWriter, *http.Request){
				"POST /v1/gpu/instances": func(w http.ResponseWriter, r *http.Request) {
					w.WriteHeader(tc.status)
					_, _ = io.WriteString(w, tc.body)
				},
			})
			op, err := client.Gpu.Instances.Launch(context.Background(), &aireserveruntime.InstanceRequest{
				QuoteID: "q", IdempotencyKey: tc.key,
			})
			var mutation *aireserveruntime.GpuMutationError
			var api *types.APIError
			if op != nil || rs.count() != 1 || !errors.As(err, &api) || api.StatusCode != tc.status {
				t.Fatalf("expected one failed write, got %+v, %v after %d requests", op, err, rs.count())
			}
			if tc.status == 409 {
				var refusal *types.NoCapacityError
				if errors.As(err, &mutation) || !errors.As(err, &refusal) {
					t.Fatalf("a definitive refusal is not ambiguous: %v", err)
				}
				return
			}
			sent := rs.last().Headers.Get("Idempotency-Key")
			if !errors.As(err, &mutation) || sent == "" || mutation.IdempotencyKey != sent || (tc.key != "" && sent != tc.key) {
				t.Fatalf("unrecoverable write after HTTP %d: %v", tc.status, err)
			}
		})
	}
}

func TestGpuSshKeyMutationReceipts(t *testing.T) {
	client, rs := newRouteServer(t, map[string]func(http.ResponseWriter, *http.Request){
		"POST /v1/gpu/ssh-keys": gpuJSON(202, map[string]string{"operationId": "op"}),
		"DELETE /v1/gpu/ssh-keys/k": func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusNoContent)
		},
	})
	ctx := context.Background()
	var mutation *aireserveruntime.GpuMutationError
	if _, err := client.Gpu.SshKeys.Add(ctx, "example", "public", nil); !errors.As(err, &mutation) || rs.count() != 1 {
		t.Fatalf("missing key ID must fail before list: %v", err)
	}
	badKey := "bad"
	if err := client.Gpu.SshKeys.Revoke(ctx, "k", &badKey); err == nil || rs.count() != 1 {
		t.Fatal("invalid intent reached the revoke route")
	}
	key := "revoke:01"
	if err := client.Gpu.SshKeys.Revoke(ctx, "k", &key); err != nil || rs.last().Headers.Get("Idempotency-Key") != key {
		t.Fatalf("revoke should not need a response body: %v", err)
	}
}

func TestGpuResourceListsAndReadbacksFollowOpaqueCursors(t *testing.T) {
	const cursor = "a+b/c?d=e&f"
	routes := map[string]func(http.ResponseWriter, *http.Request){
		"POST /v1/gpu/ssh-keys":     gpuJSON(202, map[string]string{"resourceId": "ssh-keys-2"}),
		"POST /v1/gpu/registries":   gpuJSON(202, map[string]string{"operationId": "op", "resourceId": "registries-2"}),
		"GET /v1/gpu/operations/op": gpuJSON(200, map[string]string{"status": "succeeded"}),
	}
	for _, resource := range []string{"instances", "clusters", "volumes", "templates", "registries", "ssh-keys"} {
		routes["GET /v1/gpu/"+resource] = func(w http.ResponseWriter, r *http.Request) {
			switch {
			case r.URL.RawQuery == "":
				gpuJSON(200, map[string]any{"data": []map[string]string{{"id": resource + "-1"}}, "nextCursor": cursor})(w, r)
			case r.URL.Query().Get("cursor") == cursor:
				gpuJSON(200, map[string]any{"data": []map[string]string{{"id": resource + "-2"}}, "nextCursor": ""})(w, r)
			default:
				t.Errorf("corrupt cursor: %s", r.URL.RawQuery)
				w.WriteHeader(http.StatusBadRequest)
			}
		}
	}
	client, _ := newRouteServer(t, routes)
	ctx := context.Background()
	if rows, err := client.Gpu.Instances.List(ctx); err != nil || len(rows) != 2 || rows[0].ID != "instances-1" || rows[1].ID != "instances-2" {
		t.Fatalf("instances: %+v, %v", rows, err)
	}
	if rows, err := client.Gpu.Clusters.List(ctx); err != nil || len(rows) != 2 || rows[1].ID != "clusters-2" {
		t.Fatalf("clusters: %+v, %v", rows, err)
	}
	if rows, err := client.Gpu.Volumes.List(ctx); err != nil || len(rows) != 2 || rows[1].ID != "volumes-2" {
		t.Fatalf("volumes: %+v, %v", rows, err)
	}
	if rows, err := client.Gpu.Templates.List(ctx); err != nil || len(rows) != 2 || rows[1].ID != "templates-2" {
		t.Fatalf("templates: %+v, %v", rows, err)
	}
	if rows, err := client.Gpu.Registries.List(ctx); err != nil || len(rows) != 2 || rows[1].ID != "registries-2" {
		t.Fatalf("registries: %+v, %v", rows, err)
	}
	if key, err := client.Gpu.SshKeys.Add(ctx, "example", "public", nil); err != nil || key.ID != "ssh-keys-2" {
		t.Fatalf("added key: %+v, %v", key, err)
	}
	op, err := client.Gpu.Registries.Add(ctx, &aireserveruntime.AddRegistryInput{Name: "example"})
	if err != nil {
		t.Fatal(err)
	}
	if row, err := op.WaitRegistry(ctx, nil); err != nil || row == nil || row.ID != "registries-2" {
		t.Fatalf("added registry: %+v, %v", row, err)
	}
}

func TestGpuListsNeverReturnPartialResults(t *testing.T) {
	for _, tc := range []struct {
		name     string
		page     map[string]any
		requests int
	}{
		{"cycle", map[string]any{"data": []any{}, "nextCursor": "b"}, 3},
		{"missing data", map[string]any{"nextCursor": "b"}, 2},
		{"null data", map[string]any{"data": nil}, 2},
		{"null row", map[string]any{"data": []any{nil}}, 2},
		{"missing id", map[string]any{"data": []any{map[string]string{}}}, 2},
		{"blank id", map[string]any{"data": []any{map[string]string{"id": " "}}}, 2},
		{"non-string cursor", map[string]any{"data": []any{}, "nextCursor": 3}, 2},
		{"blank cursor", map[string]any{"data": []any{}, "nextCursor": " "}, 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			client, rs := newRouteServer(t, map[string]func(http.ResponseWriter, *http.Request){
				"GET /v1/gpu/instances": func(w http.ResponseWriter, r *http.Request) {
					if r.URL.Query().Get("cursor") == "a" {
						gpuJSON(200, tc.page)(w, r)
						return
					}
					gpuJSON(200, map[string]any{"data": []map[string]string{{"id": "first"}}, "nextCursor": "a"})(w, r)
				},
			})
			rows, err := client.Gpu.Instances.List(context.Background())
			if err == nil || rows != nil || rs.count() != tc.requests {
				t.Fatalf("expected a pagination error, got %+v, %v after %d requests", rows, err, rs.count())
			}
		})
	}
}

func TestGpuReadbacksStopAtTheMatchingID(t *testing.T) {
	page := func(w http.ResponseWriter, r *http.Request) {
		if r.URL.RawQuery != "" {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		gpuJSON(200, map[string]any{"data": []map[string]string{{"id": "other"}, {"id": "target"}}, "nextCursor": "b"})(w, r)
	}
	client, rs := newRouteServer(t, map[string]func(http.ResponseWriter, *http.Request){
		"POST /v1/gpu/ssh-keys":     gpuJSON(202, map[string]string{"resourceId": "target"}),
		"POST /v1/gpu/registries":   gpuJSON(202, map[string]string{"operationId": "op", "resourceId": "target"}),
		"GET /v1/gpu/operations/op": gpuJSON(200, map[string]string{"status": "succeeded"}),
		"GET /v1/gpu/ssh-keys":      page,
		"GET /v1/gpu/registries":    page,
	})
	ctx := context.Background()
	if key, err := client.Gpu.SshKeys.Add(ctx, "example", "public", nil); err != nil || key == nil || key.ID != "target" || rs.count() != 2 {
		t.Fatalf("SSH readback: %+v, %v", key, err)
	}
	op, err := client.Gpu.Registries.Add(ctx, &aireserveruntime.AddRegistryInput{Name: "example"})
	if err != nil {
		t.Fatal(err)
	}
	if row, err := op.WaitRegistry(ctx, nil); err != nil || row == nil || row.ID != "target" || rs.count() != 5 {
		t.Fatalf("registry readback: %+v, %v", row, err)
	}
	if rows, err := client.Gpu.Registries.List(ctx); err == nil || rows != nil || rs.count() != 7 {
		t.Fatalf("public list must fail on the next page: %+v, %v", rows, err)
	}
}

func TestGpuWaitRejectsOutOfRangeDurationsBeforePolling(t *testing.T) {
	const maxMillis = math.MaxInt64 / int64(time.Millisecond)
	client, rs := newRouteServer(t, map[string]func(http.ResponseWriter, *http.Request){
		"GET /v1/gpu/operations/op": gpuJSON(200, map[string]string{"status": "succeeded"}),
	})
	for _, opts := range []aireserveruntime.WaitOptions{
		{Timeout: -1}, {PollInterval: -1}, {Timeout: maxMillis + 1}, {PollInterval: maxMillis + 1},
	} {
		var sdk *types.SdkError
		if _, err := client.Gpu.Operations.Wait(context.Background(), "op", &opts); !errors.As(err, &sdk) || rs.count() != 0 {
			t.Fatalf("invalid wait options %+v: %v after %d requests", opts, err, rs.count())
		}
	}
	if _, err := client.Gpu.Operations.Wait(context.Background(), "op", &aireserveruntime.WaitOptions{Timeout: maxMillis}); err != nil {
		t.Fatal(err)
	}
}

func TestGpuWaitRejectsMissingOrMismatchedReadback(t *testing.T) {
	for _, body := range []any{nil, map[string]string{}, map[string]string{"id": "other"}} {
		client, _ := newRouteServer(t, map[string]func(http.ResponseWriter, *http.Request){
			"POST /v1/gpu/instances":    gpuJSON(202, map[string]string{"operationId": "op", "resourceId": "i"}),
			"GET /v1/gpu/operations/op": gpuJSON(200, map[string]string{"status": "succeeded"}),
			"GET /v1/gpu/instances/i":   gpuJSON(200, body),
		})
		op, err := client.Gpu.Instances.Launch(context.Background(), &aireserveruntime.InstanceRequest{QuoteID: "quote"})
		if err != nil {
			t.Fatal(err)
		}
		var sdk *types.SdkError
		if row, err := op.Wait(context.Background(), nil); row != nil || !errors.As(err, &sdk) {
			t.Fatalf("accepted incorrect readback: %+v, %v", row, err)
		}
	}
}

func TestGpuTypedWaitersRejectTheWrongKindBeforePolling(t *testing.T) {
	client, rs := newRouteServer(t, map[string]func(http.ResponseWriter, *http.Request){
		"POST /v1/gpu/instances":    gpuJSON(202, map[string]string{"operationId": "op", "resourceId": "i"}),
		"POST /v1/gpu/registries":   gpuJSON(202, map[string]string{"operationId": "op", "resourceId": "r"}),
		"GET /v1/gpu/operations/op": gpuJSON(200, map[string]string{"status": "succeeded"}),
	})
	ctx := context.Background()
	if _, err := client.Gpu.Registries.Add(ctx, nil); err == nil || rs.count() != 0 {
		t.Fatal("nil registry input must fail before the request")
	}
	registry, err := client.Gpu.Registries.Add(ctx, &aireserveruntime.AddRegistryInput{Name: "example"})
	if err != nil {
		t.Fatal(err)
	}
	instance, err := client.Gpu.Instances.Launch(ctx, &aireserveruntime.InstanceRequest{QuoteID: "quote"})
	if err != nil || instance.IdempotencyKey != rs.last().Headers.Get("Idempotency-Key") {
		t.Fatalf("launch: %+v, %v", instance, err)
	}
	_, instanceErr := registry.Wait(ctx, nil)
	_, clusterErr := instance.WaitCluster(ctx, nil)
	_, volumeErr := instance.WaitVolume(ctx, nil)
	_, templateErr := instance.WaitTemplate(ctx, nil)
	_, registryErr := instance.WaitRegistry(ctx, nil)
	for _, err := range []error{instanceErr, clusterErr, volumeErr, templateErr, registryErr} {
		var sdk *types.SdkError
		if !errors.As(err, &sdk) || rs.count() != 2 {
			t.Fatalf("wrong-kind wait: %v after %d requests", err, rs.count())
		}
	}
	if err := registry.WaitDone(ctx, nil); err != nil || rs.count() != 3 {
		t.Fatalf("WaitDone must only poll: %v", err)
	}
}

func TestGpuRegistryNotFoundIsOnlySuccessAfterDelete(t *testing.T) {
	accepted := gpuJSON(202, map[string]string{"operationId": "op", "resourceId": "r"})
	client, rs := newRouteServer(t, map[string]func(http.ResponseWriter, *http.Request){
		"PATCH /v1/gpu/registries/r":  accepted,
		"DELETE /v1/gpu/registries/r": accepted,
		"GET /v1/gpu/operations/op":   gpuJSON(200, map[string]string{"status": "succeeded"}),
		"GET /v1/gpu/registries":      gpuJSON(200, map[string]any{"data": []map[string]string{{"id": "other"}}}),
	})
	ctx := context.Background()
	rotate, err := client.Gpu.Registries.Rotate(ctx, "r", "", nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	var missing *types.ResourceNotFoundException
	if row, err := rotate.WaitRegistry(ctx, nil); row != nil || !errors.As(err, &missing) {
		t.Fatalf("missing registry on rotate: %+v, %v", row, err)
	}
	remove, err := client.Gpu.Registries.Delete(ctx, "r", nil)
	if err != nil {
		t.Fatal(err)
	}
	if row, err := remove.WaitRegistry(ctx, nil); row != nil || err != nil || rs.last().Path != "/v1/gpu/operations/op" {
		t.Fatalf("delete must skip readback: %+v, %v", row, err)
	}
}
