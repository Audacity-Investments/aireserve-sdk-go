package aireserveruntime

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/Audacity-Investments/aireserve-sdk-go/aireserveruntime/types"
)

type gpuRoundTrip func(*http.Request) (*http.Response, error)

func (f gpuRoundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func gpuTransportClient(timeout time.Duration, send gpuRoundTrip) *Client {
	return New(Options{
		APIKey: "k", BaseURL: "https://example.invalid", Timeout: timeout,
		HTTPClient: &http.Client{Transport: send},
	})
}

func gpuResponse(body string) *http.Response {
	return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(body))}
}

func TestGpuLostResponsePreservesTheGeneratedKey(t *testing.T) {
	var keys []string
	client := gpuTransportClient(NoTimeout, func(r *http.Request) (*http.Response, error) {
		keys = append(keys, r.Header.Get("Idempotency-Key"))
		return nil, io.ErrUnexpectedEOF
	})
	_, err := client.Gpu.Clusters.Launch(context.Background(), &ClusterRequest{QuoteID: "q"})
	var mutation *GpuMutationError
	if !errors.As(err, &mutation) || !errors.Is(err, io.ErrUnexpectedEOF) || len(keys) != 1 || keys[0] == "" || mutation.IdempotencyKey != keys[0] {
		t.Fatalf("lost response: keys %v, error %v", keys, err)
	}
}

func TestGpuListStopsAtPageLimit(t *testing.T) {
	pages := 0
	client := gpuTransportClient(NoTimeout, func(r *http.Request) (*http.Response, error) {
		pages++
		if pages > gpuListPageLimit {
			t.Fatal("unbounded pagination")
		}
		return gpuResponse(fmt.Sprintf(`{"data":[{"id":"r"}],"nextCursor":"%d"}`, pages)), nil
	})
	if rows, err := client.Gpu.Volumes.List(context.Background()); err == nil || rows != nil || pages != gpuListPageLimit {
		t.Fatalf("got %d rows after %d pages, error %v", len(rows), pages, err)
	}
}

func TestGpuRegistryPagesShareWaitDeadline(t *testing.T) {
	var deadlines []time.Time
	client := gpuTransportClient(NoTimeout, func(r *http.Request) (*http.Response, error) {
		deadline, ok := r.Context().Deadline()
		if !ok {
			t.Fatal("unbounded wait request")
		}
		deadlines = append(deadlines, deadline)
		switch r.URL.RequestURI() {
		case "/v1/gpu/operations/op":
			return gpuResponse(`{"status":"succeeded"}`), nil
		case "/v1/gpu/registries":
			return gpuResponse(`{"data":[{"id":"other"}],"nextCursor":"next"}`), nil
		case "/v1/gpu/registries?cursor=next":
			return gpuResponse(`{"data":[{"id":"r"}]}`), nil
		default:
			t.Fatalf("unexpected wait request: %s", r.URL)
			return nil, nil
		}
	})
	op := &GpuOperation{ID: "op", ResourceID: "r", t: client.Gpu.Registries.t, resource: resourceRegistries}
	row, err := op.WaitRegistry(context.Background(), &WaitOptions{Timeout: 500})
	if err != nil || row == nil || len(deadlines) != 3 || deadlines[0] != deadlines[1] || deadlines[1] != deadlines[2] {
		t.Fatalf("wait deadlines: %v, error %v", deadlines, err)
	}
}

