package service

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	"github.com/QuantumNous/new-api/i18n"
	"github.com/QuantumNous/new-api/relaykit/types"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

// relayErrorTestContext is the request context every public error in these
// tests is rendered for: one stated language and one gateway request id.
func relayErrorTestContext(t *testing.T) *gin.Context {
	t.Helper()
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
	c.Request.Header.Set("Accept-Language", "en")
	c.Set(common.RequestIdKey, "gateway-request")
	return c
}

func TestPublicRelayErrorKeepsPrivateFactsAndUsesProtocolCodes(t *testing.T) {
	require.NoError(t, i18n.Init())
	const secret = "RAW_PROVIDER_SECRET"
	for _, tc := range []struct {
		name             string
		build            func() *types.NewAPIError
		wantStatus       int
		wantCode         types.ErrorCode
		wantOpenAIType   string
		wantOpenAICode   string
		wantClaudeType   string
		wantMessage      string
		wantClaudeText   string
		wantAbsent       string
		forwardsUpstream bool
		wantOriginalCode types.ErrorCode
	}{
		{
			name: "thinking history",
			build: func() *types.NewAPIError {
				return types.WithOpenAIError(types.OpenAIError{
					Message: "The reasoning_content in the thinking mode must be passed back to the API",
					Type:    "vendor_error", Code: "invalid_request_error",
				}, 400)
			},
			wantStatus: 400, wantCode: relayHistoryIncompatible,
			wantOpenAIType: "invalid_request_error", wantOpenAICode: "relay_history_incompatible",
			wantClaudeType: "invalid_request_error",
			wantMessage:    "This conversation cannot continue", wantClaudeText: "This conversation cannot continue",
			wantOriginalCode: "invalid_request_error",
		},
		{
			name: "OpenAI context length",
			build: func() *types.NewAPIError {
				return types.WithOpenAIError(types.OpenAIError{
					Message: "This model's maximum context length is 8192 tokens",
					Type:    "invalid_request_error", Code: "context_length_exceeded",
					Metadata: []byte(`{"debug":"RAW_PROVIDER_SECRET"}`),
				}, 400)
			},
			wantStatus: 400, wantCode: relayContextLengthExceeded,
			wantOpenAIType: "invalid_request_error", wantOpenAICode: "context_length_exceeded",
			wantClaudeType:   "invalid_request_error",
			wantMessage:      "This model's maximum context length is 8192 tokens",
			wantClaudeText:   "prompt is too long: This model's maximum context length is 8192 tokens",
			forwardsUpstream: true, wantOriginalCode: "context_length_exceeded",
		},
		{
			name: "Anthropic prompt too long",
			build: func() *types.NewAPIError {
				return types.WithClaudeError(types.ClaudeError{
					Type:    "invalid_request_error",
					Message: "prompt is too long: 250000 tokens > 200000 maximum",
				}, 400)
			},
			wantStatus: 400, wantCode: relayContextLengthExceeded,
			wantOpenAIType: "invalid_request_error", wantOpenAICode: "context_length_exceeded",
			wantClaudeType:   "invalid_request_error",
			wantMessage:      "prompt is too long: 250000 tokens > 200000 maximum",
			wantClaudeText:   "prompt is too long: 250000 tokens > 200000 maximum",
			forwardsUpstream: true, wantOriginalCode: "invalid_request_error",
		},
		{
			name: "Anthropic overloaded",
			build: func() *types.NewAPIError {
				return types.WithClaudeError(types.ClaudeError{Type: "overloaded_error", Message: secret}, 529)
			},
			wantStatus: 503, wantCode: relayCapacityUnavailable,
			wantOpenAIType: "server_error", wantOpenAICode: "relay_capacity_unavailable",
			wantClaudeType: "overloaded_error",
			wantMessage:    "The model service is busy", wantClaudeText: "The model service is busy",
			wantOriginalCode: "overloaded_error",
		},
		{
			name: "upstream credentials",
			build: func() *types.NewAPIError {
				return types.WithOpenAIError(types.OpenAIError{Message: secret, Type: "vendor_error", Code: "invalid_api_key"}, 401)
			},
			wantStatus: 502, wantCode: relayServiceUnavailable,
			wantOpenAIType: "server_error", wantOpenAICode: "relay_service_unavailable",
			wantClaudeType: "api_error",
			wantMessage:    "The model service is currently unavailable", wantClaudeText: "The model service is currently unavailable",
			wantOriginalCode: "invalid_api_key",
		},
		{
			name: "upstream quota",
			build: func() *types.NewAPIError {
				return types.WithOpenAIError(types.OpenAIError{Message: secret, Type: "vendor_error", Code: "insufficient_quota"}, 402)
			},
			wantStatus: 502, wantCode: relayServiceUnavailable,
			wantOpenAIType: "server_error", wantOpenAICode: "relay_service_unavailable",
			wantClaudeType: "api_error",
			wantMessage:    "The model service is currently unavailable", wantClaudeText: "The model service is currently unavailable",
			wantOriginalCode: "insufficient_quota",
		},
		{
			name: "rate limit",
			build: func() *types.NewAPIError {
				return types.WithOpenAIError(types.OpenAIError{Message: secret, Type: "vendor_error", Code: "rate_limit_exceeded"}, 429)
			},
			wantStatus: 503, wantCode: relayCapacityUnavailable,
			wantOpenAIType: "server_error", wantOpenAICode: "relay_capacity_unavailable",
			wantClaudeType: "overloaded_error",
			wantMessage:    "The model service is busy", wantClaudeText: "The model service is busy",
			wantOriginalCode: "rate_limit_exceeded",
		},
		{
			name: "timeout",
			build: func() *types.NewAPIError {
				return types.WithOpenAIError(types.OpenAIError{Message: secret, Type: "vendor_error", Code: "timeout"}, 504)
			},
			wantStatus: 504, wantCode: relayTimeout,
			wantOpenAIType: "server_error", wantOpenAICode: "relay_timeout",
			wantClaudeType: "api_error",
			wantMessage:    "The model response timed out", wantClaudeText: "The model response timed out",
			wantOriginalCode: "timeout",
		},
		{
			name: "unknown failure",
			build: func() *types.NewAPIError {
				return types.WithOpenAIError(types.OpenAIError{Message: secret, Type: "vendor_error", Code: "unrecognized"}, 500)
			},
			wantStatus: 502, wantCode: relayServiceError,
			wantOpenAIType: "server_error", wantOpenAICode: "relay_service_error",
			wantClaudeType: "api_error",
			wantMessage:    "The model service encountered an error", wantClaudeText: "The model service encountered an error",
			wantOriginalCode: "unrecognized",
		},
		{
			name: "provider impersonates public error",
			build: func() *types.NewAPIError {
				return types.WithOpenAIError(types.OpenAIError{Message: secret, Type: "vendor_error", Code: "relay_timeout"}, 500)
			},
			wantStatus: 504, wantCode: relayTimeout,
			wantOpenAIType: "server_error", wantOpenAICode: "relay_timeout",
			wantClaudeType: "api_error",
			wantMessage:    "The model response timed out", wantClaudeText: "The model response timed out",
			wantOriginalCode: "relay_timeout",
		},
		{
			name: "provider impersonates request rejection",
			build: func() *types.NewAPIError {
				return types.WithOpenAIError(types.OpenAIError{Message: secret, Type: "vendor_error", Code: "relay_request_rejected"}, 400)
			},
			wantStatus: 400, wantCode: relayRequestRejected,
			wantOpenAIType: "invalid_request_error", wantOpenAICode: "invalid_request_error",
			wantClaudeType: "invalid_request_error",
			wantMessage:    "The model could not process this request", wantClaudeText: "The model could not process this request",
			wantOriginalCode: "relay_request_rejected",
		},
		{
			name: "Gemini credential error on a 400",
			build: func() *types.NewAPIError {
				return types.WithOpenAIError(types.OpenAIError{
					Message: "API key not valid. Please pass a valid API key.",
					Type:    "invalid_request_error", Code: "INVALID_ARGUMENT",
				}, 400)
			},
			wantStatus: 502, wantCode: relayServiceUnavailable,
			wantOpenAIType: "server_error", wantOpenAICode: "relay_service_unavailable",
			wantClaudeType: "api_error",
			wantMessage:    "The model service is currently unavailable", wantClaudeText: "The model service is currently unavailable",
			wantAbsent: "API key", wantOriginalCode: "INVALID_ARGUMENT",
		},
		{
			name: "DashScope arrearage on a 400",
			build: func() *types.NewAPIError {
				return types.WithOpenAIError(types.OpenAIError{
					Message: "Access denied, please make sure your account is in good standing.",
					Type:    "invalid_request_error", Code: "Arrearage",
				}, 400)
			},
			wantStatus: 502, wantCode: relayServiceUnavailable,
			wantOpenAIType: "server_error", wantOpenAICode: "relay_service_unavailable",
			wantClaudeType: "api_error",
			wantMessage:    "The model service is currently unavailable", wantClaudeText: "The model service is currently unavailable",
			wantAbsent: "account", wantOriginalCode: "Arrearage",
		},
		{
			name: "vendor code alone marks a credential failure",
			build: func() *types.NewAPIError {
				return types.WithOpenAIError(types.OpenAIError{
					Message: "Access denied", Type: "vendor_error", Code: "Arrearage",
				}, 400)
			},
			wantStatus: 502, wantCode: relayServiceUnavailable,
			wantOpenAIType: "server_error", wantOpenAICode: "relay_service_unavailable",
			wantClaudeType: "api_error",
			wantMessage:    "The model service is currently unavailable", wantClaudeText: "The model service is currently unavailable",
			wantAbsent: "Access denied", wantOriginalCode: "Arrearage",
		},
		{
			name: "plain parameter error keeps the upstream text",
			build: func() *types.NewAPIError {
				return types.WithOpenAIError(types.OpenAIError{
					Message: "Invalid value for 'temperature': expected a number",
					Type:    "invalid_request_error", Code: "invalid_request_error",
				}, 400)
			},
			wantStatus: 400, wantCode: relayRequestRejected,
			wantOpenAIType: "invalid_request_error", wantOpenAICode: "invalid_request_error",
			wantClaudeType:   "invalid_request_error",
			wantMessage:      "Invalid value for 'temperature': expected a number",
			wantClaudeText:   "Invalid value for 'temperature': expected a number",
			forwardsUpstream: true, wantOriginalCode: "invalid_request_error",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := relayErrorTestContext(t)
			original := tc.build()
			privateMessage := original.Error()
			originalStatus := original.StatusCode
			public := NewPublicRelayError(c, original)
			require.NotNil(t, public)
			assert.Equal(t, tc.wantStatus, public.StatusCode)
			assert.Equal(t, tc.wantCode, public.GetErrorCode())

			openAI := public.OpenAIError()
			assert.Equal(t, tc.wantOpenAIType, openAI.Type)
			assert.Equal(t, tc.wantOpenAICode, openAI.Code)
			assert.Empty(t, openAI.Metadata)
			assert.Contains(t, openAI.Message, tc.wantMessage)
			assert.Contains(t, openAI.Message, "gateway-request")
			claude := public.ClaudeError()
			assert.Equal(t, tc.wantClaudeType, claude.Type)
			assert.Contains(t, claude.Message, tc.wantClaudeText)
			assert.Contains(t, claude.Message, "gateway-request")
			assert.NotContains(t, claude.Message, "prompt is too long: prompt is too long")
			if tc.forwardsUpstream {
				assert.Contains(t, openAI.Message, tc.wantMessage)
			} else {
				assert.NotContains(t, openAI.Message, secret)
				assert.NotContains(t, claude.Message, secret)
			}
			if tc.wantAbsent != "" {
				assert.NotContains(t, openAI.Message, tc.wantAbsent)
				assert.NotContains(t, claude.Message, tc.wantAbsent)
			}

			// The original error keeps its own facts for retries, channel
			// health and settlement.
			assert.NotSame(t, original, public)
			assert.Equal(t, privateMessage, original.Error())
			assert.Equal(t, originalStatus, original.StatusCode)
			assert.Equal(t, tc.wantOriginalCode, original.GetErrorCode())
			assert.False(t, types.IsSkipRetryError(original))
		})
	}
}

