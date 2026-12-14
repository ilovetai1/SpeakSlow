package main

import (
	"context"
	"errors"
	"io"
	"os"
	"runtime"
)

type filePresentation struct{ result, preview func(string) }

// The host streams both native WAV and converted input into the same job.
func (s *store) transcribeFile(ctx context.Context, resources, id, path string, display *filePresentation) (result, error) {
	var empty result
	f, e := os.Open(path)
	if e != nil {
		return empty, e
	}
	defer f.Close()
	r, closeInput, e := pcmInput(ctx, resources, f)
	if e != nil {
		return empty, e
	}
	defer closeInput()
	o, e := s.options()
	if e != nil {
		return empty, e
	}
	if display != nil {
		o.present, o.preview = display.result, display.preview
	}
	o.paste = false
	o.fileInput = true
	return s.run(ctx, resources, id, o, func() {}, r)
}

// The decoder inherits the open file and writes only to a bounded pipe.
func pcmInput(ctx context.Context, resources string, f *os.File) (io.Reader, func(), error) {
	r, err := wavPCM(f)
	if err == nil {
		return r, func() {}, nil
	}
	if errors.Is(err, errTruncatedWAV) || runtime.GOOS != "darwin" {
		return nil, nil, err
	}
	return convertedPCM(ctx, resources, f)
}

func convertedPCM(ctx context.Context, resources string, f *os.File) (io.Reader, func(), error) {
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		return nil, nil, err
	}
	d, err := startMediaDecoder(ctx, resources, f, "--dictation-pcm", "v1")
	if err != nil {
		return nil, nil, err
	}
	var header [4]byte
	n, err := d.Read(header[:])
	if err != nil || n != len(header) || string(header[:]) != "PCM1" {
		d.close()
		if err == nil || err == io.EOF {
			err = errors.New("audio_conversion_failed")
		}
		return nil, nil, err
	}
	return d, d.close, nil
}
