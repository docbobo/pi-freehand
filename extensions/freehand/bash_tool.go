package freehand

import (
	"bytes"
	"fmt"
	"io"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	sdk "github.com/MichaelKinsy/PiG/extensions/sdk"
)

const (
	defaultBashTimeout = 120.0
	defaultOutputLimit = 40000
	maxCollectChars    = 8_000_000
)

func bashToolDefinition() sdk.ToolDefinition {
	return sdk.ToolDefinition{
		Name:  "bash",
		Label: "bash",
		Description: "Run a bash command (bash -lc). Commands start in the session's working directory; do not " +
			"prefix them with cd, and pass cwd to run in another directory. Returns combined stdout+stderr and the " +
			"exit code; the process group is killed after timeout_s seconds (default 120). For a job that should " +
			"keep running, start it detached and log to a file: nohup CMD > LOG 2>&1 &  then read LOG later.",
		Parameters: sdk.Schema{
			"type": "object",
			"properties": map[string]any{
				"command": map[string]any{"type": "string"},
				"cwd": map[string]any{"type": "string", "description": "directory to run in, absolute or " +
					"relative to the session's working directory; defaults to that working directory"},
				"timeout_s": map[string]any{"type": "integer", "description": "seconds before the command is killed"},
			},
			"required":             []any{"command"},
			"additionalProperties": false,
		},
		Execute: executeBash,
	}
}

func executeBash(ctx sdk.Context, params map[string]any) (any, error) {
	command := stringValue(params["command"])
	defaults := config(ctx)
	workingDirectory, err := bashWorkingDirectory(ctx.Cwd(), stringValue(params["cwd"]))
	if err != nil {
		return sdk.ToolResult{Content: err.Error(), Details: map[string]any{"exitCode": 1}}, nil
	}
	raw := params["timeout_s"]
	if raw == nil {
		raw = defaults["bash_timeout_s"]
		if raw == nil {
			raw = defaultBashTimeout
		}
	}
	timeoutSeconds, ok := numberValue(raw)
	if !ok || math.IsNaN(timeoutSeconds) || math.IsInf(timeoutSeconds, 0) || timeoutSeconds < 1 || timeoutSeconds > 86400 {
		return sdk.ToolResult{
			Content: fmt.Sprintf("bash: timeout_s must be between 1 and 86400 seconds, got %v; the command was not run", raw),
			Details: map[string]any{"exitCode": 1},
		}, nil
	}
	select {
	case <-ctx.Done():
		return sdk.ToolResult{Content: "[killed before it started]", Details: map[string]any{"exitCode": 1}}, nil
	default:
	}

	timeout := time.Duration(timeoutSeconds * float64(time.Second))
	output, code, killed, seconds := runBashCommand(workingDirectory, command, timeout, ctx.Done())
	limit := defaultOutputLimit
	if value, ok := numberValue(defaults["tool_output_max_chars"]); ok {
		limit = int(value)
	}
	body := strings.TrimSuffix(output, "\n")
	fullPath := ""
	if limit > 0 && len([]rune(body)) > limit {
		directory := filepath.Join(filepath.Dir(transcriptPath(ctx)), "bash-output")
		if os.MkdirAll(directory, 0o755) == nil {
			fullPath = filepath.Join(directory, ctx.ToolCallID()+".txt")
			if os.WriteFile(fullPath, []byte(output), 0o644) != nil {
				fullPath = ""
			}
		}
	}
	shown := strings.TrimSpace(middleTruncate(body, limit, fullPath))
	tail := fmt.Sprintf("[exit %d, %.1fs]", code, seconds)
	if killed {
		tail = fmt.Sprintf("[killed after %ss timeout]", strconv.FormatFloat(timeoutSeconds, 'f', -1, 64))
	}
	text := tail
	if shown != "" {
		text = shown + "\n" + tail
	}
	return sdk.ToolResult{
		Content: text,
		Details: map[string]any{
			"exitCode":        code,
			"wallTimeSeconds": seconds,
			"killed":          killed,
			"fullOutputPath":  fullPath,
		},
	}, nil
}

