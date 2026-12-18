package aireserveruntime

import (
	"encoding/json"
	"errors"
	"net/http"
	"strings"

	"github.com/Audacity-Investments/aireserve-sdk-go/aireserveruntime/types"
)

// GpuOperationFailure is the same diagnostic on a resource, member and
// operation. Wait returns it as types.OperationFailedError.Failure.
type GpuOperationFailure types.OperationFailure

// Diagnostics may evolve independently of the operation. A malformed optional
// field must not turn a terminal failure into an undecodable operation.
func diagnosticField[T any](raw json.RawMessage) (value T) {
	if raw != nil && json.Unmarshal(raw, &value) != nil {
		var zero T
		return zero
	}
	return value
}

func (f *GpuOperationFailure) UnmarshalJSON(data []byte) error {
	fields := diagnosticField[map[string]json.RawMessage](data)
	*f = GpuOperationFailure{
		Code:              diagnosticField[string](fields["code"]),
		Actor:             diagnosticField[string](fields["actor"]),
		Message:           diagnosticField[string](fields["message"]),
		Next:              diagnosticField[string](fields["next"]),
		Phase:             diagnosticField[string](fields["phase"]),
		Reason:            diagnosticField[string](fields["reason"]),
		Retryable:         diagnosticField[*bool](fields["retryable"]),
		RetryAfterSeconds: diagnosticField[*int](fields["retryAfterSeconds"]),
		Reference:         diagnosticField[string](fields["reference"]),
		BillingImpact:     diagnosticField[string](fields["billingImpact"]),
	}
	if f.RetryAfterSeconds != nil && *f.RetryAfterSeconds < 0 {
		f.RetryAfterSeconds = nil
	}
	for _, raw := range diagnosticField[[]json.RawMessage](fields["memberIds"]) {
		if id := diagnosticField[string](raw); strings.TrimSpace(id) != "" {
			f.MemberIDs = append(f.MemberIDs, id)
		}
	}
	for _, raw := range diagnosticField[[]json.RawMessage](fields["alternatives"]) {
		if selection := diagnosticField[GpuSelection](raw); validateGpuSelection(&selection) == nil {
			f.Alternatives = append(f.Alternatives, selection)
		}
	}
	return nil
}

// Code and message come from the envelope. Require at least one usable
// diagnostic beyond those, not just legacy metadata such as volumeId.
func (f *GpuOperationFailure) hasDetails() bool {
	return f != nil && (f.Actor != "" || f.Next != "" || f.Phase != "" || f.Reason != "" ||
		f.Retryable != nil || f.RetryAfterSeconds != nil || f.Reference != "" || f.BillingImpact != "" ||
		len(f.MemberIDs) != 0 || len(f.Alternatives) != 0)
}

// Immediate refusals put the same information under error.details, with code
// and message on the envelope. Preserve the existing typed exception chain.
func parseGpuError(body []byte, status int, headers http.Header) error {
	err := parseErrorBody(body, status, headers)
	var api *types.APIError
	if !errors.As(err, &api) {
		return err
	}
	if _, ok := api.Details.(map[string]any); !ok {
		return err
	}
	var envelope struct {
		Error struct {
			Details *GpuOperationFailure `json:"details"`
		} `json:"error"`
	}
	if json.Unmarshal(body, &envelope) == nil && envelope.Error.Details.hasDetails() {
		api.Failure = (*types.OperationFailure)(envelope.Error.Details)
		api.Failure.Code, api.Failure.Message = api.ErrorCode, api.Message
	}
	return err
}
