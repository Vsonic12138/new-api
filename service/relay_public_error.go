package service

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"regexp"
	"strings"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/i18n"
	"github.com/QuantumNous/new-api/relaykit/types"
	"github.com/gin-gonic/gin"
	"github.com/tidwall/gjson"
)

// publicRelayErrorTextLimit bounds the upstream text published for parameter
// and length errors, so a vendor cannot turn its error body into an unbounded
// response.
const publicRelayErrorTextLimit = 1024

// safeUpstreamCode is the shape a vendor identifier must have before it is
// forwarded as the public error code.
var safeUpstreamCode = regexp.MustCompile(`^[a-zA-Z0-9_.-]{1,64}$`)

const (
	relayHistoryIncompatible   types.ErrorCode = "relay_history_incompatible"
	relayContextLengthExceeded types.ErrorCode = "relay_context_length_exceeded"
	relayContentRejected       types.ErrorCode = "relay_content_rejected"
	relayRequestRejected       types.ErrorCode = "relay_request_rejected"
	relayServiceUnavailable    types.ErrorCode = "relay_service_unavailable"
	relayCapacityUnavailable   types.ErrorCode = "relay_capacity_unavailable"
	relayTimeout               types.ErrorCode = "relay_timeout"
	relayServiceError          types.ErrorCode = "relay_service_error"
)

// relayFailure is the gateway's interpretation of an upstream failure.
//
// code stays the gateway category so logs and stream status keep one stable
// value. openAIType/openAICode and claudeType are what the client protocol
// expects instead, because peers recognize standard codes: Codex looks for
// context_length_exceeded, Claude Code for overloaded_error and the Anthropic
// error types.
type relayFailure struct {
	code       types.ErrorCode
	status     int
	message    string // fixed text; also the English key of the console translation
	openAIType string
	openAICode string // empty means "the vendor code when it is safe, else invalid_request_error"
	claudeType string
	// forwardText publishes the masked upstream text: these categories are
	// length and parameter problems that only the vendor text explains.
	forwardText bool
}

var relayFailures = map[types.ErrorCode]relayFailure{
	relayHistoryIncompatible: {
		code: relayHistoryIncompatible, status: 400,
		message:    "This conversation cannot continue. Start a new conversation or contact support with the request ID.",
		openAIType: "invalid_request_error", openAICode: string(relayHistoryIncompatible), claudeType: "invalid_request_error",
	},
	relayContextLengthExceeded: {
		code: relayContextLengthExceeded, status: 400,
		message:    "The input is too long. Shorten the conversation history and try again.",
		openAIType: "invalid_request_error", openAICode: "context_length_exceeded", claudeType: "invalid_request_error",
		forwardText: true,
	},
	relayContentRejected: {
		code: relayContentRejected, status: 400,
		message:    "The request was rejected by the model safety policy.",
		openAIType: "invalid_request_error", openAICode: "content_policy_violation", claudeType: "invalid_request_error",
	},
	relayRequestRejected: {
		code: relayRequestRejected, status: 400,
		message:    "The model could not process this request. Check the model and request parameters or contact support.",
		openAIType: "invalid_request_error", openAICode: "", claudeType: "invalid_request_error",
		forwardText: true,
	},
	relayServiceUnavailable: {
		code: relayServiceUnavailable, status: 502,
		message:    "The model service is currently unavailable. Try again later or contact support.",
		openAIType: "server_error", openAICode: string(relayServiceUnavailable), claudeType: "api_error",
	},
	relayCapacityUnavailable: {
		code: relayCapacityUnavailable, status: 503,
		message:    "The model service is busy. Try again later.",
		openAIType: "server_error", openAICode: string(relayCapacityUnavailable), claudeType: "overloaded_error",
	},
	relayTimeout: {
		code: relayTimeout, status: 504,
		message:    "The model response timed out. Try again later.",
		openAIType: "server_error", openAICode: string(relayTimeout), claudeType: "api_error",
	},
	relayServiceError: {
		code: relayServiceError, status: 502,
		message:    "The model service encountered an error. Try again later or contact support.",
		openAIType: "server_error", openAICode: string(relayServiceError), claudeType: "api_error",
	},
}

// channelCredentialKeywords mark a client-status error that is really the
// channel's own credential, permission or balance problem. Publishing such a
// vendor 400 as a parameter error would tell the user their own token failed,
// as with Gemini "API key not valid" or DashScope "Arrearage".
var channelCredentialKeywords = []string{
	"api key", "api_key", "apikey", "access key", "authenticat", "unauthorized",
	"permission denied", "quota", "balance", "billing", "arrearage", "overdue",
	"credit", "account", "suspended",
	"余额", "欠费", "额度", "密钥", "鉴权", "认证",
}

