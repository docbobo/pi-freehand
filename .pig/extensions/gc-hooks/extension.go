// Package gchooks is a native PiG port of Gas City's Pi extension
// ({workDir}/.pi/extensions/gc-hooks.js), installed by `gc hooks install`.
//
// It keeps the JS extension's hook contract:
//
//	session_start      → gc prime --hook, mirrored transcript
//	session_compact    → gc prime --hook + gc handoff --auto "context cycle", mirror
//	before_agent_start → gc hook --inject + queued nudges + unread mail, mirror
//	message_end        → mirror
//	agent_end          → mirror
//	session_shutdown   → mirror
//
// Ported from sha256 33ff458e218c91d259d7f3d9f4be579df7b22803491daf0df9b85dd621ff6f61
// (GC_PI_HOOK_VERSION 10).
package gchooks

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"

	sdk "github.com/MichaelKinsy/PiG/extensions/sdk"
)

const (
	extensionName = "gc-hooks"
	// hookVersion mirrors GC_PI_HOOK_VERSION in gc-hooks.js.
	hookVersion = 10
	hookTimeout = 30 * time.Second
	sectionName = "gas_city"
)

var unsafeSessionChars = regexp.MustCompile(`[^A-Za-z0-9_.-]`)

// session is the part of sdk.Context this extension reads, kept narrow so the
// transcript mirror and env builders are unit-testable without a host.
type session interface {
	GetSessionID() (string, error)
	GetSessionFile() (*string, error)
	GetEntries() ([]json.RawMessage, error)
	Cwd() string
}

type state struct {
	mu     sync.Mutex
	prime  map[string]string // session ID → `gc prime --hook` output for the next agent start
	extras map[string]string // session ID → sections for the current run's system prompt
}

// Extension is the conventional PiG Go factory.
func Extension() *sdk.Extension {
	e := sdk.New(extensionName)
	s := &state{prime: map[string]string{}, extras: map[string]string{}}

	e.OnSessionStart(func(ctx sdk.Context, _ map[string]any) (any, error) {
		s.storePrime(ctx, gc(ctx, []string{"prime", "--hook"}, hookEnv(ctx, "SessionStart")))
		mirrorTranscript(ctx)
		return nil, nil
	})

	e.OnEvent(sdk.EventSessionCompact, func(ctx sdk.Context, _ map[string]any) (any, error) {
		gc(ctx, []string{"prime", "--hook"}, hookEnv(ctx, "PreCompact"))
		gc(ctx, []string{"handoff", "--auto", "context cycle"}, nil)
		mirrorTranscript(ctx)
		return nil, nil
	})

	e.OnEvent(sdk.EventBeforeAgentStart, func(ctx sdk.Context, data map[string]any) (any, error) {
		prime := s.takePrime(ctx)
		work := gc(ctx, []string{"hook", "--inject"}, nil)
		nudges := gc(ctx, []string{"nudge", "drain", "--inject"}, nil)
		mail := mailForTurn(prime, func() string {
			return gc(ctx, []string{"mail", "check", "--inject"}, nil)
		})

		sections := []string{prime, work, nudges, mail}
		extras := appendSystemPrompt("", sections)
		if extras == "" {
			return nil, nil
		}
		s.storeExtras(ctx, extras)

		prompt := stringValue(data["systemPrompt"])
		if prompt == "" {
			printed, _ := ctx.GetSystemPrompt()
			prompt = printed
		}
		options, _ := data["systemPromptOptions"].(map[string]any)
		if options == nil {
			return nil, nil
		}
		// A custom section keeps the base prompt intact. Some extensions force
		// the whole prompt and run either before or after this handler, so also
		// set the forced text; Freehand carries extension sections over.
		if set, ok := options["sections"].(*sdk.SystemPromptSections); ok && set != nil {
			set.Set(sectionName, extras)
		}
		if combined := appendSystemPrompt(prompt, sections); combined != prompt {
			options["forceSystemPrompt"] = combined
		}
		return nil, nil
	})

	// Last resort: append the run's sections to the final system message. This
	// survives an extension that forces a prompt built without sections.
	e.OnEvent(sdk.EventContextWithSystem, func(ctx sdk.Context, data map[string]any) (any, error) {
		extras := s.extrasFor(ctx)
		if extras == "" {
			return nil, nil
		}
		messages, _ := data["messages"].([]any)
		if !appendToSystemMessage(messages, extras) {
			return nil, nil
		}
		return map[string]any{"messages": messages}, nil
	})

	for _, event := range []string{sdk.EventMessageEnd, sdk.EventAgentEnd, sdk.EventSessionShutdown} {
		e.OnEvent(event, func(ctx sdk.Context, _ map[string]any) (any, error) {
			mirrorTranscript(ctx)
			return nil, nil
		})
	}

	return e
}

