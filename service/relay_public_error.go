package service

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/i18n"
	"github.com/QuantumNous/new-api/relaykit/types"
	"github.com/gin-gonic/gin"
	"github.com/tidwall/gjson"
)

type relayFailure struct {
	code    types.ErrorCode
	status  int
	message string
}

// Public messages are also the English keys used by console log translation.
var relayFailures = map[types.ErrorCode]relayFailure{
	"relay_history_incompatible":    {"relay_history_incompatible", 400, "This conversation cannot continue. Start a new conversation or contact support with the request ID."},
	"relay_context_length_exceeded": {"relay_context_length_exceeded", 400, "The input is too long. Shorten the conversation history and try again."},
	"relay_content_rejected":        {"relay_content_rejected", 400, "The request was rejected by the model safety policy."},
	"relay_request_rejected":        {"relay_request_rejected", 400, "The model could not process this request. Check the model and request parameters or contact support."},
	"relay_service_unavailable":     {"relay_service_unavailable", 502, "The model service is currently unavailable. Try again later or contact support."},
	"relay_capacity_unavailable":    {"relay_capacity_unavailable", 503, "The model service is busy. Try again later."},
	"relay_timeout":                 {"relay_timeout", 504, "The model response timed out. Try again later."},
	"relay_service_error":           {"relay_service_error", 502, "The model service encountered an error. Try again later or contact support."},
}

func classifyRelayFailure(apiErr *types.NewAPIError) relayFailure {
	code := string(apiErr.GetErrorCode())
	// Re-render our own codes from fixed messages too. Upstream cannot bypass
	// sanitization by sending a gateway-shaped error with arbitrary text.
	if failure, exists := relayFailures[apiErr.GetErrorCode()]; exists {
		return failure
	}
	message := strings.ToLower(apiErr.Error())
	switch {
	case strings.Contains(message, "reasoning_content") &&
		(strings.Contains(message, "must be passed back") || strings.Contains(message, "required")):
		return relayFailures["relay_history_incompatible"]
	case code == "context_length_exceeded" || code == "max_context_length" ||
		strings.Contains(message, "maximum context length") || strings.Contains(message, "context length exceeded"):
		return relayFailures["relay_context_length_exceeded"]
	case IsViolationFeeCode(apiErr.GetErrorCode()) || HasCSAMViolationMarker(apiErr) ||
		code == "content_policy_violation" || code == "content_filter" || code == "prompt_blocked":
		return relayFailures["relay_content_rejected"]
	case errors.Is(apiErr, context.DeadlineExceeded) || apiErr.StatusCode == 408 || apiErr.StatusCode == 504:
		return relayFailures["relay_timeout"]
	case apiErr.StatusCode == 429 || apiErr.StatusCode == 503 || code == "overloaded_error" || code == "rate_limit_error" || code == "rate_limit_exceeded":
		return relayFailures["relay_capacity_unavailable"]
	case apiErr.StatusCode == 401 || apiErr.StatusCode == 402 || apiErr.StatusCode == 403 || types.IsChannelError(apiErr):
		return relayFailures["relay_service_unavailable"]
	case apiErr.StatusCode == 400 || apiErr.StatusCode == 413 || apiErr.StatusCode == 422 || code == "invalid_request_error":
		return relayFailures["relay_request_rejected"]
	default:
		return relayFailures["relay_service_error"]
	}
}

func isLocalPublicRelayError(apiErr *types.NewAPIError) bool {
	if apiErr.HasPublicMessage() {
		return true
	}
	if apiErr.GetErrorType() != types.ErrorTypeNewAPIError {
		return false
	}
	switch apiErr.GetErrorCode() {
	case types.ErrorCodeInvalidRequest, types.ErrorCodeBadRequestBody,
		types.ErrorCodeReadRequestBodyFailed, types.ErrorCodeConvertRequestFailed,
		types.ErrorCodeAccessDenied, types.ErrorCodeInsufficientUserQuota,
		types.ErrorCodePreConsumeTokenQuotaFailed, types.ErrorCodeModelPriceError,
		types.ErrorCodeRequestRejected, types.ErrorCodeRequestPluginFailed,
		types.ErrorCodeResponseRejected:
		return true
	}
	return false
}

// PublicRelayError builds a separate client-facing value. Never mutate the
// original: channel health, retries and settlement need its original facts.
func PublicRelayError(c *gin.Context, apiErr *types.NewAPIError) *types.NewAPIError {
	if apiErr == nil {
		return nil
	}
	failure := classifyRelayFailure(apiErr)
	message := i18n.T(c, string(failure.code))
	if message == string(failure.code) {
		message = failure.message
	}
	if isLocalPublicRelayError(apiErr) {
		failure.code, failure.status = apiErr.GetErrorCode(), apiErr.StatusCode
		message = apiErr.MaskSensitiveError()
		if c != nil {
			message = apiErr.MaskSensitiveError(common.UpstreamAddresses(c)...)
		}
	}
	if c != nil {
		if requestID := c.GetString(common.RequestIdKey); requestID != "" && !strings.Contains(message, requestID) {
			message = common.MessageWithRequestId(message, requestID)
		}
	}
	return types.WithOpenAIError(types.OpenAIError{Message: message, Type: string(types.ErrorTypeNewAPIError), Code: string(failure.code)}, failure.status, types.ErrOptionWithSkipRetry())
}

// RelayErrorLogMessage returns a stable English source for console translation.
func RelayErrorLogMessage(apiErr *types.NewAPIError) string {
	if isLocalPublicRelayError(apiErr) {
		return apiErr.MaskSensitiveError()
	}
	return classifyRelayFailure(apiErr).message
}