func TestGpuLogWindowOpeningDeadline(t *testing.T) {
	for _, stage := range []string{"initial", "reconnect"} {
		t.Run(stage, func(t *testing.T) {
			var cursors []string
			client := gpuTransportClient(50*time.Millisecond, func(r *http.Request) (*http.Response, error) {
				cursors = append(cursors, r.Header.Get("Last-Event-ID"))
				if stage == "reconnect" && len(cursors) == 1 {
					return gpuResponse("id: 7\ndata: {\"ts\":\"t\",\"source\":\"system\",\"line\":\"ready\"}\n\nretry: 1\n\n"), nil
				}
				<-r.Context().Done() // no response headers
				return nil, r.Context().Err()
			})
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			defer cancel()
			logs := client.Gpu.Instances.Logs
			if stage == "reconnect" {
				logs = client.Gpu.Clusters.Logs
			}
			stream, err := logs(ctx, "r", nil)
			if err != nil {
				t.Fatal(err)
			}
			for range stream.Events() {
			}
			var sdk *types.SdkError
			if err := stream.Err(); !errors.As(err, &sdk) || !errors.Is(err, context.DeadlineExceeded) || ctx.Err() != nil {
				t.Fatalf("header timeout: %v (parent %v)", err, ctx.Err())
			}
			if stage == "reconnect" && (len(cursors) != 2 || cursors[0] != "" || cursors[1] != "7") {
				t.Fatalf("reconnect cursors: %q", cursors)
			}
		})
	}
}

func TestGpuLogBodyOutlivesHeaderTimeout(t *testing.T) {
	const timeout = 100 * time.Millisecond
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.(http.Flusher).Flush()
		select {
		case <-r.Context().Done():
		case <-time.After(2 * timeout):
			_, _ = io.WriteString(w, "id: 1\ndata: {\"ts\":\"t\",\"source\":\"container\",\"line\":\"\"}\n\n")
		}
	}))
	defer srv.Close()
	client := New(Options{APIKey: "k", BaseURL: srv.URL, Timeout: timeout})
	stream, err := client.Gpu.Instances.Logs(context.Background(), "i", nil)
	if err != nil {
		t.Fatal(err)
	}
	event, ok := <-stream.Events()
	if !ok || event.EventID != "1" || event.Line != "" || stream.Err() != nil {
		t.Fatalf("late empty line: %+v, %v", event, stream.Err())
	}
}

func TestGpuLogWorkerReleasesItsContextWithoutClose(t *testing.T) {
	for _, tc := range []struct {
		name, body, errorCode string
	}{
		{"clean EOF", ": heartbeat\n\n", ""},
		{"malformed", "id: 7\ndata: {\n\n", "STREAM_ERROR"},
		{"relay error", "event: error\ndata: {\"code\":\"relay_failed\"}\n\n", "relay_failed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			parent, cancel := context.WithCancel(context.Background())
			defer cancel()
			var worker context.Context
			// Without a header timer, the request uses the worker context directly.
			client := gpuTransportClient(NoTimeout, func(r *http.Request) (*http.Response, error) {
				worker = r.Context()
				return gpuResponse(tc.body), nil
			})
			stream, err := client.Gpu.Instances.Logs(parent, "i", nil)
			if err != nil {
				t.Fatal(err)
			}
			for event := range stream.Events() {
				t.Errorf("unexpected event: %+v", event)
			}
			err = stream.Err()
			var failure *types.ModelStreamErrorException
			if tc.errorCode == "" && err != nil || tc.errorCode != "" && (!errors.As(err, &failure) || failure.ErrorCode != tc.errorCode) {
				t.Fatalf("stream error: %v, want code %q", err, tc.errorCode)
			}
			if worker == nil || worker.Err() != context.Canceled || parent.Err() != nil {
				t.Fatal("worker must release its context and leave the caller active")
			}
		})
	}
}

func TestGpuMalformedLogDoesNotEmitOrAdvanceCursor(t *testing.T) {
	for _, invalid := range []string{`{`, `null`, `{}`, `{"line":null}`, `{"line":"partial","source":1}`} {
		client := gpuTransportClient(NoTimeout, func(r *http.Request) (*http.Response, error) {
			return gpuResponse("retry: 1\nid: 7\ndata: " + invalid + "\n\n"), nil
		})
		events := make(chan GpuLogEvent, 1)
		cursor := "6"
		retry, err := client.Gpu.Instances.t.logWindow(context.Background(), "/logs", cursor, &cursor, events)
		var stream *types.ModelStreamErrorException
		if !errors.As(err, &stream) || cursor != "6" || len(events) != 0 || retry != -1 {
			t.Errorf("frame %q: cursor %q, emitted %d, retry %d, error %v", invalid, cursor, len(events), retry, err)
		}
	}
}
