package openaivideo

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/MoeForge/moego/ojson"
)

func pcmTestClip(samples int) []byte {
	wav := make([]byte, 44+samples*2)
	le := binary.LittleEndian
	copy(wav, "RIFF")
	le.PutUint32(wav[4:], uint32(len(wav)-8))
	copy(wav[8:], "WAVEfmt ")
	le.PutUint32(wav[16:], 16)
	le.PutUint16(wav[20:], 1)
	le.PutUint16(wav[22:], 1)
	le.PutUint32(wav[24:], 24000)
	le.PutUint32(wav[28:], 48000)
	le.PutUint16(wav[32:], 2)
	le.PutUint16(wav[34:], 16)
	copy(wav[36:], "data")
	le.PutUint32(wav[40:], uint32(samples*2))
	for i := range samples {
		le.PutUint16(wav[44+2*i:], uint16(i%1000))
	}
	return wav
}

func testAudioBlock(mime, data string) string {
	return fmt.Sprintf(`{"type":"audio","mimeType":%q,"data":%q}`, mime, data)
}

func audioMCPTransport(t *testing.T, blocks string) *fakeTransport {
	t.Helper()
	return audioMCPResultTransport(t, `{"content":[`+blocks+`]}`)
}

func audioMCPResultTransport(t *testing.T, result string) *fakeTransport {
	t.Helper()
	mcp := mcpHandler(t, func() *http.Response {
		return response(http.StatusOK, "application/json", `{"jsonrpc":"2.0","id":1,"result":`+result+`}`)
	})
	return &fakeTransport{handle: func(r recordedRequest, n int) *http.Response {
		switch r.URL {
		case filesURL:
			return response(http.StatusOK, "application/json", `{"file_id":"file_abc","upload_url":"`+signedUploadURL+`"}`)
		case signedUploadURL:
			return response(http.StatusCreated, "", "")
		case filesURL + "/file_abc/uploaded":
			return response(http.StatusOK, "application/json", `{"status":"success","download_url":"https://example.invalid/video"}`)
		default:
			return mcp(r, n)
		}
	}}
}

var audioCallBody = strings.Replace(callBody, `\"fps\":2`, `\"fps\":2,\"include_audio\":true`, 1)

func TestAudioOptInRemoteReplay(t *testing.T) {
	wav := base64.StdEncoding.EncodeToString(pcmTestClip(12000))
	for _, enabled := range []bool{false, true} {
		t.Run(fmt.Sprintf("audio-%t", enabled), func(t *testing.T) {
			tr := audioMCPTransport(t, testAudioBlock("audio/wav", wav)+","+imageBlocks(2))
			store := NewStore()
			lease := store.NewWorkingLease()
			defer lease.ReleaseAll()
			ctx := WithWorkingLease(WithFile(t.Context(), "file-control", []byte("control")), lease)
			ctx = WithAudio(WithAudio(ctx, true), enabled)
			moderated := 0
			ctx = WithFrameModerator(ctx, func(_ context.Context, frames []string) error {
				moderated++
				if len(frames) != 2 || !strings.HasPrefix(frames[0], "data:image/jpeg;") || !strings.HasPrefix(frames[1], "data:image/jpeg;") {
					t.Fatal("moderator must receive every image and no audio")
				}
				return nil
			})
			call := callBody
			if enabled {
				call = audioCallBody
			}
			turns := 0
			out, err := runVideoFixture(ctx, []byte(requestBody), newRemote(tr), func(body []byte) ([]byte, error) {
				turns++
				doc := ojson.ParseBytes(body)
				if strings.Contains(doc.Get("tools.0.description").String(), "frames only") == enabled {
					t.Fatal("wrong reader description")
				}
				if turns == 1 {
					return []byte(call), nil
				}
				if moderated != turns-1 {
					t.Fatal("media sent before moderation")
				}
				for n := 1; n < turns; n++ {
					msg := doc.Get(fmt.Sprintf("input.%d", 3*n))
					if msg.Get("role").String() != "user" || msg.Get("content.0.type").String() != "input_image" ||
						msg.Get("content.1.type").String() != "input_image" {
						t.Fatal("missing replayed frames")
					}
					if enabled {
						if msg.Get("content.2.type").String() != "input_audio" || msg.Get("content.2.audio_url").String() != audioURLPrefix+wav ||
							msg.Get("content.2.format").Exists() {
							t.Fatal("audio was absent or altered")
						}
					} else if msg.Get("content.2").Exists() {
						t.Fatal("unexpected audio in frames-only mode")
					}
				}
				if turns == 2 {
					next := strings.NewReplacer("call_1", "call_2", `"start\":0`, `"start\":6`, `"end\":6`, `"end\":12`).Replace(call)
					return []byte(next), nil
				}
				return []byte(answerBody), nil
			})
			if err != nil {
				t.Fatal(err)
			}
			if turns != 3 || moderated != 2 || bytes.Contains(out, []byte("base64")) {
				t.Fatal("unexpected output or turn count")
			}
			wanted := `["frames"]`
			if enabled {
				wanted = `["frames","audio"]`
			}
			seen := 0
			for _, req := range tr.all() {
				if ojson.Get(req.Body, "method").String() == "tools/call" {
					args := ojson.Get(req.Body, "params.arguments")
					if args.Get("modalities").Raw != wanted || args.Get("start").Int() != int64(seen*6) || args.Get("end").Int() != int64((seen+1)*6) {
						t.Fatal("wrong MCP request")
					}
					seen++
				}
			}
			doc := ojson.ParseBytes(out)
			if seen != 2 || doc.Get("output.1.modalities").Raw != wanted || doc.Get("output.1.audio").Exists() != enabled || doc.Get("usage.total_tokens").Int() != 131 {
				t.Fatal("wrong synthesized read or billing")
			}
			if enabled && (doc.Get("output.1.audio.start_seconds").Float() != 6 || doc.Get("output.1.audio.end_seconds").Float() != 6.5) {
				t.Fatal("actual soundtrack interval was not reported")
			}
			if enabled && store.WorkingUsed() < int64(2*len(wav)) {
				t.Fatal("audio not charged to working lease")
			}
			lease.ReleaseAll()
			if store.WorkingUsed() != 0 {
				t.Fatal("working lease did not drain")
			}
		})
	}
}

