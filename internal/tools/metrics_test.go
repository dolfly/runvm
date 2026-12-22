package tools

import (
	"context"
	"testing"
)

// TestMetricsCounters covers the DO-717 counters: sessions opened through the
// open tools increment total_sessions, successful tools/call round-trips
// increment total_calls, and both feed runvm://system/monitor (monitorData)
// and the runvm_status "monitor" section.
func TestMetricsCounters(t *testing.T) {
	srv, set := New("test", Limits{})

	if m := set.metricsSnapshot(); m.TotalSessions != 0 || m.TotalCalls != 0 {
		t.Fatalf("fresh counters = %+v, want zeros", m)
	}

	// A successful tools/call increments total_calls through the observer.
	call(t, srv, `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"runvm_status","arguments":{}}}`)
	if m := set.metricsSnapshot(); m.TotalCalls != 1 {
		t.Fatalf("total_calls after one success = %d, want 1", m.TotalCalls)
	}

	// A failing tools/call (handler error) must not count as a success.
	call(t, srv, `{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"h5_close","arguments":{"session":"nope"}}}`)
	if m := set.metricsSnapshot(); m.TotalCalls != 1 {
		t.Fatalf("total_calls after a failed call = %d, want 1", m.TotalCalls)
	}

	// Sessions opened through the open tools increment total_sessions.
	set.recordSession()
	set.recordSession()
	if m := set.metricsSnapshot(); m.TotalSessions != 2 {
		t.Fatalf("total_sessions after two opens = %d, want 2", m.TotalSessions)
	}

	// monitorData reflects both counters and the live counts.
	md := set.monitorData()
	if md["total_sessions"] != int64(2) {
		t.Errorf("monitor total_sessions = %v, want 2", md["total_sessions"])
	}
	if md["total_calls"] != int64(1) {
		t.Errorf("monitor total_calls = %v, want 1", md["total_calls"])
	}
	if md["active_sessions"] != 0 {
		t.Errorf("monitor active_sessions = %v, want 0", md["active_sessions"])
	}

	// runvm_status exposes the same document under "monitor".
	st, err := set.status(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	root := st.(map[string]any)
	mon, ok := root["monitor"].(map[string]any)
	if !ok {
		t.Fatalf("runvm_status monitor = %T, want map", root["monitor"])
	}
	if mon["total_sessions"] != int64(2) || mon["total_calls"] != int64(1) {
		t.Errorf("status monitor = %v, want total_sessions=2 total_calls=1", mon)
	}
}

// TestMetricsObserverNotFiredOnNonToolCalls guards the counter boundary: only
// tools/call increments total_calls — resources/list and resources/read (the
// catalog reads the console makes) must not.
func TestMetricsObserverNotFiredOnNonToolCalls(t *testing.T) {
	srv, set := New("test", Limits{})

	call(t, srv, `{"jsonrpc":"2.0","id":1,"method":"resources/list"}`)
	call(t, srv, `{"jsonrpc":"2.0","id":2,"method":"resources/read","params":{"uri":"runvm://system/monitor"}}`)
	call(t, srv, `{"jsonrpc":"2.0","id":3,"method":"prompts/list"}`)

	if m := set.metricsSnapshot(); m.TotalCalls != 0 {
		t.Fatalf("total_calls = %d after non-tool methods, want 0", m.TotalCalls)
	}
}
