package main

import (
	"context"
	"os/exec"
	"strings"
	"syscall"
)

func hideHelper(cmd *exec.Cmd) { cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true} }
func speakLocal(ctx context.Context, text string) error {
	const command = `[Console]::InputEncoding=[Text.UTF8Encoding]::new($false); Add-Type -AssemblyName System.Speech; $s=[System.Speech.Synthesis.SpeechSynthesizer]::new(); try { $s.Speak([Console]::In.ReadToEnd()) } finally { $s.Dispose() }`
	cmd := exec.CommandContext(ctx, "powershell.exe", "-NoProfile", "-NonInteractive", "-Command", command)
	hideHelper(cmd)
	cmd.Stdin = strings.NewReader(text)
	return cmd.Run()
}