// Unusable sound must never reach the model, but must not cost the caller the frames.
func TestAudioFallsBackToFramesWhenUnusable(t *testing.T) {
	wav := base64.StdEncoding.EncodeToString(pcmTestClip(2400))
	valid := testAudioBlock("audio/wav", wav)
	silent := pcmTestClip(2400)
	clear(silent[44:])
	for _, tc := range []struct {
		name, extra string
		want        error
	}{
		{"absent", "", ErrAudioUnavailable},
		{"silent", "," + testAudioBlock("audio/wav", base64.StdEncoding.EncodeToString(silent)), ErrAudioSilent},
		{"duplicate", "," + valid + "," + valid, errAudioInvalid},
		{"wrong MIME", "," + testAudioBlock("video/mp4", wav), errAudioInvalid},
		{"corrupt base64", "," + testAudioBlock("audio/wav", "@@=="), errAudioInvalid},
		{"not wave", "," + testAudioBlock("audio/wav", "YWJj"), errAudioInvalid},
		{"remote URL", "," + testAudioBlock("audio/wav", "https://example.invalid/x"), errAudioInvalid},
		{"oversize", "," + testAudioBlock("audio/wav", strings.Repeat("Q", maxAudioClipBytes)), errAudioBudget},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tr := audioMCPTransport(t, imageBlocks(1)+tc.extra)
			store := NewStore()
			lease := store.NewWorkingLease()
			defer lease.ReleaseAll()
			ctx := WithWorkingLease(WithAudio(t.Context(), true), lease)
			got, err := newRemote(tr).View(ctx, "sediment://file_abc", 0, 1, 1)
			if err != nil || len(got) != 1 || !strings.HasPrefix(got[0], "data:image/") || store.WorkingUsed() != int64(len(got[0])) {
				t.Fatalf("wanted one frame and no retained audio, got %d items, %v, %d bytes", len(got), err, store.WorkingUsed())
			}
			content := ojson.Parse(`{"content":[` + imageBlocks(1) + tc.extra + `]}`).Get("content")
			if _, err := audioBlock(content, maxAudioClipBytes, 1, nil); !errors.Is(err, tc.want) {
				t.Fatalf("audioBlock error = %v, want %v", err, tc.want)
			}
		})
	}
}

