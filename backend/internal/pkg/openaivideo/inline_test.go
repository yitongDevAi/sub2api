package openaivideo

import (
	"encoding/base64"
	"errors"
	"net/http"
	"strings"
	"testing"

	"github.com/MoeForge/moego/ojson"
)

func inlineTestMP4() []byte {
	hdlr := mp4TestBox("hdlr", make([]byte, 8), []byte("vide"), make([]byte, 13))
	return append(append(mp4TestBox("ftyp", []byte("isom\x00\x00\x02\x00isom")),
		mp4TestBox("moov", mp4TestBox("trak", mp4TestBox("mdia", hdlr)))...), mp4TestBox("mdat", make([]byte, 100))...)
}

func inlineTestBody(url, extra string) []byte {
	return []byte(`{"model":"gpt-6.3-astra","input":[{"role":"user","content":[{"type":"input_video","video_url":"` + url + `"},{"type":"input_text","text":"What?"}]}]` + extra + `}`)
}

func inlineTestOwner(t *testing.T) OwnerHash {
	t.Helper()
	owner, ok := DeriveOwnerHash(1, 1, "secret")
	if !ok {
		t.Fatal("owner")
	}
	return owner
}

func TestStageInlineVideoRewritesToReference(t *testing.T) {
	mp4 := inlineTestMP4()
	encoded := base64.StdEncoding.EncodeToString(mp4)
	owner := inlineTestOwner(t)
	for name, body := range map[string][]byte{
		"plain":           inlineTestBody("data:video/mp4;base64,"+encoded, ""),
		"escaped slashes": inlineTestBody(`data:video\/mp4;base64,`+strings.ReplaceAll(encoded, "/", `\/`), `,"tools":[]`),
		"wrapped lines":   inlineTestBody("data:video/mp4;base64,"+encoded[:76]+`\r\n`+encoded[76:], `,"tool_choice":"auto"`),
		"explicit tool":   inlineTestBody("DATA:Video/MP4;codecs=avc1;base64,"+encoded, `,"tools":[{"type":"video_read","execution":"server"}]`),
	} {
		t.Run(name, func(t *testing.T) {
			store := NewStore()
			out, release, err := store.StageInlineVideo(owner, true, body)
			if err != nil {
				t.Fatal(err)
			}
			id, matched, errRef := Reference(out)
			if !matched || errRef != nil {
				t.Fatalf("rewritten request rejected: %v %v", matched, errRef)
			}
			data, unlock, ok := store.Acquire(owner, true, id)
			if !ok || string(data) != string(mp4) {
				t.Fatal("staged bytes differ from the source video")
			}
			if ojson.GetBytes(out, "input.0.content.1.text").String() != "What?" || strings.Contains(string(out), "base64") {
				t.Fatalf("unexpected body %s", out)
			}
			release()
			unlock()
			if store.HasFile(owner, true, id) || store.used != 0 {
				t.Fatalf("staged file not released, used=%d", store.used)
			}
		})
	}
}

func TestStageInlineVideoRejects(t *testing.T) {
	encoded := base64.StdEncoding.EncodeToString(inlineTestMP4())
	valid := "data:video/mp4;base64," + encoded
	two := []byte(`{"input":[{"role":"user","content":[{"type":"input_video","video_url":"` + valid + `"},{"type":"input_video","video_url":"` + valid + `"}]}]}`)
	for _, tc := range []struct {
		name   string
		body   []byte
		status int
	}{
		{"two videos", two, http.StatusBadRequest},
		{"not Base64", inlineTestBody("data:video/mp4;base64,@@@@", ""), http.StatusBadRequest},
		{"truncated", inlineTestBody(valid[:len(valid)-6], ""), http.StatusBadRequest},
		{"other type", inlineTestBody("data:video/webm;base64,"+encoded, ""), http.StatusBadRequest},
		{"no payload", inlineTestBody("data:video/mp4;base64,", ""), http.StatusBadRequest},
		{"too large", inlineTestBody("data:video/mp4;base64,"+strings.Repeat("AAAA", 400), ""), http.StatusRequestEntityTooLarge},
	} {
		t.Run(tc.name, func(t *testing.T) {
			store := NewStore()
			store.maxFile = 1000
			_, _, err := store.StageInlineVideo(inlineTestOwner(t), true, tc.body)
			inlineErr, ok := errors.AsType[InlineVideoError](err)
			if !ok || inlineErr.Status != tc.status || store.used != 0 || store.pending != 0 {
				t.Fatalf("got %v, used=%d pending=%d", err, store.used, store.pending)
			}
		})
	}
}

func TestHasInlineVideoIgnoresOtherParts(t *testing.T) {
	for _, body := range []string{
		`{"input":[{"role":"user","content":[{"type":"input_video","video_url":"https://example.invalid/a.mp4"}]}]}`,
		`{"input":[{"role":"user","content":[{"type":"input_text","text":"input_video data:video/mp4;base64,AAAA"}]}]}`,
		`{"input":"input_video"}`,
	} {
		if HasInlineVideo([]byte(body)) {
			t.Fatalf("matched %s", body)
		}
	}
}