func TestPublicRelayErrorKeepsLocalBusinessErrors(t *testing.T) {
	c := relayErrorTestContext(t)
	local := types.NewErrorWithStatusCode(errors.New("Not enough quota: 12 remaining, 20 required"), types.ErrorCodeInsufficientUserQuota, 403)
	public := NewPublicRelayError(c, local)
	assert.Equal(t, 403, public.StatusCode)
	assert.Equal(t, types.ErrorCodeInsufficientUserQuota, public.GetErrorCode())
	assert.Contains(t, public.Error(), "12 remaining, 20 required")
	assert.Contains(t, public.Error(), "gateway-request")
	assert.Equal(t, "new_api_error", public.OpenAIError().Type)

	// A caller without a request context, such as payload sanitization in a
	// websocket read loop, still gets a value.
	withoutContext := NewPublicRelayError(nil, local)
	require.NotNil(t, withoutContext)
	assert.Equal(t, 403, withoutContext.StatusCode)
	assert.Nil(t, NewPublicRelayError(c, nil))
}

func TestPublicRelayErrorForwardsSanitizedRequestErrors(t *testing.T) {
	require.NoError(t, i18n.Init())
	const longText = "界"
	for _, tc := range []struct {
		name           string
		code           string
		message        string
		wantOpenAICode string
		wantMessage    string
		wantAbsent     string
	}{
		{
			name: "safe upstream code keeps its identifier and masks addresses",
			code: "invalid_input", message: "input[2].name must be a string; https://upstream.example/v1/chat failed",
			wantOpenAICode: "invalid_input", wantMessage: "input[2].name must be a string", wantAbsent: "upstream.example",
		},
		{
			name: "unsafe upstream code falls back to the standard identifier",
			code: "Bad Code!", message: "temperature must be between 0 and 2",
			wantOpenAICode: "invalid_request_error", wantMessage: "temperature must be between 0 and 2",
		},
		{
			name: "empty upstream text falls back to the fixed local text",
			code: "invalid_request_error", message: "",
			wantOpenAICode: "invalid_request_error", wantMessage: "The model could not process this request",
		},
		{
			name: "long upstream text is cut on a rune boundary",
			code: "invalid_input", message: strings.Repeat(longText, 500),
			wantOpenAICode: "invalid_input", wantMessage: strings.Repeat(longText, 341),
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := relayErrorTestContext(t)
			common.SetContextKey(c, constant.ContextKeyChannelBaseUrl, "https://upstream.example")
			original := types.WithOpenAIError(types.OpenAIError{
				Message: tc.message, Type: "invalid_request_error", Code: tc.code,
			}, 400)
			public := NewPublicRelayError(c, original)
			assert.Equal(t, 400, public.StatusCode)
			assert.Equal(t, relayRequestRejected, public.GetErrorCode())
			openAI := public.OpenAIError()
			assert.Equal(t, "invalid_request_error", openAI.Type)
			assert.Equal(t, tc.wantOpenAICode, openAI.Code)
			assert.Equal(t, "invalid_request_error", public.ClaudeError().Type)
			assert.Contains(t, openAI.Message, tc.wantMessage)
			assert.Contains(t, openAI.Message, "gateway-request")
			if tc.wantAbsent != "" {
				assert.NotContains(t, openAI.Message, tc.wantAbsent)
			}
			assert.True(t, utf8.ValidString(openAI.Message))
			assert.NotContains(t, openAI.Message, strings.Repeat(longText, 342))
		})
	}
}