func TestAudioPCMValidation(t *testing.T) {
	t.Run("quiet nonzero sample at end", func(t *testing.T) {
		clip := pcmTestClip(2400)
		clear(clip[44:])
		clip[len(clip)-2] = 1
		if _, err := checkedWAVDuration(base64.StdEncoding.EncodeToString(clip), maxAudioClipBytes, 1); err != nil {
			t.Fatal(err)
		}
	})
	t.Run("streamed WAV", func(t *testing.T) {
		clip := pcmTestClip(2400)
		binary.LittleEndian.PutUint32(clip[4:], 0xffffffff)
		binary.LittleEndian.PutUint32(clip[40:], 0xffffffff)
		if seconds, err := checkedWAVDuration(base64.StdEncoding.EncodeToString(clip), maxAudioClipBytes, 1); err != nil || seconds != 0.1 {
			t.Fatalf("duration %g: %v", seconds, err)
		}
	})
	for name, change := range map[string]func([]byte){
		"bad RIFF":        func(p []byte) { p[0] = 0 },
		"wrong size":      func(p []byte) { p[4]++ },
		"not PCM":         func(p []byte) { p[20] = 3 },
		"missing format":  func(p []byte) { p[12] = 0 },
		"misaligned":      func(p []byte) { p[32] = 3 },
		"invalid rate":    func(p []byte) { p[24] = 0 },
		"truncated chunk": func(p []byte) { p[40]++ },
		"invalid width":   func(p []byte) { p[34] = 8 },
	} {
		t.Run(name, func(t *testing.T) {
			clip := pcmTestClip(2400)
			change(clip)
			if _, err := checkedWAVDuration(base64.StdEncoding.EncodeToString(clip), maxAudioClipBytes, 1); !errors.Is(err, errAudioInvalid) {
				t.Fatalf("bad PCM accepted: %v", err)
			}
		})
	}
	for _, samples := range []int{0, 599, 48000} {
		if _, err := checkedWAVDuration(base64.StdEncoding.EncodeToString(pcmTestClip(samples)), maxAudioClipBytes, 1); !errors.Is(err, errAudioInvalid) {
			t.Fatalf("invalid duration: %v", err)
		}
	}
}

func TestAudioWindowAndRemainingBudget(t *testing.T) {
	wav := base64.StdEncoding.EncodeToString(pcmTestClip(2400))
	tr := audioMCPTransport(t, imageBlocks(1)+","+testAudioBlock("audio/wav", wav))
	r := newRemote(tr)
	ctx := WithAudio(t.Context(), true)
	for _, end := range []float64{0, maxAudioWindowSeconds + 1} {
		if _, err := r.View(ctx, "sediment://file_abc", 0, end, 0.01); !errors.Is(err, errAudioWindow) {
			t.Fatalf("window %g: %v", end, err)
		}
	}
	if len(tr.all()) != 0 {
		t.Fatal("invalid window reached network")
	}
	exact := len(wav) + len(audioURLPrefix)
	if _, err := r.View(context.WithValue(ctx, audioBudgetKey{}, 0), "sediment://file_abc", 0, 1, 1); !errors.Is(err, errAudioBudget) {
		t.Fatalf("did not enforce exhausted budget: %v", err)
	}
	for n, want := range map[int]int{exact - 1: 1, exact: 2} {
		got, err := r.View(context.WithValue(ctx, audioBudgetKey{}, n), "sediment://file_abc", 0, 1, 1)
		if err != nil || len(got) != want {
			t.Fatalf("budget %d returned %d items: %v", n, len(got), err)
		}
	}
}

func TestAudioReplayIntegrity(t *testing.T) {
	wav := base64.StdEncoding.EncodeToString(pcmTestClip(2400))
	for _, field := range []string{"content.1.audio_url", "content.1.file_id", "content.1.type", "role"} {
		t.Run(field, func(t *testing.T) {
			tr := audioMCPTransport(t, imageBlocks(1)+","+testAudioBlock("audio/wav", wav))
			ctx := WithAudio(WithFile(t.Context(), "file-control", []byte("control")), true)
			n := 0
			_, err := Run(ctx, []byte(requestBody), newRemote(tr), func(p []byte, turn *Turn) ([]byte, error) {
				n++
				if n == 1 {
					return []byte(audioCallBody), turn.Prepare(ctx, p)
				}
				doc := ojson.NewDoc(p)
				if err := doc.Set("input.3."+field, "changed"); err != nil {
					t.Fatal(err)
				}
				return []byte(answerBody), turn.Prepare(ctx, doc.Bytes())
			})
			if !errors.As(err, new(TurnError)) || n != 2 {
				t.Fatalf("tampered %s accepted: %v", field, err)
			}
		})
	}
}