// ── gc invocation ───────────────────────────────────────────────────────────

func gcBin() string {
	if bin := os.Getenv("GC_BIN"); bin != "" {
		return bin
	}
	return "gc"
}

// providerSessionEnv tells gc which managed session this is, as the JS
// providerSessionEnv does.
func providerSessionEnv(ctx session) map[string]string {
	env := map[string]string{"GC_PROVIDER_SESSION_ID_REQUIRED": "pi"}
	if id, _ := ctx.GetSessionID(); id != "" {
		env["GC_PROVIDER_SESSION_ID"] = id
	}
	return env
}

// hookEnv marks a managed hook invocation. gc routes on both variables, and
// without them `gc prime --hook` re-emits the entire startup prompt.
func hookEnv(ctx session, event string) map[string]string {
	env := providerSessionEnv(ctx)
	env["GC_MANAGED_SESSION_HOOK"] = "1"
	env["GC_HOOK_EVENT_NAME"] = event
	return env
}

// gc runs the gc binary and returns trimmed stdout, or "" on any failure. A
// failed hook is logged and non-fatal, as execFileSync's catch is in the JS.
func gc(ctx session, args []string, extraEnv map[string]string) string {
	runCtx, cancel := context.WithTimeout(context.Background(), hookTimeout)
	defer cancel()

	cmd := exec.CommandContext(runCtx, gcBin(), args...)
	cmd.Dir = ctx.Cwd()
	if len(extraEnv) > 0 {
		env := os.Environ()
		for key, value := range extraEnv {
			env = append(env, key+"="+value)
		}
		cmd.Env = env
	}
	var out strings.Builder
	cmd.Stdout = &out
	cmd.Stderr = os.Stderr
	if err := cmd.Run(); err != nil {
		logFailure(args, ctx.Cwd(), err)
		return ""
	}
	return strings.TrimSpace(out.String())
}

func logFailure(args []string, cwd string, err error) {
	detail := "unknown error"
	if err != nil {
		detail = err.Error()
	}
	fmt.Fprintf(os.Stderr, "gc-hooks run: gc %s cwd %s failed: %s\n",
		strings.Join(args, " "), cwd, detail)
}

// ── Prompt sections ─────────────────────────────────────────────────────────

// mailForTurn returns the mail injection for a turn. The parked prime already
// carries ordinary unread mail on the turn it is delivered, so asking again
// would repeat the whole reminder in the same prompt. Later turns have no
// parked prime and must check mail normally.
func mailForTurn(prime string, check func() string) string {
	if prime != "" {
		return ""
	}
	return check()
}

func appendSystemPrompt(prompt string, additions []string) string {
	parts := make([]string, 0, len(additions)+1)
	if prompt != "" {
		parts = append(parts, prompt)
	}
	for _, addition := range additions {
		if addition != "" {
			parts = append(parts, addition)
		}
	}
	return strings.Join(parts, "\n\n")
}

func (s *state) storePrime(ctx session, output string) {
	id, _ := ctx.GetSessionID()
	s.mu.Lock()
	defer s.mu.Unlock()
	if id == "" || output == "" {
		delete(s.prime, id)
		return
	}
	s.prime[id] = output
}

func (s *state) takePrime(ctx session) string {
	id, _ := ctx.GetSessionID()
	s.mu.Lock()
	defer s.mu.Unlock()
	output := s.prime[id]
	delete(s.prime, id)
	return output
}

func (s *state) storeExtras(ctx session, sections string) {
	id, _ := ctx.GetSessionID()
	s.mu.Lock()
	defer s.mu.Unlock()
	if id == "" || sections == "" {
		delete(s.extras, id)
		return
	}
	s.extras[id] = sections
}