// bashWorkingDirectory resolves the bash tool's cwd parameter against the
// session's working directory. An empty parameter keeps that directory, so a
// command that stays put needs no cd prefix and no cwd argument; a relative
// one joins it, and a leading ~ expands to the user's home as the shell would.
func bashWorkingDirectory(session, requested string) (string, error) {
	requested = strings.TrimSpace(requested)
	if requested == "" {
		return session, nil
	}
	if requested == "~" || strings.HasPrefix(requested, "~/") {
		home, err := os.UserHomeDir()
		if err != nil {
			return "", fmt.Errorf("bash: cwd %q: %v; the command was not run", requested, err)
		}
		requested = filepath.Join(home, strings.TrimPrefix(requested, "~"))
	}
	directory := requested
	if !filepath.IsAbs(directory) {
		directory = filepath.Join(session, directory)
	}
	info, err := os.Stat(directory)
	if err != nil {
		return "", fmt.Errorf("bash: cwd %q does not exist; the command was not run", requested)
	}
	if !info.IsDir() {
		return "", fmt.Errorf("bash: cwd %q is not a directory; the command was not run", requested)
	}
	return filepath.Clean(directory), nil
}

func middleTruncate(text string, limit int, fullPath string) string {
	runes := []rune(text)
	if limit <= 0 || len(runes) <= limit {
		return text
	}
	head := limit / 2
	tail := limit - head
	removed := len(runes) - head - tail
	where := ""
	if fullPath != "" {
		where = "; full output: " + fullPath
	}
	return string(runes[:head]) + fmt.Sprintf("\n…[%d chars truncated%s]…\n", removed, where) + string(runes[len(runes)-tail:])
}

type cappedBuffer struct {
	bytes.Buffer
	limit int
}

func (b *cappedBuffer) Write(data []byte) (int, error) {
	b.appendData(data)
	return len(data), nil
}

// ReadFrom keeps io.Copy from writing straight into the embedded buffer and
// bypassing Write: os/exec copies a command's output through ReadFrom when the
// writer has one, which would skip the size limit.
func (b *cappedBuffer) ReadFrom(r io.Reader) (int64, error) {
	chunk := make([]byte, 32*1024)
	var total int64
	for {
		n, err := r.Read(chunk)
		if n > 0 {
			total += int64(n)
			b.appendData(chunk[:n])
		}
		if err == io.EOF {
			return total, nil
		}
		if err != nil {
			return total, err
		}
	}
}

// appendData keeps what the size limit allows.
func (b *cappedBuffer) appendData(data []byte) {
	remaining := b.limit - b.Buffer.Len()
	if remaining <= 0 {
		return
	}
	if len(data) > remaining {
		data = data[:remaining]
	}
	_, _ = b.Buffer.Write(data)
}

func runBashCommand(cwd, command string, timeout time.Duration, cancel <-chan struct{}) (string, int, bool, float64) {
	started := time.Now()
	output := &cappedBuffer{limit: maxCollectChars}
	cmd := exec.Command("bash", "-lc", command)
	cmd.Dir = cwd
	cmd.Env = os.Environ()
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Stdout = output
	cmd.Stderr = output
	if err := cmd.Start(); err != nil {
		return fmt.Sprintf("bash: could not start (%v)", err), 1, false, time.Since(started).Seconds()
	}

	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	killed := false
	kill := func() {
		if killed || cmd.Process == nil {
			return
		}
		killed = true
		_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
	}

	select {
	case <-done:
	case <-timer.C:
		kill()
		<-done
	case <-cancel:
		kill()
		<-done
	}

	code := 0
	if cmd.ProcessState != nil {
		code = cmd.ProcessState.ExitCode()
		if code < 0 {
			code = 0
		}
	}
	return output.String(), code, killed, time.Since(started).Seconds()
}