type audioViewer struct {
	refuseAudio bool
	asked       []bool
}

func (*audioViewer) Upload(context.Context, []byte, string) (string, error) {
	return "sediment://file_example", nil
}

func (v *audioViewer) View(ctx context.Context, _ string, _, _, _ float64) ([]string, error) {
	v.asked = append(v.asked, audioEnabled(ctx))
	if v.refuseAudio && audioEnabled(ctx) {
		return nil, fmt.Errorf("%w: no audio stream", errVideoViewFailed)
	}
	return []string{"data:image/jpeg;base64,YQ=="}, nil
}

func TestAudioDegradesToFramesAndTellsModel(t *testing.T) {
	longCall := strings.Replace(audioCallBody, `\"end\":6,\"fps\":2`, `\"end\":60,\"fps\":0.1`, 1)
	for _, tc := range []struct {
		name, call, note string
		refuse           bool
		asked            string
	}{
		{"tool refuses audio", audioCallBody, "No usable audio was found", true, "[true false]"},
		{"no audio returned", audioCallBody, "No usable audio was found", false, "[true]"},
		{"window too long", longCall, "Audio was not read for this window", false, "[false]"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			viewer := &audioViewer{refuseAudio: tc.refuse}
			ctx := WithAudio(WithFile(t.Context(), "file-control", []byte("control")), true)
			turns := 0
			out, err := runVideoFixture(ctx, []byte(requestBody), viewer, func(body []byte) ([]byte, error) {
				turns++
				if turns == 1 {
					return []byte(tc.call), nil
				}
				if note := ojson.GetBytes(body, "input.2.output").String(); !strings.Contains(note, tc.note) {
					t.Fatalf("model was not told about missing audio: %q", note)
				}
				return []byte(answerBody), nil
			})
			if err != nil {
				t.Fatal(err)
			}
			if fmt.Sprint(viewer.asked) != tc.asked {
				t.Fatalf("audio requests = %v, want %s", viewer.asked, tc.asked)
			}
			if got := ojson.GetBytes(out, "output.0.modalities").Raw; got != `["frames"]` {
				t.Fatalf("modalities = %s", got)
			}
		})
	}
}

