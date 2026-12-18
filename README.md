# aireserve-sdk-go

Go client for the [AI Reserve](https://portal.aireserve.com) API with an
**Amazon Bedrock Converse–shaped surface** — swap `bedrockruntime` for `aireserveruntime`, change
the constructor, and keep the rest of your code.

- Module: `github.com/Audacity-Investments/aireserve-sdk-go`
- Go 1.22+, **stdlib only** (`net/http`, `encoding/json`, `bufio`)
- Version: `0.5.1`

---

## Installation

```sh
go get github.com/Audacity-Investments/aireserve-sdk-go
```

---

## Configuration

| Priority | Source |
|----------|--------|
| 1 | Explicit `Options` field |
| 2 | `AIRESERVE_API_KEY` / `AIRESERVE_BASE_URL` environment variables |
| 3 | Legacy `AUDACITY_API_KEY` / `AUDACITY_BASE_URL` environment variables |
| 4 | Defaults: `baseURL=https://api.aireserve.com`, `timeout=120s`, `maxRetries=2` |

A missing API key causes `Converse`/`ConverseStream` to return `*types.MissingAPIKeyError`
immediately, before any network call.

| Variable | Purpose |
|----------|---------|
| `AIRESERVE_API_KEY` | API key (`aireserve_api_…`) |
| `AIRESERVE_BASE_URL` | Override the default endpoint |

The legacy `AUDACITY_*` names still work as fallbacks; when both are set, the
`AIRESERVE_*` names win.

## GPU availability

`Gpu.Offers.List` is the single-instance catalog. To check an exact deployment
and purchase model, use `Gpu.Offers.Search` with a Compute-enabled API key:

```go
client := aireserveruntime.New(aireserveruntime.Options{})
selection := &aireserveruntime.GpuSelection{
    Environment: "vm", Deployment: "single", PurchasingModel: "on_demand",
    Nodes: 1, GpusPerNode: 1, AcceleratorFamily: "H100", MinMemoryGb: 80,
    MinVCPUs: 8, MinRAMGiB: 64, MinBootDiskGiB: 100,
    PublicIP: "static", MaxHourlyPrice: "5.00",
}
result, err := client.Gpu.Offers.Search(ctx, selection)
if err != nil { return err }
for _, match := range result.Matches {
    fmt.Println(result.Coverage, match.Status, match.Reason, match.Next)
}
```

`Search` is read-only. A `nil` `match.Price` or `match.AvailableNodes` means
unknown. Partial coverage does not mean sold out. `Facets.MemoryGb` gives GPU
memory sizes; `Facets.PublicIPs` and `Facets.MaintainTarget` are optional.
The CPU, RAM, boot disk, local NVMe and `PublicIP` requirements apply per VM.
Use positive sizes (zero omits the requirement) and `"static"` or `"dynamic"`.
Choose the purchase model explicitly. Alternatives are never applied automatically.

## GPU machines, fleets and machine clusters

`client.Gpu.MachineImages.List(ctx)` returns versioned OS profiles. Choose a
profile's `ID` for `selection.OSProfile`, then quote the selection above:

```go
quote, err := client.Gpu.Machines.Quote(ctx, selection)
if err != nil { return err }
fmt.Println(quote.Hardware, quote.Network, quote.ImageProfile, quote.Capabilities)
fmt.Println(quote.Price.TotalRunningUsdPerHour, quote.Price.MinimumBillingSeconds,
    quote.Price.AfterTerminateUsdPerHour, quote.ExpiresAt)
```

Review the full price, including storage, before launching. A quote is free
and holds no capacity. **Launch starts a paid order.** Use the reviewed quote
ID, a registered SSH key ID and a unique, persisted idempotency key for this
intent. Set `MinimumBillingAcknowledged` only after accepting a quoted minimum.

```go
op, err := client.Gpu.Machines.Launch(ctx, &aireserveruntime.LaunchAllocationInput{
    QuoteID: quote.QuoteID, Name: "trainer", SSHKeyIDs: []string{registeredKeyID},
    IdempotencyKey: launchKey, MinimumBillingAcknowledged: acceptedMinimum,
})
if err != nil { return err }
// Save op.ID and op.ResourceID before waiting.
machine, err := op.WaitAllocation(ctx, nil)
if err != nil { return err }
fmt.Println(machine.Status, machine.Progress, machine.Health, machine.Billing)
access, err := client.Gpu.Machines.Connections(ctx, machine.ID)
if err != nil { return err }
if access.Available && access.Primary != nil && access.Primary.SSH != nil {
    fmt.Println(access.Primary.SSH.Command)
}
```

| Collection | `Deployment` | Selection |
|---|---|---|
| `Gpu.Machines` | `single` | One node |
| `Gpu.Fleets` | `fleet` | Two or more independent workers, optional `MinReadyNodes` |
| `Gpu.MachineClusters` | `cluster` | Two or more connected nodes, set `Interconnect` such as `"private_network"` |

For spot, choose `Environment: "vm"` and `PurchasingModel: "spot"` on a single
machine or fleet. Set a positive decimal `MaxHourlyPrice` for the **whole order**,
not per GPU. After reviewing interruption risk, pass `InterruptionAcknowledged: true`
at launch. Only spot VM fleets can set `MaintainTarget` to true for automatic
replacement. The SDK never switches markets, raises a cap or adds an acknowledgement.

Check `quote.Capabilities` before supplying a write-only `StartupScript` or
`Labels`. Labels may contain up to eight non-sensitive pairs. Each key and value
must start with a lowercase letter, use only lowercase letters, digits, `-` or
`_`, and fit in 40 characters. Avoid the prefixes `air-`, `air_`, `aireserve`,
`sk-`, `sk_` and the names `constructor` and `prototype`. Never send a private key.

All three collections support `List(ctx)` (all pages), `Get(ctx, id)`,
`Connections(ctx, id)` and `Inventory(ctx, id, format)` (`json`, `hosts`,
`ssh-config` or `ansible`). Refresh access after a restart or replacement.
If access is unavailable, check `Reason` and `Next`. Read lifecycle events with
`page, err := client.Gpu.Machines.Events(ctx, id, cursor)` starting with `""`.
After each successful read:

1. Using the cursor you sent, set `caughtUp := page.NextCursor == nil || *page.NextCursor == cursor`.
   Only an empty page can echo that cursor.
2. Process `page.Data`, then set `cursor = page.ResumeCursor(cursor)` and save it.
   Even a final page with `NextCursor == nil` can contain new events.
3. If `caughtUp`, stop or pause before polling again. Always resume from the saved cursor.

Use `Machines.Action` or `Fleets.NodeAction` / `MachineClusters.NodeAction`
with a `GpuNodeActionInput` from the member's `NextActions` and `Generation`.
For a fleet without persistent storage, `Fleets.QuoteResize(ctx, id, selection)`
prices the **new total**; use its `QuoteID` and the fleet's current generation
in `Fleets.Resize(ctx, id, &aireserveruntime.ResizeFleetInput{...})`.
Rebuilding, replacing or removing workers requires `DataLossAcknowledged`.
For containers, continue using `Gpu.Instances` and `Gpu.Clusters`.

**Release the allocation when finished.** Powering off is not termination.
Check the final status and billing impact; retained volumes can still incur charges.

```go
release, err := client.Gpu.Machines.Terminate(ctx, machine.ID, &releaseKey)
if err != nil { return err }
final, err := release.WaitAllocation(ctx, nil)
if err != nil { return err }
fmt.Println(final.Status, final.TerminatedAt, final.Billing.BillingImpact)
```

### GPU retries and failures

GETs use the client's retry policy. The SDK never follows a redirect or
initiates a retry for a GPU mutation. Go's HTTP transport can still resend
a keyed request on a reused connection if it closes before a response.
The resend carries the same `Idempotency-Key`.
Save `op.IdempotencyKey`. For a redirect, lost response or incomplete receipt,
use `errors.As` to get the sent key from `*aireserveruntime.GpuMutationError`.
Check the configured base URL before replaying. Retry only the identical request
with that key, even after quote expiry. `WaitAllocation` uses one deadline for
polls, retries and readback (one hour by default; `WaitOptions` uses milliseconds).

`Gpu.Operations.Get` returns an operation record with `Failure` when available.
The same details are on `*types.OperationFailedError` from a wait and on
`*types.APIError` for an immediate GPU refusal. Check `Failure.Phase`, `Reason`,
`MemberIDs`, `Next`, `BillingImpact`, `Reference`, `Retryable`, `RetryAfterSeconds`
and `Alternatives`. Older operations can omit retry advice.

A timeout ends the wait, not the operation. With the original handle, call
`op.WaitAllocation(freshCtx, opts)` again to get the allocation and final
billing state. With only the operation ID, use
`client.Gpu.Operations.Wait(freshCtx, operationID, opts)` and then fetch
the resource separately, for example `client.Gpu.Machines.Get(freshCtx, record.ResourceID)`.

---

## Quickstart — Converse (non-streaming)

This mirrors the aws-sdk-go-v2 Bedrock `Converse` example.

```go
package main

import (
    "context"
    "fmt"
    "log"

    "github.com/Audacity-Investments/aireserve-sdk-go"
    "github.com/Audacity-Investments/aireserve-sdk-go/aireserveruntime"
    "github.com/Audacity-Investments/aireserve-sdk-go/aireserveruntime/types"
)

func main() {
    // Reads AIRESERVE_API_KEY (or legacy AUDACITY_API_KEY) from the environment.
    client := aireserveruntime.New(aireserveruntime.Options{})

    resp, err := client.Converse(context.Background(), &aireserveruntime.ConverseInput{
        ModelId: aireserve.String("gpt-5.4-mini"),
        Messages: []types.Message{{
            Role:    types.ConversationRoleUser,
            Content: []types.ContentBlock{
                &types.ContentBlockMemberText{Value: "Hello, world!"},
            },
        }},
        InferenceConfig: &types.InferenceConfiguration{
            MaxTokens:   aireserve.Int32(500),
            Temperature: aireserve.Float32(0.2),
        },
    })
    if err != nil {
        log.Fatal(err)
    }

    out := resp.Output.(*types.ConverseOutputMemberMessage)
    text := out.Value.Content[0].(*types.ContentBlockMemberText).Value
    fmt.Println(text)

    fmt.Printf("stop=%s  input=%d  output=%d  latency=%dms\n",
        resp.StopReason,
        resp.Usage.InputTokens,
        resp.Usage.OutputTokens,
        resp.Metrics.LatencyMs,
    )
}
```

---

## Streaming example

```go
streamResp, err := client.ConverseStream(ctx, &aireserveruntime.ConverseStreamInput{
    ModelId: aireserve.String("gpt-5.4-mini"),
    Messages: []types.Message{{
        Role:    types.ConversationRoleUser,
        Content: []types.ContentBlock{&types.ContentBlockMemberText{Value: "Tell me a story"}},
    }},
})
if err != nil {
    log.Fatal(err)
}

stream := streamResp.GetStream()
defer stream.Close()

for event := range stream.Events() {
    switch e := event.(type) {
    case *types.ConverseStreamOutputMemberContentBlockDelta:
        if td, ok := e.Value.Delta.(*types.ContentBlockDeltaMemberText); ok {
            fmt.Print(td.Value)
        }
    case *types.ConverseStreamOutputMemberMessageStop:
        fmt.Printf("\n[stop: %s]\n", e.Value.StopReason)
    case *types.ConverseStreamOutputMemberMetadata:
        fmt.Printf("[tokens in=%d out=%d latency=%dms]\n",
            e.Value.Usage.InputTokens,
            e.Value.Usage.OutputTokens,
            e.Value.Metrics.LatencyMs,
        )
    }
}
if err := stream.Err(); err != nil {
    log.Fatal(err)
}
```

---

## OpenAI & Anthropic native formats (pass-through)

Besides the Bedrock-shaped `Converse` surface, the client exposes the gateway's
**OpenAI Chat Completions** and **Anthropic Messages** wire formats directly —
same auth, retries, and typed errors, but **no shape translation**: request
bodies are sent verbatim and responses returned untranslated. Both formats work
with every gateway model (the gateway bridges the format).

| Surface | Endpoint |
|---------|----------|
| `client.Chat.Completions.Create` / `CreateStream` | `POST /v1/chat/completions` |
| `client.Messages.Create` / `CreateStream` | `POST /v1/messages` |
| `client.Messages.CountTokens` | `POST /v1/messages/count_tokens` |

Params structs model the common fields; anything else goes in `Extra`, which is
shallow-merged into the request body last — any field the gateway supports
works, with no SDK release needed.

### OpenAI format

```go
resp, err := client.Chat.Completions.Create(ctx, &aireserveruntime.ChatCompletionCreateParams{
    Model:       "gpt-5.4-mini",
    Messages:    []map[string]interface{}{{"role": "user", "content": "Hello!"}},
    MaxTokens:   aireserve.Int32(500),
    Temperature: aireserve.Float64(0.2),
    Extra:       map[string]interface{}{"seed": 7}, // any other OpenAI field
})
if err != nil {
    log.Fatal(err)
}
fmt.Println(resp.Choices[0].Message["content"]) // raw OpenAI shape
fmt.Println(resp.Raw["usage"])                  // full untranslated body
```

Streaming yields raw chat-completion chunks; the stream ends at the gateway's
`data: [DONE]` sentinel (EOF without it surfaces as `*types.ModelStreamErrorException`
via `stream.Err()`):

```go
stream, err := client.Chat.Completions.CreateStream(ctx, &aireserveruntime.ChatCompletionCreateParams{
    Model:    "gpt-5.4-mini",
    Messages: []map[string]interface{}{{"role": "user", "content": "Tell me a story"}},
})
if err != nil {
    log.Fatal(err)
}
defer stream.Close()

for chunk := range stream.Events() { // chunk is map[string]interface{}, untranslated
    if choices, ok := chunk["choices"].([]interface{}); ok && len(choices) > 0 {
        delta := choices[0].(map[string]interface{})["delta"].(map[string]interface{})
        if content, ok := delta["content"].(string); ok {
            fmt.Print(content)
        }
    }
}
if err := stream.Err(); err != nil {
    log.Fatal(err)
}
```

### Anthropic format

The wire format used by the anthropic SDKs and Claude Code — and not limited
to Claude models. Requests carry the `anthropic-version: 2023-06-01` header
automatically:

```go
resp, err := client.Messages.Create(ctx, &aireserveruntime.MessageCreateParams{
    Model:     "claude-sonnet-4-6",
    MaxTokens: 500,
    Messages:  []map[string]interface{}{{"role": "user", "content": "Hello!"}},
    System:    "Be brief.",
})
if err != nil {
    log.Fatal(err)
}
fmt.Println(resp.Content[0]["text"]) // raw Anthropic shape
fmt.Println(resp.StopReason)         // "end_turn"
```

Streaming yields raw Anthropic events (`message_start` … `message_stop`);
there is no `[DONE]` — a healthy stream ends with `message_stop` followed by
EOF, and EOF before `message_stop` (or an `error` event) surfaces via
`stream.Err()`:

```go
stream, err := client.Messages.CreateStream(ctx, &aireserveruntime.MessageCreateParams{
    Model:     "claude-sonnet-4-6",
    MaxTokens: 500,
    Messages:  []map[string]interface{}{{"role": "user", "content": "Tell me a story"}},
})
if err != nil {
    log.Fatal(err)
}
defer stream.Close()

for event := range stream.Events() { // event is map[string]interface{}, untranslated
    if event["type"] == "content_block_delta" {
        delta := event["delta"].(map[string]interface{})
        if text, ok := delta["text"].(string); ok {
            fmt.Print(text)
        }
    }
}
if err := stream.Err(); err != nil {
    log.Fatal(err)
}
```

Token counting is free — no inference happens:

```go
count, err := client.Messages.CountTokens(ctx, &aireserveruntime.CountTokensParams{
    Model:    "claude-sonnet-4-6",
    Messages: []map[string]interface{}{{"role": "user", "content": "How many tokens is this?"}},
})
if err != nil {
    log.Fatal(err)
}
fmt.Println(count.InputTokens)
```

Errors on all three routes map to the same typed exceptions as `Converse`
(429 → `*types.ThrottlingException` and retried, 401 →
`*types.AccessDeniedException`, spend cap → `*types.ServiceQuotaExceededException`),
including the gateway's Anthropic-shaped error envelopes.

---

## Migrating from `bedrockruntime`

```diff
 import (
-    "github.com/aws/aws-sdk-go-v2/service/bedrockruntime"
-    "github.com/aws/aws-sdk-go-v2/service/bedrockruntime/types"
+    "github.com/Audacity-Investments/aireserve-sdk-go/aireserveruntime"
+    "github.com/Audacity-Investments/aireserve-sdk-go/aireserveruntime/types"
 )

-client := bedrockruntime.NewFromConfig(cfg)
+client := aireserveruntime.New(aireserveruntime.Options{})  // reads AIRESERVE_API_KEY

 resp, err := client.Converse(ctx, &aireserveruntime.ConverseInput{
-    ModelId: aws.String("anthropic.claude-3-5-sonnet-20241022-v2:0"),
+    ModelId: aireserve.String("gpt-5.4-mini"),
     Messages: []types.Message{{ … }},
 })
```

The input/output shapes, union-type members, and `errors.As` patterns are identical to
`aws-sdk-go-v2`.

---

## Error handling

All server-derived errors embed `types.APIError` and are reachable via `errors.As`:

```go
import (
    "errors"
    "github.com/Audacity-Investments/aireserve-sdk-go/aireserveruntime/types"
)

_, err := client.Converse(ctx, input)
switch {
case err == nil:
    // success
case errors.Is(err, &types.MissingAPIKeyError{}):
    log.Fatal("set AIRESERVE_API_KEY")
default:
    var throttle *types.ThrottlingException
    var quota *types.ServiceQuotaExceededException
    var accessDenied *types.AccessDeniedException

    switch {
    case errors.As(err, &throttle):
        fmt.Printf("rate limited (retry-after=%v)\n", throttle.RetryAfterSeconds)
    case errors.As(err, &quota):
        fmt.Println("budget exhausted — will not retry")
    case errors.As(err, &accessDenied):
        fmt.Println("check your API key")
    default:
        log.Fatal(err)
    }
}
```

### Exception taxonomy

| Type | Retryable | Typical cause |
|------|-----------|---------------|
| `ValidationException` | no | Bad request |
| `AccessDeniedException` | no | Auth / authz failure |
| `ResourceNotFoundException` | no | Model not found |
| `ServiceQuotaExceededException` | no | Budget / quota exhausted |
| `ThrottlingException` | **yes** | Rate limited |
| `ModelTimeoutException` | **yes** | Model timeout |
| `ModelErrorException` | no | Model-level error |
| `ModelStreamErrorException` | no | Stream interrupted |
| `ServiceUnavailableException` | **yes** | 502/503/504 |
| `InternalServerException` | **yes** | 500 |
| `MissingAPIKeyError` | — | No key configured |
| `SdkError` | (network: yes) | Network / decode failure |

The SDK retries transient failures automatically (up to `Options.MaxRetries` additional
attempts, default 2) using jittered exponential backoff.  `BUDGET_EXCEEDED` (429) and
all 4xx non-408/429 errors are never retried.

---

## Tool use

```go
resp, err := client.Converse(ctx, &aireserveruntime.ConverseInput{
    ModelId: aireserve.String("gpt-5.4-mini"),
    Messages: []types.Message{{
        Role:    types.ConversationRoleUser,
        Content: []types.ContentBlock{&types.ContentBlockMemberText{Value: "Weather in London?"}},
    }},
    ToolConfig: &types.ToolConfiguration{
        Tools: []types.Tool{{
            ToolSpec: &types.ToolSpecification{
                Name:        "get_weather",
                Description: aireserve.String("Returns current weather"),
                InputSchema: &types.ToolInputSchema{
                    Json: map[string]interface{}{
                        "type": "object",
                        "properties": map[string]interface{}{
                            "city": map[string]interface{}{"type": "string"},
                        },
                        "required": []string{"city"},
                    },
                },
            },
        }},
        ToolChoice: &types.ToolChoiceMemberAuto{},
    },
})
// resp.StopReason == "tool_use"
// resp.Output.(*types.ConverseOutputMemberMessage).Value.Content[0].(*types.ContentBlockMemberToolUse)
```

---

## Images (vision models)

Bedrock-style image content blocks are supported in user messages. Pass raw
bytes (base64-encoded for you) or a URL (AI Reserve extension):

```go
imageBytes, err := os.ReadFile("chart.png")
if err != nil {
    log.Fatal(err)
}

resp, err := client.Converse(ctx, &aireserveruntime.ConverseInput{
    ModelId: aireserve.String("gpt-5.5"),
    Messages: []types.Message{{
        Role: types.ConversationRoleUser,
        Content: []types.ContentBlock{
            &types.ContentBlockMemberText{Value: "What does this chart show?"},
            &types.ContentBlockMemberImage{Value: types.ImageBlock{
                Format: types.ImageFormatPng,
                Source: &types.ImageSourceMemberBytes{Value: imageBytes},
            }},
        },
    }},
})

// Or reference a hosted image directly (not available in Bedrock):
// Source: &types.ImageSourceMemberUrl{Value: "https://example.com/photo.jpg"}
```

`Format` is one of `ImageFormatPng`, `ImageFormatJpeg`, `ImageFormatGif`,
`ImageFormatWebp`. Use a vision-capable model.

---

## Video input

Bedrock-style video content blocks are supported in user messages. Pass raw
bytes; they are base64-encoded for you:

```go
videoBytes, err := os.ReadFile("demo.mp4")
if err != nil {
    log.Fatal(err)
}

resp, err := client.Converse(ctx, &aireserveruntime.ConverseInput{
    ModelId: aireserve.String("gemini-2.5-flash"),
    Messages: []types.Message{{
        Role: types.ConversationRoleUser,
        Content: []types.ContentBlock{
            &types.ContentBlockMemberText{Value: "What happens in this video?"},
            &types.ContentBlockMemberVideo{Value: types.VideoBlock{
                Format: types.VideoFormatMp4,
                Source: &types.VideoSourceMemberBytes{Value: videoBytes},
            }},
        },
    }},
})
```

`Format` is one of `VideoFormatMp4`, `VideoFormatMov`, `VideoFormatMkv`,
`VideoFormatWebm`, `VideoFormatFlv`, `VideoFormatMpeg`, `VideoFormatMpg`,
`VideoFormatWmv`, `VideoFormatThreeGp`.

Video is **Gemini-only** at the gateway: `gemini-2.5-flash`, `gemini-2.5-pro`,
and `gemini-3-flash-preview` accept video input — every other model rejects it
with an HTTP 400. Inline video rides the request body, so keep raw video
≤ ~20 MB (base64 inflates it by ~33% against the gateway's body cap).

### Media resolution (cheaper video tokens)

Set `MediaResolution` on the request to control how video/image input is
tokenized — `types.MediaResolutionLow` cuts video token cost roughly **4x**
(Gemini models; other models ignore the field). Accepted values:
`MediaResolutionLow`, `MediaResolutionMedium`, `MediaResolutionHigh`,
`MediaResolutionUltraHigh`. When unset, the field is omitted and the model's
default applies.

```go
resp, err := client.Converse(ctx, &aireserveruntime.ConverseInput{
    ModelId:         aireserve.String("gemini-2.5-flash"),
    MediaResolution: types.MediaResolutionLow, // ~4x cheaper video tokens
    Messages: []types.Message{{
        Role: types.ConversationRoleUser,
        Content: []types.ContentBlock{
            &types.ContentBlockMemberText{Value: "What happens in this video?"},
            &types.ContentBlockMemberVideo{Value: types.VideoBlock{
                Format: types.VideoFormatMp4,
                Source: &types.VideoSourceMemberBytes{Value: videoBytes},
            }},
        },
    }},
})
```

The same field exists on `ConverseStreamInput`.

### Large videos: upload first, then reference by URI

For videos over ~20 MB (up to **1 GB**), upload once with `UploadFile` and
reference the returned `audacity://files/…` URI — the analogue of Bedrock
Converse's `s3Location` video source:

```go
videoBytes, err := os.ReadFile("large-demo.mp4")
if err != nil {
    log.Fatal(err)
}

upload, err := client.UploadFile(ctx, &aireserveruntime.UploadFileInput{
    Data:        videoBytes,
    ContentType: "video/mp4",
})
if err != nil {
    log.Fatal(err)
}

resp, err := client.Converse(ctx, &aireserveruntime.ConverseInput{
    ModelId: aireserve.String("gemini-2.5-flash"),
    Messages: []types.Message{{
        Role: types.ConversationRoleUser,
        Content: []types.ContentBlock{
            &types.ContentBlockMemberText{Value: "Summarise this video."},
            &types.ContentBlockMemberVideo{Value: types.VideoBlock{
                Format: types.VideoFormatMp4,
                Source: &types.VideoSourceMemberURI{Value: upload.Uri},
            }},
        },
    }},
})
```

`UploadFile` performs the two-step §6 flow for you: a `POST /v1/files` for a
presigned upload ticket (same auth, error mapping, and retry policy as
`Converse`), then a **resumable upload** of the bytes (GCS resumable-session
protocol): the file is sent in 8 MiB chunks, and on a network failure or
transient server error (5xx/429) the SDK queries the session for the last
confirmed byte and **automatically resumes from there** — up to 5 recovery
attempts, with the budget resetting every time a chunk is confirmed. Other
4xx errors fail immediately. Notes:

- `ContentType` must be one of the video MIME types (`video/mp4`,
  `video/mov`, `video/webm`, …); `Data` is capped at **1 GB**.
- Uploaded files are transient inference inputs: they auto-delete after
  **~24 hours**, so upload shortly before use and re-upload for later
  sessions.
- The presigned upload URL itself expires after **~15 minutes**
  (`UploadFileOutput.ExpiresAt`); `UploadFile` uses it immediately, so this
  only matters if you inspect the ticket yourself.
- Files are namespaced per API key's client — a URI from one client is a
  400 `file not found` for another.

---

## Image generation

Generate images from a text prompt with `GenerateImage`. With
`ResponseFormat` `"b64_json"` the image bytes come back inline:

```go
out, err := client.GenerateImage(ctx, &aireserveruntime.GenerateImageInput{
    Model:          aireserve.String("gpt-image-1"),
    Prompt:         aireserve.String("A watercolor painting of a fox in a snowy forest"),
    Size:           aireserve.String("1024x1024"),
    ResponseFormat: aireserve.String("b64_json"),
})
if err != nil {
    log.Fatal(err)
}

img, err := base64.StdEncoding.DecodeString(out.Data[0].B64Json)
if err != nil {
    log.Fatal(err)
}
os.WriteFile("fox.png", img, 0o644)
```

With `ResponseFormat` `"url"` (the default) the gateway stores the image and
returns a signed download URL that expires after ~24 hours:

```go
out, err := client.GenerateImage(ctx, &aireserveruntime.GenerateImageInput{
    Model:  aireserve.String("gemini-2.5-flash-image"),
    Prompt: aireserve.String("A watercolor painting of a fox in a snowy forest"),
})
if err != nil {
    log.Fatal(err)
}
fmt.Println(out.Data[0].Url) // signed download URL, valid ~24 h
```

Optional fields: `N` (1–10 images), `Size` (`"WxH"`, model-dependent),
`Quality` (e.g. `"standard"`, `"hd"`), and `User`. The output carries
`Created`, `Data` (each entry has `Url` or `B64Json`, plus `RevisedPrompt`
when the provider rewrites your prompt) and optional `Usage` token counts.
Errors map to the same typed errors as `Converse` (401 →
`*types.AccessDeniedException`, 429 → `*types.ThrottlingException`, spend cap
→ `*types.ServiceQuotaExceededException`), usable with `errors.As`.

### Image models

| Model | Pricing |
|------|---------|
| `gemini-2.5-flash-image` | token-based (≈ $0.039 / image) |
| `gemini-3.1-flash-image` | token-based + $0.067 / image at 1K resolution |
| `gemini-nano-banana-2.1` | token-based (≈ $0.034 / image at 1K, $0.050 at 2K, $0.113 at 4K) |
| `gemini-3.1-flash-lite-image` | token-based (≈ $0.034 / image, 1K output only) |
| `gemini-3-pro-image` | token-based (≈ $0.134 / image at 1K or 2K, $0.24 at 4K) |
| `gpt-image-1` | token-based ($5.00 / 1M text input, $40.00 / 1M image output tokens) |

Per-image models bill a flat rate per generated image; token-based models
report token counts in `GenerateImageOutput.Usage`. Each request's cost is
recorded against your key like any other API call.

**Reliability note.** Upstream image backends occasionally stall with a 503
for a few minutes. There is deliberately **no automatic fallback** to a
different image model (silently swapping models would change output style and
quality) — the SDK already retries 503s with backoff up to
`Options.MaxRetries`, and callers should retry beyond that rather than switch
models.

---

## Prompt caching

Place a Bedrock-style cache-point block after the stable prefix you want the
provider to cache (system prompt, large documents). Everything up to the cache
point is cached provider-side on Claude models; OpenAI/Gemini models cache
automatically and ignore the marker. At most 4 cache points per request.

```go
resp, err := client.Converse(ctx, &aireserveruntime.ConverseInput{
    ModelId: aireserve.String("claude-sonnet-4-5"),
    System: []types.SystemContentBlock{
        {Text: longSystemPrompt},
        {CachePoint: &types.CachePointBlock{Type: types.CachePointTypeDefault}},
    },
    Messages: []types.Message{{
        Role: types.ConversationRoleUser,
        Content: []types.ContentBlock{
            &types.ContentBlockMemberText{Value: bigReferenceDocument},
            &types.ContentBlockMemberCachePoint{
                Value: types.CachePointBlock{Type: types.CachePointTypeDefault},
            },
            &types.ContentBlockMemberText{Value: "Summarise the key risks."},
        },
    }},
})

// Cache activity is reported in usage (Bedrock names):
fmt.Println(resp.Usage.CacheReadInputTokens)  // tokens served from cache
fmt.Println(resp.Usage.CacheWriteInputTokens) // tokens written to cache
```

A cache point with nothing before it in the same message is silently ignored.

---

## Options reference

```go
client := aireserveruntime.New(aireserveruntime.Options{
    APIKey:     "aireserve_api_…",         // falls back to AIRESERVE_API_KEY, then legacy AUDACITY_API_KEY
    BaseURL:    "https://…",              // falls back to AIRESERVE_BASE_URL (legacy AUDACITY_BASE_URL), then default
    HTTPClient: &http.Client{…},          // custom transport / TLS config
    MaxRetries: 3,                        // additional attempts (0 = default 2 → 3 total;
                                          // aireserveruntime.NoRetries disables retries)
    Timeout:    60 * time.Second,         // per-attempt timeout (0 = default 120s;
                                          // aireserveruntime.NoTimeout disables it)
})
```

The timeout bounds each attempt's connection + headers, and — for `Converse` only —
the full response body. **Streams are never cut off by it**: for `ConverseStream` the
timeout applies only until response headers arrive, so long generations can run
indefinitely. To abort a stream, cancel the request `context` or call `stream.Close()`
— either unblocks the reader goroutine and releases the connection.

If you provide a custom `HTTPClient`, leave its `Timeout` unset — an `http.Client`
timeout bounds the entire response body and will kill long streams mid-generation.

---

## License

Copyright AI Reserve. All rights reserved.

## GPU infrastructure (`client.Gpu`, 0.8.0+)

Provider-hidden GPU instances, multi-node clusters, persistent volumes, SSH
keys, registries, templates, operations and usage over `/v1/gpu` (SPEC §10 in
the `aireserve-sdk` repository). You name an accelerator and a USD/hour
ceiling; AI Reserve picks the placement and never names the provider.

```go
client := aireserveruntime.New(aireserveruntime.Options{})
quote, err := client.Gpu.Instances.Quote(ctx, &aireserveruntime.InstanceRequest{Accelerator: "H100_80GB", Region: "united_states"})
op, err := client.Gpu.Instances.Launch(ctx, &aireserveruntime.InstanceRequest{QuoteID: quote.QuoteID, SSHPublicKey: key})
instance, err := op.Wait(ctx, nil)
conn, err := client.Gpu.Instances.Connections(ctx, instance.ID)
_, err = client.Gpu.Instances.Terminate(ctx, instance.ID, nil)
```

Refusals are typed: `*types.NoCapacityError` (`Reason`, `CheapestEligibleUsdPerHour`,
`Alternatives`), `*types.QuoteExpiredError`, `*types.PriceChangedError`; a
failed operation's `*types.OperationFailedError` carries the gateway's
structured `Failure`. The tests replay the shared fixture corpus at
`fixtures/gpu/exchanges.json`.
