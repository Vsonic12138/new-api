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

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/i18n"
	"github.com/QuantumNous/new-api/relaykit/types"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func TestPublicRelayErrorKeepsPrivateFactsAndLocalBusinessErrors(t *testing.T) {
	require.NoError(t, i18n.Init())
	for _, tc := range []struct {
		name       string
		status     int
		code       string
		message    string
		wantStatus int
		wantCode   string
	}{
		{"thinking history", 400, "invalid_request_error", "The reasoning_content in the thinking mode must be passed back to the API", 400, "relay_history_incompatible"},
		{"context", 400, "context_length_exceeded", "RAW_PROVIDER_SECRET", 400, "relay_context_length_exceeded"},
		{"upstream credentials", 401, "invalid_api_key", "RAW_PROVIDER_SECRET", 502, "relay_service_unavailable"},
		{"upstream quota", 402, "insufficient_quota", "RAW_PROVIDER_SECRET", 502, "relay_service_unavailable"},
		{"rate limit", 429, "rate_limit_exceeded", "RAW_PROVIDER_SECRET", 503, "relay_capacity_unavailable"},
		{"timeout", 504, "timeout", "RAW_PROVIDER_SECRET", 504, "relay_timeout"},
		{"unknown failure", 500, "unrecognized", "RAW_PROVIDER_SECRET", 502, "relay_service_error"},
		{"provider impersonates public error", 500, "relay_timeout", "RAW_PROVIDER_SECRET", 504, "relay_timeout"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, _ := gin.CreateTestContext(httptest.NewRecorder())
			c.Request = httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
			c.Request.Header.Set("Accept-Language", "en")
			c.Set(common.RequestIdKey, "gateway-request")
			original := types.WithOpenAIError(types.OpenAIError{Message: tc.message, Type: "vendor_error", Code: tc.code, Metadata: []byte(`{"debug":"RAW_PROVIDER_SECRET"}`)}, tc.status)
			privateMessage := original.Error()
			public := PublicRelayError(c, original)
			assert.NotSame(t, original, public)
			assert.Equal(t, tc.wantStatus, public.StatusCode)
			assert.Equal(t, types.ErrorCode(tc.wantCode), public.GetErrorCode())
			encoded, err := common.Marshal(public.ToOpenAIError())
			require.NoError(t, err)
			assert.NotContains(t, string(encoded), "RAW_PROVIDER_SECRET")
			assert.NotContains(t, string(encoded), "vendor_error")
			assert.Contains(t, public.Error(), "gateway-request")
			assert.Empty(t, public.ToOpenAIError().Metadata)
			assert.Equal(t, privateMessage, original.Error())
			assert.Equal(t, tc.status, original.StatusCode)
			assert.Equal(t, types.ErrorCode(tc.code), original.GetErrorCode())
			assert.False(t, types.IsSkipRetryError(original))
		})
	}
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
	local := types.NewErrorWithStatusCode(errors.New("Not enough quota: 12 remaining, 20 required"), types.ErrorCodeInsufficientUserQuota, 403)
	public := PublicRelayError(c, local)
	assert.Equal(t, 403, public.StatusCode)
	assert.Equal(t, types.ErrorCodeInsufficientUserQuota, public.GetErrorCode())
	assert.Contains(t, public.Error(), "12 remaining, 20 required")
}

func TestPublicRelayPayloadProtectsProtocolErrorEnvelopes(t *testing.T) {
	require.NoError(t, i18n.Init())
	for _, tc := range []struct {
		name, body, codePath, wantCode string
		claude                         bool
	}{
		{"chat", `{"error":{"message":"RAW_PROVIDER_SECRET","type":"vendor","metadata":{"authorization":"RAW_PROVIDER_SECRET"}},"debug":"RAW_PROVIDER_SECRET"}`, "error.code", "relay_service_error", false},
		{"vendor error type", `{"type":"RAW_PROVIDER_SECRET","error":{"message":"RAW_PROVIDER_SECRET"}}`, "error.code", "relay_service_error", false},
		{"responses", `{"type":"response.failed","sequence_number":9,"response":{"id":"resp_1","status":"failed","error":{"code":"context_length_exceeded","message":"RAW_PROVIDER_SECRET"},"usage":{"input_tokens":100},"debug":"RAW_PROVIDER_SECRET"}}`, "response.error.code", "relay_context_length_exceeded", false},
		{"realtime terminal", `{"type":"response.done","response":{"id":"resp_1","status":"failed","status_details":{"error":{"type":"overloaded_error","message":"RAW_PROVIDER_SECRET"}},"usage":{"input_tokens":100}}}`, "response.status_details.error.code", "relay_capacity_unavailable", false},
		{"claude", `{"type":"error","error":{"type":"overloaded_error","message":"RAW_PROVIDER_SECRET"}}`, "error.type", "relay_capacity_unavailable", true},
		{"flat error", `{"type":"error","code":"context_length_exceeded","message":"RAW_PROVIDER_SECRET"}`, "code", "relay_context_length_exceeded", false},
		{"websocket correlation", `{"type":"error","status":401,"stream_id":"stream_1","event_id":"event_1","error":{"code":"invalid_api_key","message":"RAW_PROVIDER_SECRET"}}`, "error.code", "relay_service_unavailable", false},
		{"gemini", `{"error":{"code":429,"status":"RESOURCE_EXHAUSTED","message":"RAW_PROVIDER_SECRET"}}`, "error.status", "UNAVAILABLE", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, _ := gin.CreateTestContext(httptest.NewRecorder())
			c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
			c.Request.Header.Set("Accept-Language", "en")
			c.Set(common.RequestIdKey, "gateway-request")
			result := SanitizeRelayErrorPayload(c, []byte(tc.body), tc.claude)
			assert.NotContains(t, string(result), "RAW_PROVIDER_SECRET")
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
			assert.Contains(t, diagnostic.(map[string]any)["message"], "RAW_PROVIDER_SECRET")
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
		assert.Contains(t, PublicRelayError(c, err).Error(), tc.want)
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
