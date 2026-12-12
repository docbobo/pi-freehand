package freehand

import (
	"bytes"
	wire "example.com/freehand-transcript"
	"fmt"
	"io"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	sdk "github.com/Pi-in-Go/PiG/extensions/sdk"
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
		Description: "Run a bash command (bash -lc). Commands start in the session's working directory; pass cwd " +
			"to run in another directory, or a leading `cd DIR &&` or `cd DIR;` is used as the working directory for the rest. " +
			"Returns combined stdout+stderr and the exit code; the process group is killed after timeout_s seconds " +
			"(default 120). For a job that should keep running, start it detached and log to a file: nohup CMD > " +
			"LOG 2>&1 &  then read LOG later.",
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
	workingDirectory, command, previousDirectory, err := resolveBashInvocation(ctx.Cwd(), stringValue(params["cwd"]), command)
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
	output, code, killed, seconds := runBashCommandWithUpdates(workingDirectory, command, previousDirectory, timeout, ctx.Done(), func(tail string) {
		// The UI draws the tail under the running command. A host with no
		// listener still accepts the update; an error means the run is
		// already over, so there is nothing left to show.
		_ = ctx.OnUpdate(sdk.ToolResult{Content: tail})
	})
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
// The directory must exist: a command is not started in a directory bash could
// not have entered either.
func bashWorkingDirectory(session, requested string) (string, error) {
	requested = strings.TrimSpace(requested)
	if requested == "" {
		return session, nil
	}
	directory, err := cwdPath(session, requested)
	if err != nil {
		return "", err
	}
	info, err := os.Stat(directory)
	if err != nil {
		return "", fmt.Errorf("bash: cwd %q does not exist; the command was not run", requested)
	}
	if !info.IsDir() {
		return "", fmt.Errorf("bash: cwd %q is not a directory; the command was not run", requested)
	}
	return directory, nil
}

// cwdPath joins a requested directory onto the session's and expands a leading
// ~, without looking at the filesystem. bashWorkingDirectory stats the result
// before a command runs; the thread display uses it only to compare paths, so
// it must stay cheap enough to call on every frame.
func cwdPath(session, requested string) (string, error) {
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
	return filepath.Clean(directory), nil
}

// resolveBashInvocation settles where a command runs and what it runs. A
// leading "cd DIR &&" or "cd DIR;" is applied as the cwd instead of being run
// by the shell; previous is the directory it left, so the shell sees the same
// OLDPWD a real cd would have set. If the directory does not resolve, the
// command is left untouched so bash reports the failure as it normally would.
func resolveBashInvocation(session, requested, command string) (directory, rewritten, previous string, err error) {
	directory, err = bashWorkingDirectory(session, requested)
	if err != nil {
		return "", command, "", err
	}
	rewritten = command
	if target, rest, ok := wire.SplitCdPrefix(command); ok {
		if resolved, err := bashWorkingDirectory(directory, target); err == nil {
			previous, directory, rewritten = directory, resolved, rest
		}
	}
	return directory, rewritten, previous, nil
}

// outputTail is the last limit lines of output, without the trailing newline
// a command usually leaves. A partial last line is kept, so a progress line
// that is still being written still shows.
func outputTail(output string, limit int) string {
	output = strings.TrimRight(output, "\n")
	if output == "" || limit <= 0 {
		return ""
	}
	lines := strings.Split(output, "\n")
	if len(lines) > limit {
		lines = lines[len(lines)-limit:]
	}
	return strings.Join(lines, "\n")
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
	mu    sync.Mutex
}

func (b *cappedBuffer) Write(data []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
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
			b.mu.Lock()
			b.appendData(chunk[:n])
			b.mu.Unlock()
		}
		if err == io.EOF {
			return total, nil
		}
		if err != nil {
			return total, err
		}
	}
}

// String and Len take the lock because a streaming update reads the buffer
// while the command's output is being copied.
func (b *cappedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.Buffer.String()
}

func (b *cappedBuffer) Len() int {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.Buffer.Len()
}

// appendData keeps what the size limit allows. Caller holds b.mu.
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

// bashUpdateInterval is how often a running command streams the tail of its
// output to the UI. The update carries a snapshot, so a slow frame drops
// changes instead of queueing them.
const bashUpdateInterval = 200 * time.Millisecond

func runBashCommand(cwd, command, previousDirectory string, timeout time.Duration, cancel <-chan struct{}) (string, int, bool, float64) {
	return runBashCommandWithUpdates(cwd, command, previousDirectory, timeout, cancel, nil)
}

func runBashCommandWithUpdates(cwd, command, previousDirectory string, timeout time.Duration, cancel <-chan struct{}, onOutput func(string)) (string, int, bool, float64) {
	started := time.Now()
	output := &cappedBuffer{limit: maxCollectChars}
	cmd := exec.Command("bash", "-lc", command)
	cmd.Dir = cwd
	// PWD lets bash keep the path as given, so a translated cd through a
	// symlink still behaves like the shell's own logical directory. OLDPWD is
	// set only when a cd prefix was applied, to stand in for the cd itself.
	// os/exec keeps the last duplicate, so these replace inherited values.
	cmd.Env = append(os.Environ(), "PWD="+cwd)
	if previousDirectory != "" {
		cmd.Env = append(cmd.Env, "OLDPWD="+previousDirectory)
	}
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Stdout = output
	cmd.Stderr = output
	if err := cmd.Start(); err != nil {
		return fmt.Sprintf("bash: could not start (%v)", err), 1, false, time.Since(started).Seconds()
	}

	stopUpdates := make(chan struct{})
	updatesDone := make(chan struct{})
	if onOutput != nil {
		go func() {
			defer close(updatesDone)
			ticker := time.NewTicker(bashUpdateInterval)
			defer ticker.Stop()
			last := ""
			for {
				select {
				case <-stopUpdates:
					return
				case <-ticker.C:
					tail := outputTail(output.String(), 3)
					if tail == "" || tail == last {
						continue
					}
					last = tail
					onOutput(tail)
				}
			}
		}()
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
	close(stopUpdates)
	if onOutput != nil {
		<-updatesDone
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
