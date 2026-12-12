package opencode_console

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"encoding/json"
)

// cliPath resolves the opencode-console command that owns this workspace.
// The signed binary setup installs wins; the npm package layout is the
// fallback used by the Pi extension itself.
var (
	cliMu   sync.Mutex
	cliOnce string
	cliErr  error
)

func resolveCLI() (string, error) {
	cliMu.Lock()
	defer cliMu.Unlock()
	if cliOnce != "" || cliErr != nil {
		return cliOnce, cliErr
	}
	candidates := []string{}
	if v := strings.TrimSpace(os.Getenv("OPENCODE_CONSOLE_CLI")); v != "" {
		candidates = append(candidates, v)
	}
	if p, err := exec.LookPath("opencode-console"); err == nil {
		candidates = append(candidates, p)
	}
	candidates = append(candidates, filepath.Join(dataHome(), "cli", "index.js"))
	if home, err := os.UserHomeDir(); err == nil {
		candidates = append(candidates, filepath.Join(home, ".local", "share", "opencode-console", "cli", "index.js"))
	}
	for _, candidate := range candidates {
		if candidate == "" {
			continue
		}
		if _, err := os.Stat(candidate); err != nil {
			continue
		}
		cliOnce = candidate
		return cliOnce, nil
	}
	cliErr = errors.New("opencode-console isn't installed; run `npx @opencode/console login`")
	return "", cliErr
}

func cliCommand(ctx context.Context, args ...string) (*exec.Cmd, error) {
	path, err := resolveCLI()
	if err != nil {
		return nil, err
	}
	if strings.HasSuffix(path, ".js") {
		node, err := exec.LookPath("node")
		if err != nil {
			return nil, errors.New("opencode-console needs Node.js 22 or later")
		}
		return exec.CommandContext(ctx, node, append([]string{path}, args...)...), nil
	}
	return exec.CommandContext(ctx, path, args...), nil
}

type cliResult struct {
	Stdout   []byte
	Stderr   []byte
	ExitCode int
}

func runCLI(ctx context.Context, timeout time.Duration, stdin []byte, args ...string) (cliResult, error) {
	if timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, timeout)
		defer cancel()
	}
	cmd, err := cliCommand(ctx, args...)
	if err != nil {
		return cliResult{}, err
	}
	if stdin != nil {
		cmd.Stdin = bytes.NewReader(stdin)
	}
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	err = cmd.Run()
	result := cliResult{Stdout: stdout.Bytes(), Stderr: stderr.Bytes()}
	if err == nil {
		return result, nil
	}
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) {
		result.ExitCode = exitErr.ExitCode()
		return result, nil
	}
	return result, err
}

// tokenSnapshot is what `opencode-console token --json` prints.
type tokenSnapshot struct {
	AccessToken string `json:"access_token"`
	ExpiresIn   int64  `json:"expires_in"`
}

// freshToken asks the CLI to refresh the sign-in when needed.
func freshToken(ctx context.Context) (string, error) {
	result, err := runCLI(ctx, 20*time.Second, nil, "token", "--json")
	if err != nil {
		return "", err
	}
	if result.ExitCode != 0 {
		return "", fmt.Errorf("opencode-console token: %s", strings.TrimSpace(string(result.Stderr)))
	}
	var token tokenSnapshot
	if err := json.Unmarshal(result.Stdout, &token); err != nil {
		return "", err
	}
	if token.AccessToken == "" {
		return "", errors.New("opencode-console returned no token")
	}
	return token.AccessToken, nil
}
