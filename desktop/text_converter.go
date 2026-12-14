package main

import (
	"context"
	"encoding/binary"
	"errors"
	"io"
	"os/exec"
	"path/filepath"
	"runtime"
	"time"
)

// One helper per active Mac job, started when the recording stops. Its stdin
// and stdout carry only length-prefixed UTF-8. Disk never holds protocol text.
type textConverter struct {
	cmd *exec.Cmd
	in  io.WriteCloser
	out io.ReadCloser
}

func (o *options) startTextConverter(ctx context.Context, resources string) error {
	if runtime.GOOS != "darwin" || !o.convertTraditional || o.language != "zh-TW" {
		return nil
	}
	cmd := exec.CommandContext(ctx, filepath.Join(resources, "text-convert"))
	in, err := cmd.StdinPipe()
	if err != nil {
		return err
	}
	out, err := cmd.StdoutPipe()
	if err != nil {
		in.Close()
		return err
	}
	if err = cmd.Start(); err != nil {
		in.Close()
		out.Close()
		return err
	}
	o.converter = &textConverter{cmd, in, out}
	return nil
}
func (c *textConverter) close() {
	if c == nil {
		return
	}
	c.in.Close()
	// EOF normally releases the VM. Also bound teardown if the helper is stuck.
	timer := time.AfterFunc(2*time.Second, func() { c.cmd.Process.Kill() })
	c.cmd.Wait()
	timer.Stop()
	c.out.Close()
}
func (o options) convertOutput(text string) (string, error) {
	if runtime.GOOS != "darwin" || !o.convertTraditional || o.language != "zh-TW" || text == "" {
		return text, nil
	}
	const maxText = 32 << 20
	c := o.converter
	if c == nil || len(text) > maxText {
		return "", errors.New("text_conversion_unavailable")
	}
	timer := time.AfterFunc(30*time.Second, func() { c.cmd.Process.Kill() })
	defer timer.Stop()
	var h [4]byte
	binary.BigEndian.PutUint32(h[:], uint32(len(text)))
	if _, err := c.in.Write(h[:]); err != nil {
		return "", errors.New("text_conversion_failed")
	}
	if _, err := io.WriteString(c.in, text); err != nil {
		return "", errors.New("text_conversion_failed")
	}
	if _, err := io.ReadFull(c.out, h[:]); err != nil {
		return "", errors.New("text_conversion_failed")
	}
	size := binary.BigEndian.Uint32(h[:])
	if size > maxText {
		return "", errors.New("text_conversion_protocol")
	}
	data := make([]byte, size)
	if _, err := io.ReadFull(c.out, data); err != nil {
		return "", errors.New("text_conversion_failed")
	}
	return string(data), nil
}