func TestRelayErrorLogMessageFollowsPublicTextPolicy(t *testing.T) {
	require.NoError(t, i18n.Init())
	const secret = "RAW_PROVIDER_SECRET"
	c := relayErrorTestContext(t)
	for _, tc := range []struct {
		name   string
		build  func() *types.NewAPIError
		want   string
		absent string
	}{
		{
			name: "context length keeps the upstream text",
			build: func() *types.NewAPIError {
				return types.WithOpenAIError(types.OpenAIError{Message: "maximum context length is 8192 tokens", Code: "context_length_exceeded"}, 400)
			},
			want: "maximum context length is 8192 tokens",
		},
		{
			name: "request rejection keeps the upstream text",
			build: func() *types.NewAPIError {
				return types.WithOpenAIError(types.OpenAIError{Message: "temperature must be between 0 and 2", Code: "invalid_input"}, 400)
			},
			want: "temperature must be between 0 and 2",
		},
		{
			name: "service error keeps the fixed English source",
			build: func() *types.NewAPIError {
				return types.WithOpenAIError(types.OpenAIError{Message: secret, Type: "vendor"}, 500)
			},
			want: "The model service encountered an error", absent: secret,
		},
		{
			name: "gateway-shaped upstream code keeps the fixed English source",
			build: func() *types.NewAPIError {
				return types.WithOpenAIError(types.OpenAIError{Message: secret, Code: "relay_request_rejected"}, 400)
			},
			want: "The model could not process this request", absent: secret,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := RelayErrorLogMessage(c, tc.build())
			assert.Contains(t, got, tc.want)
			assert.NotContains(t, got, "gateway-request")
			if tc.absent != "" {
				assert.NotContains(t, got, tc.absent)
			}
		})
	}
	local := types.NewErrorWithStatusCode(errors.New("Not enough quota: 12 remaining"), types.ErrorCodeInsufficientUserQuota, 403)
	assert.Equal(t, "Not enough quota: 12 remaining", RelayErrorLogMessage(c, local))
	assert.Empty(t, RelayErrorLogMessage(c, nil))
}