// SanitizeRelayErrorPayload only interprets protocol error envelopes, never
// strings in model output or tool results. Usage is observed before this call.
func SanitizeRelayErrorPayload(c *gin.Context, payload []byte, claude bool) []byte {
	if !gjson.ValidBytes(payload) {
		return payload
	}
	root := gjson.ParseBytes(payload)
	kind := root.Get("type").String()
	errValue := root.Get("error")
	responseError := root.Get("response.error")
	nested := responseError.Exists() && responseError.Type != gjson.Null
	statusDetails := false
	if value := root.Get("response.status_details.error"); !nested && value.Exists() && value.Type != gjson.Null {
		responseError, nested, statusDetails = value, true, true
	}
	if nested {
		errValue = responseError
	}
	if kind != "error" && !nested && kind != "response.failed" && root.Get("response.status").String() != "failed" {
		if errValue.Type == gjson.String && errValue.String() == "" {
			return payload
		}
		if errValue.IsObject() {
			empty := true
			for key, value := range errValue.Map() {
				if (key != "message" && key != "type" && key != "code" && key != "param") || value.String() != "" {
					empty = false
					break
				}
			}
			if empty {
				return payload
			}
		}
	}
	if !errValue.Exists() || errValue.Type == gjson.Null {
		if kind != "error" && kind != "response.failed" && !(kind == "response.done" && root.Get("response.status").String() == "failed") {
			return payload
		}
		errValue = root
		nested = kind != "error"
	}
	status := http.StatusBadGateway
	if numeric := root.Get("status"); numeric.Type == gjson.Number && numeric.Int() >= 400 && numeric.Int() <= 599 {
		status = int(numeric.Int())
	}
	if numeric := errValue.Get("code"); numeric.Type == gjson.Number && numeric.Int() >= 400 && numeric.Int() <= 599 {
		status = int(numeric.Int())
	}
	var upstream types.OpenAIError
	if errValue.IsObject() {
		// Decode only the error, then discard all vendor extras on output.
		_ = common.Unmarshal([]byte(errValue.Raw), &upstream)
	} else {
		upstream.Message = errValue.String()
	}
	if upstream.Message == "" {
		upstream.Message = errValue.Get("message").String()
	}
	if upstream.Code == nil {
		upstream.Code = errValue.Get("type").String()
	}
	apiErr := types.WithOpenAIError(upstream, status)
	recordRelayPayloadDiagnostic(c, apiErr)
	public := PublicRelayError(c, apiErr)
	publicError := any(public.ToOpenAIError())
	if claude {
		publicError = public.ToClaudeError()
	}
	result := map[string]any{"error": publicError}
	if errValue.Get("status").Type == gjson.String && errValue.Get("code").Type == gjson.Number {
		statusName := "INTERNAL"
		switch public.StatusCode {
		case 400:
			statusName = "INVALID_ARGUMENT"
		case 503:
			statusName = "UNAVAILABLE"
		case 504:
			statusName = "DEADLINE_EXCEEDED"
		}
		result["error"] = map[string]any{"code": public.StatusCode, "status": statusName, "message": public.Error()}
	}
	if kind == "error" && !root.Get("error").Exists() {
		result = map[string]any{"type": kind, "code": public.GetErrorCode(), "message": public.Error()}
	}
	if kind != "" {
		switch kind {
		case "error", "response.failed", "response.done", "response.incomplete":
			result["type"] = kind
		default:
			result["type"] = "error"
		}
	}
	if nested {
		response := make(map[string]any)
		// Preserve lifecycle, partial output and usage, but no diagnostic extras.
		for _, key := range []string{"id", "object", "created_at", "status", "model", "output", "usage"} {
			if value := root.Get("response." + key); value.Exists() {
				response[key] = json.RawMessage(value.Raw)
			}
		}
		response["error"] = publicError
		if statusDetails {
			delete(response, "error")
			response["status_details"] = map[string]any{"type": "failed", "error": publicError}
		}
		delete(result, "error")
		result["response"] = response
	}
	for _, key := range []string{"response_id", "item_id", "sequence_number", "stream_id", "event_id"} {
		if value := root.Get(key); value.Exists() {
			result[key] = json.RawMessage(value.Raw)
		}
	}
	if root.Get("status").Exists() {
		result["status"] = public.StatusCode
	}
	encoded, err := common.Marshal(result)
	if err != nil {
		// The result contains only supported values and validated RawMessages.
		return []byte(`{"error":{"type":"new_api_error","code":"relay_service_error","message":"The model service encountered an error."}}`)
	}
	return encoded
}

func recordRelayPayloadDiagnostic(c *gin.Context, apiErr *types.NewAPIError) {
	if c == nil {
		return
	}
	// One bounded diagnostic per request; stream status separately tracks counts.
	if _, exists := c.Get("relay_upstream_error"); !exists {
		c.Set("relay_upstream_error", relayErrorDiagnostic(c, apiErr))
	}
}

func relayErrorDiagnostic(c *gin.Context, apiErr *types.NewAPIError) map[string]any {
	message := apiErr.MaskSensitiveError()
	if c != nil {
		message = apiErr.MaskSensitiveError(common.UpstreamAddresses(c)...)
	}
	if len(message) > 2048 {
		message = strings.ToValidUTF8(message[:2048], "") + "…"
	}
	code := common.MaskSensitiveInfo(string(apiErr.GetErrorCode()))
	if len(code) > 256 {
		code = strings.ToValidUTF8(code[:256], "") + "…"
	}
	return map[string]any{"status": apiErr.StatusCode, "code": code, "message": message}
}
