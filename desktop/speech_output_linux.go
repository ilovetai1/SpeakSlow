package main

import (
	"context"
	"os/exec"
	"strings"
)

func speakLocal(ctx context.Context, text string) error {
	cmd := exec.CommandContext(ctx, "espeak-ng", "-v", "cmn", "--stdin")
	cmd.Stdin = strings.NewReader(text)
	return cmd.Run()
}
