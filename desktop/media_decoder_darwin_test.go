package main

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"
)

// This exercises the packaged Core Audio helper without a microphone, speech
// model or GUI permission. CI supplies the same resources as the installed app.
func TestPackagedDictationDecoder(t *testing.T) {
	resources := testMediaResources(t)
	work := t.TempDir()
	const frames = 44101
	h := header(frames * 4)
	le.PutUint16(h[22:], 2)
	le.PutUint32(h[24:], 44100)
	le.PutUint32(h[28:], 44100*4)
	le.PutUint16(h[32:], 4)
	samples := make([]byte, frames*4)
	for n := 0; n < frames; n++ {
		left := int16(12000 - (n%97)*240)
		le.PutUint16(samples[n*4:], uint16(left))
		le.PutUint16(samples[n*4+2:], uint16(left/2))
	}
	source := filepath.Join(work, "stereo.wav")
	mustOK(t, os.WriteFile(source, append(h, samples...), 0600))
	reference := filepath.Join(work, "reference.wav")
	mustOK(t, exec.Command("/usr/bin/afconvert", "-f", "WAVE", "-d", "LEI16@16000", "-c", "1", source, reference).Run())
	ref, err := os.Open(reference)
	mustOK(t, err)
	defer ref.Close()
	wantReader, err := wavPCM(ref)
	mustOK(t, err)
	want, err := io.ReadAll(wantReader)
	mustOK(t, err)
	for _, changed := range []bool{false, true} {
		f, err := os.Open(source)
		mustOK(t, err)
		r, closeDecoder, err := pcmInput(context.Background(), resources, f)
		mustOK(t, err)
		if changed {
			st, err := f.Stat()
			mustOK(t, err)
			modified := st.ModTime().Add(2 * time.Second)
			mustOK(t, os.Chtimes(source, modified, modified))
		}
		var got bytes.Buffer
		buf := make([]byte, 3201)
		for err == nil {
			var n int
			n, err = r.Read(buf)
			got.Write(buf[:n])
		}
		closeDecoder()
		mustOK(t, f.Close())
		if changed {
			if err == nil || err.Error() != "media_source_changed" {
				t.Fatal("changed source accepted")
			}
		} else {
			if err != io.EOF {
				t.Fatal("decoder did not finish cleanly", err)
			}
			if got.Len() < 32000 || !bytes.Equal(got.Bytes(), want) {
				t.Fatal("decoded samples differ from Core Audio reference")
			}
		}
	}
}

func testMediaResources(t *testing.T) string {
	t.Helper()
	resources := os.Getenv("SPEAKSLOW_TEST_MEDIA_RESOURCES")
	if resources == "" {
		resources = os.Getenv("SPEAKSLOW_TEST_APP_RESOURCES")
	}
	if resources == "" {
		t.Skip("requires packaged media helper")
	}
	return resources
}

func TestDictationDecoderRejectsExternalMediaReferences(t *testing.T) {
	resources := testMediaResources(t)
	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		w.WriteHeader(http.StatusForbidden)
	}))
	defer server.Close()
	for _, name := range []string{"playlist.m3u8", "playlist.mov"} {
		path := filepath.Join(t.TempDir(), name)
		mustOK(t, os.WriteFile(path, []byte("#EXTM3U\n#EXT-X-TARGETDURATION:3\n#EXTINF:3,\n"+server.URL+"/segment.ts\n#EXT-X-ENDLIST\n"), 0600))
		f, err := os.Open(path)
		mustOK(t, err)
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		_, closeDecoder, err := pcmInput(ctx, resources, f)
		if closeDecoder != nil {
			closeDecoder()
		}
		mustOK(t, f.Close())
		cancel()
		if err == nil || err.Error() != "audio_conversion_failed" || requests.Load() != 0 {
			t.Fatal("expected local rejection of playlist without any media request")
		}
	}
}
