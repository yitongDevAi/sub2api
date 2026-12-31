package openaivideo

import (
	"bytes"
	"context"
	"errors"
	"strings"

	"github.com/tidwall/gjson"
	"github.com/tidwall/sjson"
)

type chatKey struct{}

// WithChat marks an admitted Chat Completions request. It cannot be set by a
// client header. The original URL remains intact for logging and billing.
func WithChat(ctx context.Context) context.Context { return context.WithValue(ctx, chatKey{}, true) }
func IsChat(ctx context.Context) bool              { return ctx.Value(chatKey{}) == true }

// ChatVideo converts an inline MP4 to the existing hosted reader's input shape.
// Keep unsupported combinations explicit: the generic Chat converter drops
// unknown parts, which would otherwise turn video questions into text only.
func ChatVideo(body []byte) ([]byte, bool, error) {
	if !bytes.Contains(body, []byte("video")) && !bytes.Contains(body, unicodeASCIIEscapeMarkerBytes) {
		return body, false, nil
	}
	msgs := gjson.GetBytes(body, "messages")
	var found bool
	for _, m := range msgs.Array() {
		content := m.Get("content")
		if !content.IsArray() {
			continue
		}
		for _, part := range content.Array() {
			switch part.Get("type").String() {
			case "video_url", "input_video", "video", "input_video_reference":
				found = true
			case "file":
				found = found || strings.HasPrefix(part.Get("file.file_data").String(), "data:video/")
			}
		}
	}
	if !found {
		return body, false, nil
	}
	invalid := errors.New("Chat video requires one inline data:video/mp4;base64 video_url with user text, no streaming or other tools")
	if !msgs.IsArray() || len(msgs.Array()) != 1 || gjson.GetBytes(body, "stream").Bool() || gjson.GetBytes(body, "input").Exists() {
		return nil, true, invalid
	}
	var content []map[string]string
	hasText := false
	videos := 0
	for _, m := range msgs.Array() {
		if m.Get("role").String() != "user" || !m.Get("content").IsArray() {
			return nil, true, invalid
		}
		for _, p := range m.Get("content").Array() {
			switch p.Get("type").String() {
			case "text", "input_text":
				if p.Get("text").Type != gjson.String {
					return nil, true, invalid
				}
				hasText = hasText || strings.TrimSpace(p.Get("text").String()) != ""
				content = append(content, map[string]string{"type": "input_text", "text": p.Get("text").String()})
			case "video_url", "input_video", "file":
				u := p.Get("video_url")
				if u.IsObject() {
					u = u.Get("url")
				}
				if p.Get("type").String() == "file" {
					u = p.Get("file.file_data")
				}
				if u.Type != gjson.String || !strings.HasPrefix(u.String(), "data:video/mp4;") {
					return nil, true, invalid
				}
				videos++
				content = append(content, map[string]string{"type": "input_video", "video_url": u.String()})
			default:
				return nil, true, invalid
			}
		}
	}
	if videos != 1 || !hasText {
		return nil, true, invalid
	}
	out, err := sjson.DeleteBytes(body, "messages")
	if err != nil {
		return nil, true, err
	}
	out, err = sjson.SetBytes(out, "input", []any{map[string]any{"role": "user", "content": content}})
	return out, true, err
}
