package main

import (
	"bytes"
	"context"
	"strings"
	"testing"
)

func TestRunRejectsMissingConfigWithStructuredError(t *testing.T) {
	var stderr bytes.Buffer
	exitCode := run(context.Background(), []string{"--config", "/path/that/does/not/exist"}, func(string) string { return "" }, &stderr)
	if exitCode != 1 {
		t.Fatalf("exit code = %d, want 1", exitCode)
	}
	if !strings.Contains(stderr.String(), `"msg":"configuration failed"`) {
		t.Fatalf("stderr is not a structured startup error: %s", stderr.String())
	}
}

func TestRunHelp(t *testing.T) {
	var stderr bytes.Buffer
	exitCode := run(context.Background(), []string{"--help"}, func(string) string { return "" }, &stderr)
	if exitCode != 0 {
		t.Fatalf("exit code = %d, want 0", exitCode)
	}
	if !strings.Contains(stderr.String(), "--config") && !strings.Contains(stderr.String(), "-config") {
		t.Fatalf("help missing config flag: %s", stderr.String())
	}
}
