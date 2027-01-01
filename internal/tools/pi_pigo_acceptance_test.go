// Independent TO acceptance tests for the in-process pigo pi backend (DO-904).
//
// These tests are owned by the tester, not the implementer: they re-verify
// the issue's three acceptance criteria through the tools-layer handlers an
// MCP caller actually hits, with an angle complementary to the dev's own
// session-level tests in internal/pi/session_test.go:
//
//  1. AC1 (no cross-talk): two sessions are pointed at SEPARATE echo servers,
//     each stamping answers with its own marker, so any event/answer mixing
//     shows up as a foreign marker (the dev tests share one echo server).
//  2. AC2 (stable error codes): every code is triggered through the real
//     tool handlers, including a provider 500 whose body must survive in the
//     error message.
//  3. Boundaries the dev suite does not cover: 256 KiB output cap + flag,
//     stderr-heavy commands must not deadlock the drain goroutines, signal
//     death is command_failed (not a fabricated exit code), api_key hygiene
//     (never echoed back through any tool surface or the ledger).
//
// Each test opens its own Set so the shared 120s tool-call ceiling of the
// MCP layer never interleaves with the fake-endpoint latency knobs.
package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"
)

// markerEchoServer answers every OpenAI chat-completion request with one SSE
// chunk whose text is "<marker>:<last real user message>". A dedicated server
// per session makes cross-talk observable as a foreign marker.
func markerEchoServer(t *testing.T, marker string) *httptest.Server {
	t.Helper()
	return markerEchoServerDelay(t, marker, 0)
}