func TestPublicRelayPayloadProtectsProtocolErrorEnvelopes(t *testing.T) {
	require.NoError(t, i18n.Init())
	for _, tc := range []struct {
		name, body, codePath, wantCode string
		claude                         bool
		forwarded                      string
		wantDiagnostic                 string
	}{
		{
			name:     "chat error keeps the fixed text",
			body:     `{"error":{"message":"RAW_PROVIDER_SECRET","type":"vendor","metadata":{"authorization":"RAW_PROVIDER_SECRET"}},"debug":"RAW_PROVIDER_SECRET"}`,
			codePath: "error.code", wantCode: "relay_service_error", wantDiagnostic: "RAW_PROVIDER_SECRET",
		},
		{
			name:     "vendor error type is not forwarded",
			body:     `{"type":"RAW_PROVIDER_SECRET","error":{"message":"RAW_PROVIDER_SECRET"}}`,
			codePath: "error.code", wantCode: "relay_service_error", wantDiagnostic: "RAW_PROVIDER_SECRET",
		},
		{
			name:     "responses failed keeps the standard context code and text",
			body:     `{"type":"response.failed","sequence_number":9,"response":{"id":"resp_1","status":"failed","error":{"code":"context_length_exceeded","message":"This model's maximum context length is 8192 tokens"},"usage":{"input_tokens":100},"debug":"RAW_PROVIDER_SECRET"}}`,
			codePath: "response.error.code", wantCode: "context_length_exceeded",
			forwarded:      "This model's maximum context length is 8192 tokens",
			wantDiagnostic: "This model's maximum context length is 8192 tokens",
		},
		{
			name:     "realtime terminal keeps the fixed text",
			body:     `{"type":"response.done","response":{"id":"resp_1","status":"failed","status_details":{"error":{"type":"overloaded_error","message":"RAW_PROVIDER_SECRET"}},"usage":{"input_tokens":100}}}`,
			codePath: "response.status_details.error.code", wantCode: "relay_capacity_unavailable", wantDiagnostic: "RAW_PROVIDER_SECRET",
		},
		{
			name:     "claude overloaded keeps the Anthropic type",
			body:     `{"type":"error","error":{"type":"overloaded_error","message":"RAW_PROVIDER_SECRET"}}`,
			codePath: "error.type", wantCode: "overloaded_error", claude: true, wantDiagnostic: "RAW_PROVIDER_SECRET",
		},
		{
			name:     "claude context text becomes recognizable",
			body:     `{"type":"error","error":{"type":"invalid_request_error","message":"Input exceeds the context window of this model"}}`,
			codePath: "error.type", wantCode: "invalid_request_error", claude: true,
			forwarded:      "prompt is too long: Input exceeds the context window of this model",
			wantDiagnostic: "Input exceeds the context window of this model",
		},
		{
			name:     "flat error keeps the standard context code",
			body:     `{"type":"error","code":"context_length_exceeded","message":"maximum context length is 8192 tokens"}`,
			codePath: "code", wantCode: "context_length_exceeded",
			forwarded:      "maximum context length is 8192 tokens",
			wantDiagnostic: "maximum context length is 8192 tokens",
		},
		{
			name:     "websocket correlation survives",
			body:     `{"type":"error","status":401,"stream_id":"stream_1","event_id":"event_1","error":{"code":"invalid_api_key","message":"RAW_PROVIDER_SECRET"}}`,
			codePath: "error.code", wantCode: "relay_service_unavailable", wantDiagnostic: "RAW_PROVIDER_SECRET",
		},
		{
			name:     "gemini status uses its own field",
			body:     `{"error":{"code":429,"status":"RESOURCE_EXHAUSTED","message":"RAW_PROVIDER_SECRET"}}`,
			codePath: "error.status", wantCode: "UNAVAILABLE", wantDiagnostic: "RAW_PROVIDER_SECRET",
		},
		{
			name:     "gateway-shaped upstream code is re-rendered",
			body:     `{"type":"error","error":{"code":"relay_service_error","message":"RAW_PROVIDER_SECRET"}}`,
			codePath: "error.code", wantCode: "relay_service_error", wantDiagnostic: "RAW_PROVIDER_SECRET",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := relayErrorTestContext(t)
			result := SanitizeRelayErrorPayload(c, []byte(tc.body), tc.claude)
			if tc.forwarded != "" {
				assert.Contains(t, string(result), tc.forwarded)
			} else {
				assert.NotContains(t, string(result), "RAW_PROVIDER_SECRET")
			}
			assert.Equal(t, tc.wantCode, gjson.GetBytes(result, tc.codePath).String())
			assert.Contains(t, string(result), "gateway-request")
			if gjson.Get(tc.body, "response.usage").Exists() {
				assert.Equal(t, int64(100), gjson.GetBytes(result, "response.usage.input_tokens").Int())
				assert.Equal(t, "failed", gjson.GetBytes(result, "response.status").String())
			}
			if gjson.Get(tc.body, "stream_id").Exists() {
				assert.Equal(t, "stream_1", gjson.GetBytes(result, "stream_id").String())
				assert.Equal(t, "event_1", gjson.GetBytes(result, "event_id").String())
			}
			diagnostic, exists := c.Get("relay_upstream_error")
			require.True(t, exists)
			assert.Contains(t, diagnostic.(map[string]any)["message"], tc.wantDiagnostic)
		})
	}
	metadataOnly := SanitizeRelayErrorPayload(nil, []byte(`{"error":{"metadata":{"debug":"RAW_PROVIDER_SECRET"}}}`), false)
	assert.NotContains(t, string(metadataOnly), "RAW_PROVIDER_SECRET")
	assert.Equal(t, "relay_service_error", gjson.GetBytes(metadataOnly, "error.code").Str)
	for _, body := range []string{
		`{"choices":[{"delta":{"content":"error: RAW_PROVIDER_SECRET"}}]}`,
		`{"type":"response.function_call_arguments.delta","delta":"{\"error\":\"RAW_PROVIDER_SECRET\"}"}`,
		`{"choices":[],"error":{"message":"","type":"","code":null}}`,
		`{"type":"response.incomplete","response":{"status":"incomplete","incomplete_details":{"reason":"max_output_tokens"}}}`,
		`[DONE]`,
	} {
		assert.Equal(t, body, string(SanitizeRelayErrorPayload(nil, []byte(body), false)))
	}
}

