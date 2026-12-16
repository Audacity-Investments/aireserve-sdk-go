package audacityadmin

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"
)

type countedInput struct{ calls atomic.Int32 }

func (v *countedInput) MarshalJSON() ([]byte, error) { return json.Marshal(v.calls.Add(1)) }

func fixture(t *testing.T, handler http.HandlerFunc) *Client {
	t.Helper()
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)
	client, err := New(Options{BaseURL: server.URL, ManagementToken: "fixture", AutoConfirm: true})
	if err != nil {
		t.Fatal(err)
	}
	return client
}

func TestConfirmationPreservesReviewedInput(t *testing.T) {
	var calls atomic.Int32
	c := fixture(t, func(w http.ResponseWriter, r *http.Request) {
		var args map[string]json.RawMessage
		if json.NewDecoder(r.Body).Decode(&args) != nil || string(args["generation"]) != "1" {
			t.Error("expected the reviewed generation")
		}
		if calls.Add(1) == 1 {
			w.WriteHeader(428)
			io.WriteString(w, `{"status":"needs_confirmation","summary":"Release fleet","confirmToken":"approved"}`)
			return
		}
		if string(args[confirmTokenField]) != `"approved"` {
			t.Error("missing confirmation")
		}
		w.WriteHeader(422)
		io.WriteString(w, `{"status":"executed","ok":false,"summary":"Release fleet","message":"Already released"}`)
	})
	v := new(countedInput)
	result, err := c.Call(context.Background(), "terminate_gpu_allocation", map[string]any{"generation": v})
	if err != nil || result.OK || result.Message != "Already released" || calls.Load() != 2 || v.calls.Load() != 1 {
		t.Fatalf("outcome: %#v, err: %v, requests: %d, serializations: %d", result, err, calls.Load(), v.calls.Load())
	}
}

func TestMalformedResponsesNeverAuthorizeAnotherCall(t *testing.T) {
	for _, body := range []string{`null`, `{}`, `{"status":"needs_confirmation","summary":"Review"}`, `{"status":"executed","summary":"done","message":"test"}`} {
		var calls atomic.Int32
		c := fixture(t, func(w http.ResponseWriter, r *http.Request) {
			calls.Add(1)
			io.WriteString(w, body)
		})
		ctx := context.Background()
		if _, err := c.Confirm(ctx, "op", nil, " "); err == nil || calls.Load() != 0 {
			t.Fatal("empty confirmation should fail locally")
		}
		if _, err := c.Call(ctx, "op", nil); err == nil || calls.Load() != 1 {
			t.Fatalf("accepted or replayed %s", body)
		}
		if _, err := c.Ops(ctx); err == nil {
			t.Fatalf("accepted invalid catalog %s", body)
		}
	}
}

func TestResponseStatusAndDeadline(t *testing.T) {
	custom := &http.Client{}
	client, err := New(Options{HTTPClient: custom, ManagementToken: "fixture"})
	if err != nil || client.opts.HTTPClient.Timeout != 120*time.Second || custom.Timeout != 0 || custom.CheckRedirect != nil {
		t.Fatal("expected a bounded private copy of the custom client")
	}
	c := fixture(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet {
			w.WriteHeader(428)
			io.WriteString(w, `{"ops":[]}`)
			return
		}
		w.WriteHeader(404)
		io.WriteString(w, `{"status":"executed","ok":false,"message":"Fleet not found","code":"not_found"}`)
	})
	var refusal *Error
	if _, err := c.Ops(context.Background()); !errors.As(err, &refusal) || refusal.Status != 428 {
		t.Fatal("lost malformed response status", err)
	}
	if _, err := c.Call(context.Background(), "op", nil); !errors.As(err, &refusal) || refusal.Message != "Fleet not found" {
		t.Fatal("lost the error message", err)
	}
}

func TestTransport(t *testing.T) {
	c := fixture(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet {
			io.WriteString(w, `{"ops":[]}`)
			return
		}
		http.Redirect(w, r, "/another", http.StatusTemporaryRedirect)
	})
	if ops, err := c.Ops(context.Background()); err != nil || ops == nil || len(ops) != 0 {
		t.Fatal("expected an empty catalog")
	}
	var refusal *Error
	if _, err := c.Call(context.Background(), "op", nil); !errors.As(err, &refusal) || refusal.Status != 307 {
		t.Fatal("unexpected redirect handling", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := c.Ops(ctx); !errors.Is(err, context.Canceled) {
		t.Fatal("lost cancellation", err)
	}
	date := time.Now().UTC().Add(time.Minute).Format(http.TimeFormat)
	if retryAfter(date) <= 0 || retryAfter("9") != 9 || retryAfter("-5") != 0 {
		t.Fatal("unexpected retry delay")
	}
}
