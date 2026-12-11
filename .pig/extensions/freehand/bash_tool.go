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
		Description: "Run a bash command (bash -lc) in the working directory. Returns combined stdout+stderr and the " +
			"exit code; the process group is killed after timeout_s seconds (default 120). For a job that " +
			"should keep running, start it detached and log to a file: nohup CMD > LOG 2>&1 &  then read LOG later.",
		Parameters: sdk.Schema{
			"type": "object",
			"properties": map[string]any{
				"command":   map[string]any{"type": "string"},
				"timeout_s": map[string]any{"type": "integer", "description": "seconds before the command is killed"},
				"lang": map[string]any{"type": "string", "description": "optional language of the output for syntax highlighting " +
					"(for example go, json or diff); inferred from the command when omitted"},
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
	live := beginLiveTail(ctx.ToolCallID())
	defer endLiveTail(ctx.ToolCallID())
	output, code, killed, seconds := runBashCommandTailing(ctx.Cwd(), command, timeout, ctx.Done(), live)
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
	// tail receives every chunk once, even after the buffer is full, so the
	// transcript can show a running command's recent output.
	tail *liveTail
}

func (b *cappedBuffer) Write(data []byte) (int, error) {
	b.appendData(data)
	return len(data), nil
}

// ReadFrom keeps io.Copy from writing straight into the embedded buffer and
// bypassing Write: os/exec copies a command's output through ReadFrom when the
// writer has one, which would skip both the tail and the size limit.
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

// appendData feeds the tail every chunk, then keeps what the size limit allows.
func (b *cappedBuffer) appendData(data []byte) {
	if b.tail != nil {
		_, _ = b.tail.Write(data)
	}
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
	return runBashCommandTailing(cwd, command, timeout, cancel, nil)
}

// runBashCommandTailing is runBashCommand with a live tail other code can read
// while the process runs. A nil tail disables it.
func runBashCommandTailing(cwd, command string, timeout time.Duration, cancel <-chan struct{}, tail *liveTail) (string, int, bool, float64) {
	started := time.Now()
	output := &cappedBuffer{limit: maxCollectChars, tail: tail}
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