func TestPublicRelayErrorLanguages(t *testing.T) {
	require.NoError(t, i18n.Init())
	for _, tc := range []struct{ language, want string }{{"en", "The model service is busy"}, {"zh-CN", "当前模型服务繁忙"}, {"zh-TW", "目前模型服務忙碌"}} {
		c, _ := gin.CreateTestContext(httptest.NewRecorder())
		c.Request = httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
		c.Request.Header.Set("Accept-Language", tc.language)
		err := types.WithOpenAIError(types.OpenAIError{Message: "RAW_PROVIDER_SECRET"}, 429)
		assert.Contains(t, NewPublicRelayError(c, err).Error(), tc.want)
	}
}

func TestResetStatusCode(t *testing.T) {
	t.Parallel()

	testCases := []struct {
		name             string
		statusCode       int
		statusCodeConfig string
		expectedCode     int
	}{
		{
			name:             "map string value",
			statusCode:       429,
			statusCodeConfig: `{"429":"503"}`,
			expectedCode:     503,
		},
		{
			name:             "map int value",
			statusCode:       429,
			statusCodeConfig: `{"429":503}`,
			expectedCode:     503,
		},
		{
			name:             "skip invalid string value",
			statusCode:       429,
			statusCodeConfig: `{"429":"bad-code"}`,
			expectedCode:     429,
		},
		{
			name:             "skip status code 200",
			statusCode:       200,
			statusCodeConfig: `{"200":503}`,
			expectedCode:     200,
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			newAPIError := &types.NewAPIError{
				StatusCode: tc.statusCode,
			}
			ResetStatusCode(newAPIError, tc.statusCodeConfig)
			require.Equal(t, tc.expectedCode, newAPIError.StatusCode)
		})
	}
}

