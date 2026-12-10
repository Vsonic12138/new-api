package common

import (
	"bytes"
	"io"
	"slices"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/relaykit/relayconvert/reasoning"
	"github.com/QuantumNous/new-api/relaykit/types"
)

// ApplyRequestCompatibility runs on final JSON, after channel overrides and
// before egress validation. It never changes thinking mode or request pricing.
func ApplyRequestCompatibility(info *RelayInfo, body []byte) ([]byte, *types.NewAPIError) {
	if !info.ChannelOtherSettings.DeepSeekReasoningReplay {
		return body, nil
	}
	updated, err := reasoning.NormalizeDeepSeekReplay(body, info.GetFinalRequestRelayFormat() == types.RelayFormatClaude)
	if err != nil {
		return nil, types.NewError(err, types.ErrorCodeConvertRequestFailed, types.ErrOptionWithSkipRetry())
	}
	if !bytes.Equal(body, updated) && !slices.Contains(info.RequestCompatibility, "deepseek_reasoning_replay") {
		info.RequestCompatibility = append(info.RequestCompatibility, "deepseek_reasoning_replay")
	}
	return updated, nil
}

// CompatibilityStorage leaves the original replay storage untouched for later
// channel attempts. Only an opted-in channel reads and copies the JSON body.
func CompatibilityStorage(info *RelayInfo, storage common.BodyStorage) (common.BodyStorage, io.Closer, *types.NewAPIError) {
	if !info.ChannelOtherSettings.DeepSeekReasoningReplay {
		return storage, nil, nil
	}
	body, err := storage.Bytes()
	if err != nil {
		return nil, nil, types.NewError(err, types.ErrorCodeReadRequestBodyFailed, types.ErrOptionWithSkipRetry())
	}
	updated, apiErr := ApplyRequestCompatibility(info, body)
	if apiErr != nil {
		return nil, nil, apiErr
	}
	if bytes.Equal(body, updated) {
		return storage, nil, nil
	}
	copyStorage, err := common.CreateBodyStorage(updated)
	if err != nil {
		return nil, nil, types.NewError(err, types.ErrorCodeReadRequestBodyFailed, types.ErrOptionWithSkipRetry())
	}
	return copyStorage, copyStorage, nil
}