func TestAudioWindowSelection(t *testing.T) {
	ctx := WithAudio(WithFile(t.Context(), "file-control", []byte("control")), true)
	wav := base64.StdEncoding.EncodeToString(pcmTestClip(2400))
	tr := audioMCPTransport(t, imageBlocks(1)+","+testAudioBlock("audio/wav", wav))
	turns := 0
	out, err := runVideoFixture(ctx, []byte(requestBody), newRemote(tr), func(body []byte) ([]byte, error) {
		turns++
		schema := ojson.GetBytes(body, "tools.0.parameters")
		if schema.Get("properties.include_audio.type").String() != "boolean" || schema.Get("required.3").String() != "include_audio" {
			t.Fatal("missing per-window audio selection")
		}
		switch turns {
		case 1:
			return []byte(strings.Replace(audioCallBody, "true", "false", 1)), nil
		case 2:
			if bytes.Contains(body, []byte(audioURLPrefix)) {
				t.Fatal("unexpected audio from a visual-only window")
			}
			return []byte(strings.NewReplacer("call_1", "call_2", `"start\":0`, `"start\":6`, `"end\":6`, `"end\":12`).Replace(audioCallBody)), nil
		default:
			if bytes.Count(body, []byte(audioURLPrefix)) != 1 {
				t.Fatal("expected exactly one audio replay")
			}
			return []byte(answerBody), nil
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	if turns != 3 || ojson.GetBytes(out, "output.0.audio").Exists() || ojson.GetBytes(out, "output.1.audio.start_seconds").Float() != 6 {
		t.Fatal("audio timestamps do not match the selected window")
	}
}

func TestAudioSelectionRespectsAccountPolicy(t *testing.T) {
	for _, tc := range []struct {
		name    string
		enabled bool
		call    string
	}{
		{"disabled", false, audioCallBody},
		{"invalid", true, strings.Replace(audioCallBody, "true", "1", 1)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			viewer := &audioViewer{}
			ctx := WithAudio(WithFile(t.Context(), "file-control", []byte("control")), tc.enabled)
			_, err := runVideoFixture(ctx, []byte(requestBody), viewer, func([]byte) ([]byte, error) { return []byte(tc.call), nil })
			if err == nil || len(viewer.asked) != 0 {
				t.Fatal("invalid audio selection reached media reader")
			}
		})
	}
}

func TestVideoReadJoinedAudioTimeline(t *testing.T) {
	first := pcmTestClip(240000)
	clear(first[44:])
	second := pcmTestClip(240000)
	last := pcmTestClip(120000)
	block := func(b []byte) string { return testAudioBlock("audio/wav", base64.StdEncoding.EncodeToString(b)) }
	content := ojson.Parse("[" + block(first) + "," + block(second) + "," + block(last) + "]")
	store := NewStore()
	lease := store.NewWorkingLease()
	defer lease.ReleaseAll()
	if _, err := audioBlock(content, maxAudioClipBytes, 24, lease); !errors.Is(err, errAudioInvalid) {
		t.Fatalf("window overflow: %v", err)
	}
	if _, err := audioBlock(content, 1024, 25, lease); !errors.Is(err, errAudioBudget) {
		t.Fatalf("audio budget: %v", err)
	}
	if store.WorkingUsed() != 0 {
		t.Fatal("failed joins must release reservations")
	}
	url, err := audioBlock(content, maxAudioClipBytes, 25, lease)
	if err != nil {
		t.Fatal(err)
	}
	if store.WorkingUsed() != int64(len(url)) {
		t.Fatal("expected one retained WAV")
	}
	b, err := base64.StdEncoding.DecodeString(strings.TrimPrefix(url, audioURLPrefix))
	if err != nil {
		t.Fatal(err)
	}
	want := bytes.Join([][]byte{first[44:], second[44:], last[44:]}, nil)
	if !bytes.Equal(b[44:], want) || int(binary.LittleEndian.Uint32(b[4:])) != len(b)-8 || int(binary.LittleEndian.Uint32(b[40:])) != len(want) {
		t.Fatal("invalid PCM timeline or WAV lengths")
	}
}

func TestVideoReadChunkValidation(t *testing.T) {
	wav := pcmTestClip(240000)
	invalid := bytes.Clone(wav)
	invalid[24] = 0
	silent := bytes.Clone(wav)
	clear(silent[44:])
	block := func(b []byte) string { return testAudioBlock("audio/wav", base64.StdEncoding.EncodeToString(b)) }
	for _, tc := range []struct {
		name          string
		first, second []byte
		want          error
	}{
		{"bad rate", wav, invalid, errAudioInvalid},
		{"short middle", pcmTestClip(20000), wav, errAudioInvalid},
		{"truncated", wav, wav[:len(wav)-2], errAudioInvalid},
		{"silent", silent, silent, ErrAudioSilent},
	} {
		t.Run(tc.name, func(t *testing.T) {
			store := NewStore()
			lease := store.NewWorkingLease()
			defer lease.ReleaseAll()
			content := ojson.Parse("[" + block(tc.first) + "," + block(tc.second) + "]")
			if _, err := audioBlock(content, maxAudioClipBytes, 30, lease); !errors.Is(err, tc.want) || store.WorkingUsed() != 0 {
				t.Fatalf("err=%v usage=%d", err, store.WorkingUsed())
			}
		})
	}
}

func TestVideoMovieDuration(t *testing.T) {
	for _, version := range []byte{0, 1} {
		mvhd := make([]byte, 32)
		mvhd[0] = version
		if version == 0 {
			binary.BigEndian.PutUint32(mvhd[12:], 1000)
			binary.BigEndian.PutUint32(mvhd[16:], 25500)
		} else {
			binary.BigEndian.PutUint32(mvhd[20:], 1000)
			binary.BigEndian.PutUint64(mvhd[24:], 25500)
		}
		if got := movieDuration(mp4TestBox("moov", mp4TestBox("mvhd", mvhd))); got != 25.5 {
			t.Fatal(got)
		}
		if got := movieDuration(mp4TestBox("moov", mp4TestBox("mvhd", mvhd[:18]))); got != 0 {
			t.Fatal(got)
		}
	}
}
