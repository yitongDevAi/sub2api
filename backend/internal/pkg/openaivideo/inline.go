package openaivideo

import (
	"bytes"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"

	"github.com/MoeForge/moego/ojson"
)

const (
	inlineVideoMIME        = "video/mp4"
	maxInlineDataURLHeader = 256
)

var inputVideoMarkerBytes = []byte("input_video")

// InlineVideoError is a client-facing rejection of an inline Base64 video.
type InlineVideoError struct {
	Status  int
	Type    string
	message string
}

func (e InlineVideoError) Error() string { return e.message }

func badInlineVideo(message string) InlineVideoError {
	return InlineVideoError{Status: http.StatusBadRequest, Type: "invalid_request_error", message: message}
}

type inlineVideoPart struct {
	path string
	url  string
}

// inlineVideoParts lists input_video parts that carry a data: URL. Parts with a
// remote URL are not ours to handle and are left to existing routing.
func inlineVideoParts(body []byte) []inlineVideoPart {
	if !bytes.Contains(body, inputVideoMarkerBytes) && !bytes.Contains(body, unicodeASCIIEscapeMarkerBytes) {
		return nil
	}
	var parts []inlineVideoPart
	for i, m := range ojson.GetBytesNoCopy(body, "input").Array() {
		if !m.IsObject() || !m.Get("content").IsArray() {
			continue
		}
		for j, p := range m.Get("content").Array() {
			if !p.IsObject() || p.Get("type").String() != "input_video" {
				continue
			}
			url := p.Get("video_url")
			if url.Type != ojson.String || len(url.Str) < 5 || !strings.EqualFold(url.Str[:5], "data:") {
				continue
			}
			parts = append(parts, inlineVideoPart{path: fmt.Sprintf("input.%d.content.%d", i, j), url: url.Str})
		}
	}
	return parts
}

// HasInlineVideo reports whether a Responses body carries an input_video part
// with an inline data: URL.
func HasInlineVideo(body []byte) bool {
	return len(inlineVideoParts(body)) > 0
}

// StageInlineVideo decodes the single inline Base64 MP4 in body into the store
// and returns an equivalent input_video_reference request for server-side
// video_read. The caller must invoke release when the request ends.
func (s *Store) StageInlineVideo(owner OwnerHash, hasOwner bool, body []byte) (rewritten []byte, release func(), err error) {
	parts := inlineVideoParts(body)
	if len(parts) != 1 {
		return nil, nil, badInlineVideo("exactly one inline input_video is supported per request")
	}
	if s == nil {
		return nil, nil, InlineVideoError{Status: http.StatusServiceUnavailable, Type: "server_error", message: "Temporary video storage is unavailable"}
	}
	if !hasOwner {
		return nil, nil, InlineVideoError{Status: http.StatusUnauthorized, Type: "authentication_error", message: "Authenticated caller identity is required"}
	}
	payload, err := inlineVideoPayload(parts[0].url)
	if err != nil {
		return nil, nil, err
	}

	// DecodedLen is an upper bound. Check it before reserving or allocating.
	reserved := int64(base64.StdEncoding.DecodedLen(len(payload)))
	if reserved > s.maxFile+3 {
		return nil, nil, InlineVideoError{Status: http.StatusRequestEntityTooLarge, Type: "invalid_request_error", message: "video exceeds the maximum size of " + formatMiB(s.maxFile)}
	}
	switch s.reserve(owner, reserved) {
	case reserveOK:
	case reserveOwnerLimit:
		return nil, nil, InlineVideoError{Status: http.StatusTooManyRequests, Type: "rate_limit_error", message: "Too much temporary video storage in use by this caller; delete files or retry later"}
	default:
		return nil, nil, InlineVideoError{Status: http.StatusServiceUnavailable, Type: "server_error", message: "Temporary video storage is full; retry later"}
	}
	committed := false
	defer func() {
		if !committed {
			s.release(owner, reserved)
		}
	}()

	data := make([]byte, reserved)
	n, errDecode := io.ReadFull(base64.NewDecoder(base64.StdEncoding, strings.NewReader(payload)), data)
	if errDecode != nil && !errors.Is(errDecode, io.ErrUnexpectedEOF) {
		return nil, nil, badInlineVideo("video_url is not valid Base64")
	}
	// ReadFull cannot tell padding or skipped newlines from a truncated stream,
	// so check the length that the alphabet characters imply.
	if want, ok := decodedInlineLen(payload); !ok || int64(n) != want {
		return nil, nil, badInlineVideo("video_url is not valid Base64")
	}
	data = data[:n]
	if int64(n) > s.maxFile {
		return nil, nil, InlineVideoError{Status: http.StatusRequestEntityTooLarge, Type: "invalid_request_error", message: "video exceeds the maximum size of " + formatMiB(s.maxFile)}
	}
	if errMP4 := ValidateMP4(data); errMP4 != nil {
		return nil, nil, badInlineVideo("video_url must contain an MP4 video: " + errMP4.Error())
	}

	id, _, ok := s.commit(owner, data, defaultFilename, reserved)
	if !ok {
		return nil, nil, InlineVideoError{Status: http.StatusServiceUnavailable, Type: "server_error", message: "Temporary video storage is full; retry later"}
	}
	committed = true
	release = sync.OnceFunc(func() {
		s.mu.Lock()
		s.removeLocked(id)
		s.mu.Unlock()
	})
	rewritten, err = rewriteInlineVideo(body, parts[0].path, id)
	if err != nil {
		release()
		return nil, nil, err
	}
	return rewritten, release, nil
}