// isChannelCredentialFailure reports whether the vendor text or code names the
// channel's own credential, permission or balance problem. message is the
// already lowercased error text.
func isChannelCredentialFailure(message, upstreamCode string) bool {
	text := message + " " + strings.ToLower(upstreamCode)
	for _, keyword := range channelCredentialKeywords {
		if strings.Contains(text, keyword) {
			return true
		}
	}
	return false
}

// classifyRelayFailure reports the public category and whether the upstream
// error already carried a gateway-owned code. Such a code is re-rendered with
// its fixed text: an upstream cannot bypass sanitization by sending a
// gateway-shaped error with arbitrary text.
func classifyRelayFailure(apiErr *types.NewAPIError) (relayFailure, bool) {
	code := string(apiErr.GetErrorCode())
	if failure, exists := relayFailures[apiErr.GetErrorCode()]; exists {
		return failure, true
	}
	message := strings.ToLower(apiErr.Error())
	switch {
	case strings.Contains(message, "reasoning_content") &&
		(strings.Contains(message, "must be passed back") || strings.Contains(message, "required")):
		return relayFailures[relayHistoryIncompatible], false
	case code == "context_length_exceeded" || code == "max_context_length" ||
		strings.Contains(message, "maximum context length") || strings.Contains(message, "context length exceeded") ||
		strings.Contains(message, "prompt is too long") || strings.Contains(message, "exceeds the context window"):
		return relayFailures[relayContextLengthExceeded], false
	case IsViolationFeeCode(apiErr.GetErrorCode()) || HasCSAMViolationMarker(apiErr) ||
		code == "content_policy_violation" || code == "content_filter" || code == "prompt_blocked":
		return relayFailures[relayContentRejected], false
	case errors.Is(apiErr, context.DeadlineExceeded) || apiErr.StatusCode == 408 || apiErr.StatusCode == 504:
		return relayFailures[relayTimeout], false
	case apiErr.StatusCode == 429 || apiErr.StatusCode == 503 || apiErr.StatusCode == 529 ||
		code == "overloaded_error" || code == "rate_limit_error" || code == "rate_limit_exceeded":
		return relayFailures[relayCapacityUnavailable], false
	case apiErr.StatusCode == 401 || apiErr.StatusCode == 402 || apiErr.StatusCode == 403 || types.IsChannelError(apiErr):
		return relayFailures[relayServiceUnavailable], false
	case isChannelCredentialFailure(message, upstreamErrorCode(apiErr)):
		// Vendors report their own credential and balance problems as 400s.
		return relayFailures[relayServiceUnavailable], false
	case apiErr.StatusCode == 400 || apiErr.StatusCode == 413 || apiErr.StatusCode == 422 || code == "invalid_request_error":
		return relayFailures[relayRequestRejected], false
	default:
		return relayFailures[relayServiceError], false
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

// PublicRelayError is the client-facing value of a relay failure. It is built
// separately from the original, whose facts channel health, retries and
// settlement keep reading.
type PublicRelayError struct {
	StatusCode int
	code       types.ErrorCode
	message    string
	// The Claude schema has no code, and its message must stay recognizable to
	// Claude Code, so that protocol gets its own type and message.
	claudeMessage string
	openAIType    string
	openAICode    string
	claudeType    string
}

func (e *PublicRelayError) GetErrorCode() types.ErrorCode { return e.code }

func (e *PublicRelayError) Error() string { return e.message }

func (e *PublicRelayError) OpenAIError() types.OpenAIError {
	return types.OpenAIError{Message: e.message, Type: e.openAIType, Code: e.openAICode}
}

func (e *PublicRelayError) ClaudeError() types.ClaudeError {
	return types.ClaudeError{Type: e.claudeType, Message: e.claudeMessage}
}

// NewPublicRelayError builds the public value. Never mutate the original:
// channel health, retries and settlement need its original facts.
func NewPublicRelayError(c *gin.Context, apiErr *types.NewAPIError) *PublicRelayError {
	if apiErr == nil {
		return nil
	}
	if isLocalPublicRelayError(apiErr) {
		// A gateway rejection keeps its own business reason; only the request
		// id is added.
		message := withPublicRequestID(c, maskedLocalError(c, apiErr))
		return &PublicRelayError{
			StatusCode:    apiErr.StatusCode,
			code:          apiErr.GetErrorCode(),
			message:       message,
			claudeMessage: message,
			openAIType:    string(types.ErrorTypeNewAPIError),
			openAICode:    string(apiErr.GetErrorCode()),
			claudeType:    string(apiErr.GetErrorCode()),
		}
	}
	failure, gatewayOwned := classifyRelayFailure(apiErr)
	message := localizedRelayFailure(c, failure)
	if failure.forwardText && !gatewayOwned {
		if text := upstreamErrorText(c, apiErr); strings.TrimSpace(text) != "" {
			message = clampPublicErrorText(text)
		}
	}
	public := &PublicRelayError{
		StatusCode: failure.status,
		code:       failure.code,
		message:    withPublicRequestID(c, message),
		openAIType: failure.openAIType,
		openAICode: failure.openAICode,
		claudeType: failure.claudeType,
	}
	if public.openAICode == "" {
		public.openAICode = "invalid_request_error"
		if !gatewayOwned {
			if code := upstreamErrorCode(apiErr); safeUpstreamCode.MatchString(code) {
				public.openAICode = code
			}
		}
	}
	public.claudeMessage = public.message
	if failure.code == relayContextLengthExceeded && !strings.Contains(strings.ToLower(public.message), "prompt is too long") {
		// Claude Code recognizes an over-long prompt by this phrase.
		public.claudeMessage = "prompt is too long: " + public.message
	}
	return public
}

func localizedRelayFailure(c *gin.Context, failure relayFailure) string {
	message := i18n.T(c, string(failure.code))
	if message == string(failure.code) {
		message = failure.message
	}
	return message
}

// maskedLocalError keeps a gateway rejection readable while masking the
// channel addresses configured for this request.
func maskedLocalError(c *gin.Context, apiErr *types.NewAPIError) string {
	if c == nil {
		return apiErr.MaskSensitiveError()
	}
	return apiErr.MaskSensitiveError(common.UpstreamAddresses(c)...)
}

// upstreamErrorText is the vendor text alone: an OpenRouter-style error appends
// its metadata to the error string, and metadata never becomes public.
func upstreamErrorText(c *gin.Context, apiErr *types.NewAPIError) string {
	text := ""
	switch relayError := apiErr.RelayError.(type) {
	case types.OpenAIError:
		text = relayError.Message
	case types.ClaudeError:
		text = relayError.Message
	}
	if text == "" {
		text = apiErr.Error()
	}
	if c == nil {
		return common.MaskSensitiveInfo(text)
	}
	return common.MaskSensitiveInfo(text, common.UpstreamAddresses(c)...)
}

func upstreamErrorCode(apiErr *types.NewAPIError) string {
	switch relayError := apiErr.RelayError.(type) {
	case types.OpenAIError:
		code, _ := relayError.Code.(string)
		return code
	case types.ClaudeError:
		return relayError.Type
	}
	return ""
}

func clampPublicErrorText(text string) string {
	if len(text) <= publicRelayErrorTextLimit {
		return text
	}
	return strings.ToValidUTF8(text[:publicRelayErrorTextLimit], "") + "…"
}

func withPublicRequestID(c *gin.Context, message string) string {
	if c == nil {
		return message
	}
	if requestID := c.GetString(common.RequestIdKey); requestID != "" && !strings.Contains(message, requestID) {
		return common.MessageWithRequestId(message, requestID)
	}
	return message
}

// RelayErrorLogMessage returns the console text of a failed relay request: the
// masked upstream text for the categories whose public text forwards it, else
// a stable English source for console translation.
func RelayErrorLogMessage(c *gin.Context, apiErr *types.NewAPIError) string {
	if apiErr == nil {
		return ""
	}
	if isLocalPublicRelayError(apiErr) {
		return maskedLocalError(c, apiErr)
	}
	failure, gatewayOwned := classifyRelayFailure(apiErr)
	if failure.forwardText && !gatewayOwned {
		if text := upstreamErrorText(c, apiErr); strings.TrimSpace(text) != "" {
			return clampPublicErrorText(text)
		}
	}
	return failure.message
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
	public := NewPublicRelayError(c, apiErr)
	openAIError := public.OpenAIError()
	publicError := any(openAIError)
	if claude {
		publicError = public.ClaudeError()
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
		result = map[string]any{"type": kind, "code": openAIError.Code, "message": public.Error()}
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
		return []byte(`{"error":{"type":"server_error","code":"relay_service_error","message":"The model service encountered an error. Try again later or contact support."}}`)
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