func TestRelayErrorHandlerTruncatesInvalidJSONBodyInLog(t *testing.T) {
	withDebugEnabled(t, false)

	body := strings.Repeat("b", common.LocalLogContentLimit+256)
	var logBuffer bytes.Buffer

	common.LogWriterMu.Lock()
	oldWriter := gin.DefaultErrorWriter
	gin.DefaultErrorWriter = &logBuffer
	common.LogWriterMu.Unlock()
	t.Cleanup(func() {
		common.LogWriterMu.Lock()
		gin.DefaultErrorWriter = oldWriter
		common.LogWriterMu.Unlock()
	})

	resp := &http.Response{
		StatusCode: http.StatusInternalServerError,
		Body:       io.NopCloser(strings.NewReader(body)),
	}

	newAPIError := RelayErrorHandler(context.Background(), resp, false)

	require.NotNil(t, newAPIError)
	require.Equal(t, "bad response status code 500", newAPIError.Error())
	require.Contains(t, logBuffer.String(), "[truncated")
	require.Contains(t, logBuffer.String(), fmt.Sprintf("original_length=%d", len(body)))
	require.NotContains(t, logBuffer.String(), strings.Repeat("b", common.LocalLogContentLimit+1))
}

func TestRelayErrorHandlerKeepsStructuredErrorMessage(t *testing.T) {
	message := strings.Repeat("c", common.LocalLogContentLimit+256)
	body := `{"message":"` + message + `"}`
	resp := &http.Response{
		StatusCode: http.StatusInternalServerError,
		Body:       io.NopCloser(strings.NewReader(body)),
	}

	newAPIError := RelayErrorHandler(context.Background(), resp, false)

	require.NotNil(t, newAPIError)
	require.Equal(t, message, newAPIError.Error())
}

