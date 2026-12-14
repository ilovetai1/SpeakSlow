package main

import (
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"time"
)

const mediaReadTimeout = 30 * time.Second

// One process owns Core Audio / AVFoundation decoding. Its bounded stdout
// pipe supplies backpressure while Go waits for a Speech acknowledgement.
type mediaDecoder struct {
	ctx       context.Context
	stop      context.CancelFunc
	pipe      *os.File
	input     *os.File
	before    os.FileInfo
	exited    chan struct{}
	exitErr   error
	readBytes int64
}

func startMediaDecoder(ctx context.Context, resources string, file *os.File, args ...string) (*mediaDecoder, error) {
	before, err := file.Stat()
	if err != nil {
		return nil, err
	}
	pipe, writer, err := os.Pipe()
	if err != nil {
		return nil, err
	}
	child, stop := context.WithCancel(ctx)
	cmd := exec.CommandContext(child, filepath.Join(resources, "media-pcm"), args...)
	cmd.ExtraFiles = []*os.File{file}
	cmd.Stdout = writer
	err = cmd.Start()
	writer.Close()
	if err != nil {
		stop()
		pipe.Close()
		return nil, errors.New("audio_conversion_failed")
	}
	d := &mediaDecoder{ctx: ctx, stop: stop, pipe: pipe, input: file, before: before, exited: make(chan struct{})}
	go func() {
		d.exitErr = cmd.Wait()
		close(d.exited)
	}()
	return d, nil
}

func (d *mediaDecoder) close() {
	d.stop()
	d.pipe.Close()
	<-d.exited
}

func (d *mediaDecoder) Read(buf []byte) (int, error) {
	if err := d.ctx.Err(); err != nil {
		return 0, err
	}
	deadline := time.Now().Add(mediaReadTimeout)
	if err := d.pipe.SetReadDeadline(deadline); err != nil {
		return 0, err
	}
	n, err := io.ReadFull(d.pipe, buf)
	d.readBytes += int64(n)
	if err == nil {
		return n, nil
	}
	if d.ctx.Err() != nil {
		return 0, d.ctx.Err()
	}
	// Preserve only complete samples on a broken stream. Track the absolute
	// position because an io.Reader caller can supply odd-sized buffers.
	endAligned := d.readBytes%2 == 0
	if !endAligned && n > 0 {
		n--
	}
	if errors.Is(err, os.ErrDeadlineExceeded) {
		return n, errors.New("media_decode_timeout")
	}
	if err != io.EOF && err != io.ErrUnexpectedEOF {
		return n, errors.New("audio_conversion_failed")
	}
	// EOF is successful only if the decoder also completed and the open
	// source still has the same length and modification time.
	timer := time.NewTimer(time.Until(deadline))
	defer timer.Stop()
	select {
	case <-d.ctx.Done():
		return 0, d.ctx.Err()
	case <-timer.C:
		return n, errors.New("media_decode_timeout")
	case <-d.exited:
	}
	if d.exitErr != nil {
		return n, decoderFailure(d.exitErr)
	}
	if !endAligned {
		return n, errors.New("audio_format")
	}
	after, err := d.input.Stat()
	if err != nil {
		return n, err
	}
	if after.Size() != d.before.Size() || !after.ModTime().Equal(d.before.ModTime()) {
		return n, errors.New("media_source_changed")
	}
	return n, io.EOF
}

func decoderFailure(err error) error {
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		switch exit.ExitCode() {
		case 5:
			return errors.New("subtitle_timing")
		case 6:
			return errors.New("audio_too_long")
		}
	}
	return errors.New("audio_conversion_failed")
}
