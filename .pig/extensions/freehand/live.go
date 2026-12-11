package freehand

import (
	"hash/fnv"
	"strings"
	"sync"
	"time"

	sdk "github.com/MichaelKinsy/PiG/extensions/sdk"
)

// liveTailBytes bounds what a running command keeps for the transcript. Only
// the last few lines are drawn, so a wide window is plenty and cheap.
const liveTailBytes = 16 * 1024

// liveTail keeps the tail of a running command's output. The bash tool writes
// every chunk into it as the process runs, and the transcript reads the last
// lines from it, so a long command shows what it is doing before it finishes.
type liveTail struct {
	mu   sync.Mutex
	data []byte
}

func (t *liveTail) Write(p []byte) (int, error) {
	t.mu.Lock()
	t.data = append(t.data, p...)
	if len(t.data) > liveTailBytes {
		t.data = append(t.data[:0], t.data[len(t.data)-liveTailBytes:]...)
	}
	t.mu.Unlock()
	return len(p), nil
}

// signature changes whenever the tail changed, so the ticker can redraw only
// when a command actually wrote something.
func (t *liveTail) signature() uint64 {
	t.mu.Lock()
	defer t.mu.Unlock()
	hash := fnv.New64a()
	_, _ = hash.Write(t.data)
	return hash.Sum64()
}

// lastLines returns the last n non-empty lines the command wrote. A trailing
// newline, and progress output that rewrites a line with \r, do not count as
// lines of their own.
func (t *liveTail) lastLines(n int) []string {
	t.mu.Lock()
	text := string(t.data)
	t.mu.Unlock()
	if text == "" {
		return nil
	}
	text = strings.ReplaceAll(text, "\r\n", "\n")
	lines := strings.Split(text, "\n")
	// A bare \r returns to the start of the line, so a progress bar that
	// redraws itself is one line, not one line per frame.
	for i, line := range lines {
		if j := strings.LastIndexByte(line, '\r'); j >= 0 {
			lines[i] = line[j+1:]
		}
	}
	out := make([]string, 0, n)
	for i := len(lines) - 1; i >= 0 && len(out) < n; i-- {
		if strings.TrimSpace(lines[i]) == "" {
			continue
		}
		out = append(out, lines[i])
	}
	for i, j := 0, len(out)-1; i < j; i, j = i+1, j-1 {
		out[i], out[j] = out[j], out[i]
	}
	return out
}

// liveTails is the registry the bash tool publishes running output through.
// Cards look it up by tool call id while the command runs.
var liveTails = struct {
	sync.Mutex
	m map[string]*liveTail
}{m: map[string]*liveTail{}}

func beginLiveTail(id string) *liveTail {
	if id == "" {
		return nil
	}
	tail := &liveTail{}
	liveTails.Lock()
	liveTails.m[id] = tail
	liveTails.Unlock()
	return tail
}

func endLiveTail(id string) {
	liveTails.Lock()
	delete(liveTails.m, id)
	liveTails.Unlock()
}

func liveTailFor(id string) *liveTail {
	liveTails.Lock()
	tail := liveTails.m[id]
	liveTails.Unlock()
	return tail
}

// watchTail starts the 500 ms ticker that redraws a turn's block while one of
// its commands is running, so the last lines appear as the command writes.
func (b *bashRun) watchTail() {
	b.mu.Lock()
	if b.tailStop != nil {
		b.mu.Unlock()
		return
	}
	stop := make(chan struct{})
	b.tailStop = stop
	b.mu.Unlock()
	go b.animateTail(stop)
}

func (b *bashRun) animateTail(stop chan struct{}) {
	ticker := time.NewTicker(500 * time.Millisecond)
	defer ticker.Stop()
	defer func() {
		b.mu.Lock()
		if b.tailStop == stop {
			b.tailStop = nil
		}
		b.mu.Unlock()
	}()
	for {
		select {
		case <-stop:
			return
		case <-ticker.C:
			if !b.refreshTails() {
				return
			}
		}
	}
}

// haltTail ends the ticker whether or not a call is running. Session shutdown
// uses it: the ticker must not arm renders for a session that is going away.
func (b *bashRun) haltTail() {
	b.mu.Lock()
	stop := b.tailStop
	b.tailStop = nil
	b.mu.Unlock()
	if stop != nil {
		close(stop)
	}
}

// stopTail ends the ticker once no call is running.
func (b *bashRun) stopTail() {
	b.mu.Lock()
	if b.tailStop == nil {
		b.mu.Unlock()
		return
	}
	for _, call := range b.calls {
		if !call.done {
			b.mu.Unlock()
			return
		}
	}
	stop := b.tailStop
	b.tailStop = nil
	b.mu.Unlock()
	close(stop)
}

// refreshTails redraws every block whose running commands wrote new output,
// and reports whether any of them is still running.
func (b *bashRun) refreshTails() bool {
	b.mu.Lock()
	running := false
	blocks := []string{}
	seen := map[string]bool{}
	for _, call := range b.calls {
		if call.done {
			continue
		}
		running = true
		tail := liveTailFor(call.id)
		if tail == nil {
			continue
		}
		sig := tail.signature()
		if sig == call.tailSig {
			continue
		}
		call.tailSig = sig
		if id := b.blockCardLocked(call.turn); id != "" && !seen[id] {
			seen[id] = true
			blocks = append(blocks, id)
		}
	}
	redraw := make([]func(), 0, len(blocks))
	stale := false
	for _, id := range blocks {
		if ctx, ok := b.ctxs[id]; ok && !contextActive(ctx) {
			stale = true
			continue
		}
		if f := b.invalid[id]; f != nil {
			redraw = append(redraw, f)
		}
	}
	b.mu.Unlock()
	for _, f := range redraw {
		f()
	}
	// Once the session was replaced or reloaded, this instance is orphaned:
	// stop redrawing its cards with the old context.
	return running && !stale
}

// contextActive reports whether the context still belongs to the live session.
// The SDK panics on a stale one instead of returning a flag, so probe a getter.
func contextActive(ctx sdk.Context) (ok bool) {
	defer func() {
		if recover() != nil {
			ok = false
		}
	}()
	_ = ctx.Mode()
	return true
}