func TestRelayErrorHandlerKeepsOpenAIErrorMessage(t *testing.T) {
	message := strings.Repeat("d", common.LocalLogContentLimit+256)
	body := `{"error":{"message":"` + message + `","type":"server_error","code":"server_error"}}`
	resp := &http.Response{
		StatusCode: http.StatusInternalServerError,
		Body:       io.NopCloser(strings.NewReader(body)),
	}

	newAPIError := RelayErrorHandler(context.Background(), resp, false)

	require.NotNil(t, newAPIError)
	require.Equal(t, message, newAPIError.Error())
}

func TestRelayErrorHandlerKeepsInvalidJSONBodyInDebugLog(t *testing.T) {
	withDebugEnabled(t, true)

	body := strings.Repeat("e", common.LocalLogContentLimit+256)
	var logBuffer bytes.Buffer

	common.LogWriterMu.Lock()
	oldWriter := gin.DefaultErrorWriter
	gin.DefaultErrorWriter = &logBuffer
	common.LogWriterMu.Unlock()
	t.Cleanup(func() {
		common.LogWriterMu.Lock()
		gin.DefaultErrorWriter = oldWriter
		common.LogWriterMu.Unlock()
	})

	resp := &http.Response{
		StatusCode: http.StatusInternalServerError,
		Body:       io.NopCloser(strings.NewReader(body)),
	}

	newAPIError := RelayErrorHandler(context.Background(), resp, false)

	require.NotNil(t, newAPIError)
	require.NotContains(t, logBuffer.String(), "[truncated")
	require.Contains(t, logBuffer.String(), body)
}

func withDebugEnabled(t *testing.T, enabled bool) {
	t.Helper()

	oldDebug := common.DebugEnabled
	common.DebugEnabled = enabled
	t.Cleanup(func() {
		common.DebugEnabled = oldDebug
	})
}