func (s *state) extrasFor(ctx session) string {
	id, _ := ctx.GetSessionID()
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.extras[id]
}

// appendToSystemMessage appends extras to the leading system message, as text
// and as a gas_city section, and reports whether anything changed.
func appendToSystemMessage(messages []any, extras string) bool {
	for _, raw := range messages {
		message, _ := raw.(map[string]any)
		if message == nil || stringValue(message["role"]) != "system" {
			continue
		}
		changed := false
		switch content := message["content"].(type) {
		case string:
			if content != "" && !strings.Contains(content, extras) {
				message["content"] = appendSystemPrompt(content, []string{extras})
				changed = true
			}
		case []any:
			present := false
			for _, partRaw := range content {
				if part, _ := partRaw.(map[string]any); part != nil && strings.Contains(stringValue(part["text"]), extras) {
					present = true
				}
			}
			if !present {
				message["content"] = append(content, map[string]any{"type": "text", "text": extras})
				changed = true
			}
		}
		if sections, ok := message["sections"].(map[string]any); ok {
			if current := stringValue(sections[sectionName]); !strings.Contains(current, extras) {
				sections[sectionName] = "<" + sectionName + ">\n" + extras + "\n</" + sectionName + ">"
				changed = true
			}
		}
		return changed
	}
	return false
}

// ── Transcript mirror ───────────────────────────────────────────────────────

// safeSessionID keeps the filename contract of safePiSessionID in
// internal/sessionlog/pi_reader.go.
func safeSessionID(id string) string {
	return unsafeSessionChars.ReplaceAllString(id, "_")
}

// mirrorTranscript copies the session JSONL to $GC_PI_TRANSCRIPT_DIR, or writes
// it from the session entries when the file does not exist yet. The write is
// atomic: a temp file in the destination directory, then a rename.
func mirrorTranscript(ctx session) {
	exportDir := os.Getenv("GC_PI_TRANSCRIPT_DIR")
	if exportDir == "" {
		return
	}
	id, err := ctx.GetSessionID()
	if err != nil || safeSessionID(id) == "" {
		return
	}
	dst := filepath.Join(exportDir, safeSessionID(id)+".jsonl")

	if err := os.MkdirAll(exportDir, 0o755); err != nil {
		logMirror(err)
		return
	}
	if file, err := ctx.GetSessionFile(); err == nil && file != nil && *file != "" {
		if data, err := os.ReadFile(*file); err == nil {
			var tmp string
			if err := writeAtomic(dst, data, &tmp); err != nil {
				logMirror(err)
			}
			return
		}
	}

	header := sessionHeader(ctx, id)
	entries, err := ctx.GetEntries()
	if err != nil {
		logMirror(err)
		return
	}
	var b strings.Builder
	b.Write(header)
	b.WriteByte('\n')
	for _, entry := range entries {
		b.Write(entry)
		b.WriteByte('\n')
	}
	var tmp string
	if err := writeAtomic(dst, []byte(b.String()), &tmp); err != nil {
		logMirror(err)
	}
}

func writeAtomic(dst string, data []byte, tmp *string) error {
	file, err := os.CreateTemp(filepath.Dir(dst), filepath.Base(dst)+".tmp.*")
	if err != nil {
		return err
	}
	*tmp = file.Name()
	if _, err := file.Write(data); err != nil {
		file.Close()
		os.Remove(*tmp)
		return err
	}
	if err := file.Close(); err != nil {
		os.Remove(*tmp)
		return err
	}
	if err := os.Rename(*tmp, dst); err != nil {
		os.Remove(*tmp)
		return err
	}
	*tmp = ""
	return nil
}

func sessionHeader(ctx session, id string) []byte {
	header := map[string]any{
		"type":      "session",
		"version":   3,
		"id":        id,
		"timestamp": time.Now().UTC().Format(time.RFC3339Nano),
		"cwd":       ctx.Cwd(),
	}
	data, _ := json.Marshal(header)
	return data
}

func logMirror(err error) {
	fmt.Fprintf(os.Stderr, "gc-hooks mirrorTranscript: %s\n", err)
}

func stringValue(value any) string {
	text, _ := value.(string)
	return text
}