func inlineVideoPayload(url string) (string, error) {
	comma := strings.IndexByte(url[:min(len(url), maxInlineDataURLHeader)], ',')
	if comma < 0 {
		return "", badInlineVideo("video_url must be a data:video/mp4;base64 URL")
	}
	header := strings.ToLower(url[len("data:"):comma])
	media, _, _ := strings.Cut(header, ";")
	if strings.TrimSpace(media) != inlineVideoMIME || !strings.HasSuffix(header, ";base64") {
		return "", badInlineVideo("video_url must be a data:video/mp4;base64 URL")
	}
	payload := strings.TrimSpace(url[comma+1:])
	if payload == "" {
		return "", badInlineVideo("video_url contains no video data")
	}
	return payload, nil
}

func decodedInlineLen(payload string) (int64, bool) {
	chars := len(payload) - strings.Count(payload, "\n") - strings.Count(payload, "\r") - strings.Count(payload, "=")
	return int64(chars) * 6 / 8, chars%4 != 1
}

func rewriteInlineVideo(body []byte, path, id string) ([]byte, error) {
	// Replace the large part first so later edits copy a small document.
	doc := ojson.NewDoc(body)
	if err := doc.Set(path, map[string]string{
		"type":      "input_video_reference",
		"execution": "server",
		"file_id":   id,
	}); err != nil {
		return nil, fmt.Errorf("rewrite inline video: %w", err)
	}
	// Clients of the inline form need not know about the video_read tool.
	if tools := doc.Get("tools"); !tools.Exists() || tools.Type == ojson.Null || (tools.IsArray() && len(tools.Array()) == 0) {
		if err := doc.SetRaw("tools", `[{"type":"video_read","execution":"server"}]`); err != nil {
			return nil, fmt.Errorf("rewrite inline video tools: %w", err)
		}
	}
	// "auto" is the default choice; the hosted reader rejects an explicit one.
	if choice := doc.Get("tool_choice"); choice.Exists() && (choice.Type == ojson.Null || choice.String() == "auto") {
		if err := doc.Delete("tool_choice"); err != nil {
			return nil, fmt.Errorf("rewrite inline video tool_choice: %w", err)
		}
	}
	return doc.Bytes(), nil
}

// Files returns the number of live or leased staged files.
func (s *Store) Files() int {
	if s == nil {
		return 0
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.files) + s.retained
}