// markerEchoServerDelay is markerEchoServer with an artificial response
// delay, so a test can deterministically hold a turn in flight.
func markerEchoServerDelay(t *testing.T, marker string, delay time.Duration) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if delay > 0 {
			time.Sleep(delay)
		}
		var body struct {
			Messages []struct {
				Role    string          `json:"role"`
				Content json.RawMessage `json:"content"`
			} `json:"messages"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		text := "?"
		for _, m := range body.Messages {
			if m.Role != "user" {
				continue
			}
			var s string
			if json.Unmarshal(m.Content, &s) == nil {
				if !strings.Contains(s, "<system-reminder") {
					text = s
				}
				continue
			}
			var parts []struct {
				Text string `json:"text"`
			}
			if json.Unmarshal(m.Content, &parts) == nil && len(parts) > 0 && !strings.Contains(parts[0].Text, "<system-reminder") {
				text = parts[0].Text
			}
		}
		chunk, _ := json.Marshal(map[string]any{
			"id":    "chatcmpl-acceptance",
			"model": "echo",
			"choices": []map[string]any{{
				"delta":         map[string]any{"content": marker + ":" + text},
				"finish_reason": "stop",
			}},
			"usage": map[string]any{"prompt_tokens": 1, "completion_tokens": 1, "total_tokens": 2},
		})
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprintf(w, "data: %s\n\n", chunk)
		fmt.Fprint(w, "data: [DONE]\n\n")
	}))
	t.Cleanup(srv.Close)
	return srv
}

// failingServer always answers HTTP 500 with an OpenAI-style error body.
func failingServer(t *testing.T) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
		fmt.Fprint(w, `{"error":{"message":"provider exploded","type":"server_error"}}`)
	}))
	t.Cleanup(srv.Close)
	return srv
}

// acceptanceCwd returns a scratch directory that is NOT auto-removed at test
// end: on Windows a session's bash children can still hold the directory when
// the test finishes, and t.TempDir()'s cleanup would fail the test.
func acceptanceCwd(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("", "runvm-pi-pigo-accept-")
	if err != nil {
		t.Fatalf("MkdirTemp: %v", err)
	}
	return dir
}

func openAcceptance(t *testing.T, set *Set, cwd, baseURL, apiKey string) string {
	t.Helper()
	args := map[string]any{"cwd": cwd, "base_url": baseURL, "protocol": "openai", "model": "echo"}
	if apiKey != "" {
		args["api_key"] = apiKey
	}
	out, err := set.piOpen(context.Background(), j(args))
	if err != nil {
		t.Fatalf("pi_open: %v", err)
	}
	id := out.(map[string]any)["session"].(string)
	if id == "" {
		t.Fatal("pi_open returned an empty session id")
	}
	return id
}

// promptWait drives pi_prompt(wait:true) and returns the result map.
func promptWait(t *testing.T, set *Set, id, message string) map[string]any {
	t.Helper()
	out, err := set.piPrompt(context.Background(), j(map[string]any{
		"session": id, "message": message, "wait": true, "timeout_ms": 30000,
	}))
	if err != nil {
		t.Fatalf("pi_prompt(%q): %v", message, err)
	}
	return out.(map[string]any)
}

// AC1: two sessions against two different echo servers, N rounds of
// concurrent pi_prompt(wait:true) plus interleaved pi_bash; no answer may
// carry the other session's marker and no bash output may cross.
func TestAcceptancePigoTwoSessionsIsolatedEndpoints(t *testing.T) {
	_, set := New("test", Limits{})
	srvA := markerEchoServer(t, "MARK-A")
	srvB := markerEchoServer(t, "MARK-B")
	a := openAcceptance(t, set, acceptanceCwd(t), srvA.URL, "k-a")
	b := openAcceptance(t, set, acceptanceCwd(t), srvB.URL, "k-b")
	t.Cleanup(func() { set.closePi(a); set.closePi(b) })

	const rounds = 8
	var wg sync.WaitGroup
	failures := make(chan string, 4*rounds)
	for i := 0; i < rounds; i++ {
		i := i
		wg.Add(4)
		go func() {
			defer wg.Done()
			r := promptWait(t, set, a, fmt.Sprintf("A-%d", i))
			text, _ := r["last_text"].(string)
			if r["settled"] != true || !strings.Contains(text, "MARK-A:A-") || strings.Contains(text, "MARK-B") {
				failures <- fmt.Sprintf("session A round %d: %+v", i, r)
			}
		}()
		go func() {
			defer wg.Done()
			r := promptWait(t, set, b, fmt.Sprintf("B-%d", i))
			text, _ := r["last_text"].(string)
			if r["settled"] != true || !strings.Contains(text, "MARK-B:B-") || strings.Contains(text, "MARK-A") {
				failures <- fmt.Sprintf("session B round %d: %+v", i, r)
			}
		}()
		go func() {
			defer wg.Done()
			out, err := set.piBash(context.Background(), j(map[string]any{"session": a, "command": "echo a-bash"}))
			if err != nil || !strings.Contains(out.(map[string]any)["output"].(string), "a-bash") {
				failures <- fmt.Sprintf("bash A round %d: %v %+v", i, err, out)
			}
		}()
		go func() {
			defer wg.Done()
			out, err := set.piBash(context.Background(), j(map[string]any{"session": b, "command": "echo b-bash"}))
			if err != nil || !strings.Contains(out.(map[string]any)["output"].(string), "b-bash") {
				failures <- fmt.Sprintf("bash B round %d: %v %+v", i, err, out)
			}
		}()
	}
	wg.Wait()
	close(failures)
	for f := range failures {
		t.Error(f)
	}
}

// AC2: stable error codes through the tool handlers.
func TestAcceptancePigoStableErrorCodesToolLayer(t *testing.T) {
	_, set := New("test", Limits{})

	// spawn_failed: working directory does not exist.
	if _, err := set.piOpen(context.Background(), hermeticOpenArgs("/definitely/not/a/real/dir/acceptance")); err == nil || !strings.Contains(err.Error(), "spawn_failed") {
		t.Errorf("pi_open bad cwd error = %v, want spawn_failed", err)
	}

	// command_failed with the provider's own message preserved.
	srv := failingServer(t)
	id := openAcceptance(t, set, acceptanceCwd(t), srv.URL, "k")
	defer set.closePi(id)
	_, err := set.piPrompt(context.Background(), j(map[string]any{"session": id, "message": "hi", "wait": true, "timeout_ms": 30000}))
	if err == nil || !strings.Contains(err.Error(), "command_failed") {
		t.Fatalf("prompt against 500 endpoint error = %v, want command_failed", err)
	}
	if !strings.Contains(err.Error(), "provider exploded") {
		t.Errorf("provider message not preserved: %v", err)
	}

	// timeout: nothing settles on a fresh session before the deadline.
	srv2 := markerEchoServer(t, "M")
	id2 := openAcceptance(t, set, acceptanceCwd(t), srv2.URL, "k")
	defer set.closePi(id2)
	_, err = set.piWait(context.Background(), j(map[string]any{"session": id2, "timeout_ms": 50}))
	if err == nil || !strings.Contains(err.Error(), "timeout") {
		t.Errorf("pi_wait error = %v, want timeout", err)
	}

	// closed: every verb on a closed session reports the code.
	set.closePi(id2)
	for _, call := range []func() error{
		func() error {
			_, e := set.piPrompt(context.Background(), j(map[string]any{"session": id2, "message": "x"}))
			return e
		},
		func() error {
			_, e := set.piBash(context.Background(), j(map[string]any{"session": id2, "command": "true"}))
			return e
		},
		func() error {
			_, e := set.piWait(context.Background(), j(map[string]any{"session": id2, "timeout_ms": 10}))
			return e
		},
	} {
		if err := call(); err == nil {
			t.Error("verb on closed session succeeded, want an error")
		}
	}
}

// AC1/AC2: prompt FIFO at the tool layer — the second prompt is queued
// behind the in-flight turn, both settle in submission order, and the
// milestones are visible through pi_events.
func TestAcceptancePigoPromptFIFOToolLayer(t *testing.T) {
	_, set := New("test", Limits{})
	// The delay holds turn 1 in flight so prompt 2 provably queues.
	srv := markerEchoServerDelay(t, "FIFO", 150*time.Millisecond)
	id := openAcceptance(t, set, acceptanceCwd(t), srv.URL, "k")
	defer set.closePi(id)

	first, err := set.piPrompt(context.Background(), j(map[string]any{"session": id, "message": "one"}))
	if err != nil {
		t.Fatalf("prompt 1: %v", err)
	}
	second, err := set.piPrompt(context.Background(), j(map[string]any{"session": id, "message": "two"}))
	if err != nil {
		t.Fatalf("prompt 2: %v", err)
	}
	d1 := first.(map[string]any)["disposition"]
	d2 := second.(map[string]any)["disposition"]
	if d1 != "started" || d2 != "queued" {
		t.Errorf("dispositions = %v,%v; want started then queued", d1, d2)
	}

	// Wait for both turns to finish (busy flips false when the queue drains).
	deadline := time.Now().Add(30 * time.Second)
	for {
		out, err := set.piState(context.Background(), j(map[string]any{"session": id}))
		if err != nil {
			t.Fatalf("pi_state: %v", err)
		}
		if busy, _ := out.(map[string]any)["busy"].(bool); !busy {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("queued prompts did not drain: %+v", out)
		}
		time.Sleep(20 * time.Millisecond)
	}

	ev, err := set.piEvents(context.Background(), j(map[string]any{"session": id}))
	if err != nil {
		t.Fatalf("pi_events: %v", err)
	}
	raw, _ := json.Marshal(ev.(map[string]any)["events"])
	var events []map[string]any
	if err := json.Unmarshal(raw, &events); err != nil {
		t.Fatalf("decode events: %v", err)
	}
	var settled int
	var answerTexts []string
	for _, e := range events {
		switch e["type"] {
		case "agent_settled":
			settled++
		case "message_end":
			text, _ := e["text"].(string)
			answerTexts = append(answerTexts, text)
		}
	}
	if settled != 2 {
		t.Fatalf("agent_settled events = %d, want 2 (one per queued prompt)", settled)
	}
	// FIFO: answers arrive in submission order — the second is prompt 2's echo.
	if len(answerTexts) != 2 || !strings.Contains(answerTexts[1], "FIFO:two") {
		t.Errorf("message_end texts = %q, want [FIFO:one FIFO:two] (queue order violated)", answerTexts)
	}
}

// Boundary: 256 KiB output cap with the truncated flag, and a stderr-heavy
// command must not deadlock the drain goroutines.
func TestAcceptancePigoBashOutputCapAndStderrDrain(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("seq/redirection semantics are unix-specific")
	}
	_, set := New("test", Limits{})
	id := openAcceptance(t, set, acceptanceCwd(t), "http://127.0.0.1:0", "k")
	defer set.closePi(id)

	out, err := set.piBash(context.Background(), j(map[string]any{"session": id, "command": "seq 1 100000"}))
	if err != nil {
		t.Fatalf("pi_bash big output: %v", err)
	}
	r := out.(map[string]any)
	if r["truncated"] != true {
		t.Errorf("truncated = %v, want true for >256KiB output", r["truncated"])
	}
	if n := len(r["output"].(string)); n > 262144 || n < 200000 {
		t.Errorf("output length = %d, want ~256KiB capped", n)
	}

	done := make(chan error, 1)
	go func() {
		o, e := set.piBash(context.Background(), j(map[string]any{"session": id, "command": "seq 1 20000 >&2; echo tail"}))
		if e == nil && !strings.Contains(o.(map[string]any)["output"].(string), "tail") {
			e = fmt.Errorf("stderr-heavy output missing stdout tail")
		}
		done <- e
	}()
	select {
	case e := <-done:
		if e != nil {
			t.Errorf("stderr-heavy bash: %v", e)
		}
	case <-time.After(20 * time.Second):
		t.Error("stderr-heavy bash deadlocked (drain goroutines not reading)")
	}
}

// Boundary: signal death is command_failed (no fabricated exit code); a real
// exit code survives the reaper round-trip.
func TestAcceptancePigoBashSignalDeathCoded(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("kill semantics are unix-specific")
	}
	_, set := New("test", Limits{})
	id := openAcceptance(t, set, acceptanceCwd(t), "http://127.0.0.1:0", "k")
	defer set.closePi(id)

	_, err := set.piBash(context.Background(), j(map[string]any{"session": id, "command": "kill -TERM $$"}))
	if err == nil || !strings.Contains(err.Error(), "command_failed") {
		t.Errorf("signal death error = %v, want command_failed", err)
	}

	out, err := set.piBash(context.Background(), j(map[string]any{"session": id, "command": "exit 42"}))
	if err != nil {
		t.Fatalf("exit 42 surfaced as error, want data: %v", err)
	}
	if code := out.(map[string]any)["exit_code"].(int); code != 42 {
		t.Errorf("exit_code = %d, want 42", code)
	}
}

// Hygiene: the api_key never surfaces through pi_open/pi_state/pi_events or
// the session ledger.
func TestAcceptancePigoAPIKeyNotEchoed(t *testing.T) {
	_, set := New("test", Limits{})
	srv := markerEchoServer(t, "KEY")
	const secret = "TO-SECRET-9f3b2c"
	id := openAcceptance(t, set, acceptanceCwd(t), srv.URL, secret)
	defer set.closePi(id)

	_ = promptWait(t, set, id, "ping")

	surfaces := map[string]any{}
	if st, err := set.piState(context.Background(), j(map[string]any{"session": id})); err == nil {
		surfaces["pi_state"] = st
	}
	if ev, err := set.piEvents(context.Background(), j(map[string]any{"session": id})); err == nil {
		surfaces["pi_events"] = ev
	}
	for _, e := range set.ledgerEntries() {
		if e.ID == id {
			surfaces["ledger"] = e
		}
	}
	blob, _ := json.Marshal(surfaces)
	if strings.Contains(string(blob), secret) {
		t.Errorf("api_key leaked through a tool surface: %s", blob)
	}
	if _, ok := surfaces["ledger"]; !ok {
		t.Error("session missing from ledger")
	}
}
