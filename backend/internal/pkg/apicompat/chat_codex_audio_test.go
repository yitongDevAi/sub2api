package apicompat

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func TestCodexChatInputAudio(t *testing.T) {
	for _, part := range []string{
		`{"type":"input_audio","input_audio":{"format":"wav","data":"UklGRigAAABXQVZFZm10IBAAAAABAAEAwF0AAIC7AAACABAAZGF0YQQAAAABAAEA"}}`,
		`{"type":"audio_url","audio_url":{"url":"data:audio/wav;base64,UklGRigAAABXQVZFZm10IBAAAAABAAEAwF0AAIC7AAACABAAZGF0YQQAAAABAAEA"}}`,
		`{"type":"input_audio","audio_url":"data:audio/wav;base64,UklGRigAAABXQVZFZm10IBAAAAABAAEAwF0AAIC7AAACABAAZGF0YQQAAAABAAEA"}`,
	} {
		var req ChatCompletionsRequest
		require.NoError(t, json.Unmarshal([]byte(`{"model":"gpt-6.3-astra","messages":[{"role":"user","content":[{"type":"text","text":"test"},{"type":"image_url","image_url":{"url":"data:image/png;base64,YWJj"}},`+part+`]}]}`), &req))
		out, err := ChatCompletionsToResponsesWithOptions(&req, ChatCompletionsToResponsesOptions{CodexAudio: true})
		require.NoError(t, err)
		content := gjson.GetBytes(out.Input, "0.content")
		require.Equal(t, "input_image", content.Get("1.type").String())
		require.Equal(t, "input_audio", content.Get("2.type").String())
		require.Equal(t, "data:audio/wav;base64,UklGRigAAABXQVZFZm10IBAAAAABAAEAwF0AAIC7AAACABAAZGF0YQQAAAABAAEA", content.Get("2.audio_url").String())
		require.False(t, content.Get("2.file_data").Exists())
		_, err = ChatCompletionsToResponses(&req)
		require.ErrorIs(t, err, ErrUnsupportedInputAudio)
	}
}
func TestCodexChatInputAudioInvalid(t *testing.T) {
	for _, part := range []string{
		`{"type":"audio_url","audio_url":"https://example.com/sound.wav"}`,
		`{"type":"audio_url","audio_url":"data:audio/wav;base64,!"}`,
		`{"type":"audio_url","audio_url":"data:video/mp4;base64,YWJj"}`,
		`{"type":"input_audio","input_audio":{"format":"wav","data":"YWJj"},"audio_url":"data:audio/wav;base64,YWJj"}`,
	} {
		var req ChatCompletionsRequest
		require.NoError(t, json.Unmarshal([]byte(`{"model":"gpt-6.3-astra","messages":[{"role":"user","content":[`+part+`]}]}`), &req))
		_, err := ChatCompletionsToResponsesWithOptions(&req, ChatCompletionsToResponsesOptions{CodexAudio: true})
		require.Error(t, err)
	}
}
