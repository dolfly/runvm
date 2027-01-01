package worktree

import (
	"context"
	"fmt"
	"net"
	"strconv"
	"sync"
	"testing"
	"time"
)

func TestPortSetTwoServicesDistinctAndHealthy(t *testing.T) {
	ps := NewPortSet()
	p1, err := ps.Add("web", Range{})
	if err != nil {
		t.Fatal(err)
	}
	p2, err := ps.Add("api", Range{})
	if err != nil {
		t.Fatal(err)
	}
	if p1 == p2 {
		t.Fatalf("ports must differ, both %d", p1)
	}

	// Two "services" listening on their allocated ports.
	l1, err := net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", p1))
	if err != nil {
		t.Fatal(err)
	}
	defer l1.Close()
	l2, err := net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", p2))
	if err != nil {
		t.Fatal(err)
	}
	defer l2.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	for _, p := range []int{p1, p2} {
		if err := WaitHealthy(ctx, fmt.Sprintf("127.0.0.1:%d", p), 50*time.Millisecond); err != nil {
			t.Fatalf("port %d not healthy: %v", p, err)
		}
	}
}

func TestPortSetEnv(t *testing.T) {
	ps := NewPortSet()
	if _, err := ps.Add("web", Range{}); err != nil {
		t.Fatal(err)
	}
	if _, err := ps.Add("db-primary", Range{}); err != nil {
		t.Fatal(err)
	}
	env := ps.Env()

	if got := env["PASEO_PORT"]; got != strconv.Itoa(ps.Port("web")) {
		t.Errorf("PASEO_PORT = %s, want %d", got, ps.Port("web"))
	}
	if got, want := env["PASEO_URL"], fmt.Sprintf("http://127.0.0.1:%d", ps.Port("web")); got != want {
		t.Errorf("PASEO_URL = %q, want %q", got, want)
	}
	if got := env["PASEO_SERVICE_WEB_PORT"]; got != strconv.Itoa(ps.Port("web")) {
		t.Errorf("PASEO_SERVICE_WEB_PORT = %s, want %d", got, ps.Port("web"))
	}
	if got := env["PASEO_SERVICE_DB_PRIMARY_PORT"]; got != strconv.Itoa(ps.Port("db-primary")) {
		t.Errorf("PASEO_SERVICE_DB_PRIMARY_PORT = %s, want %d", got, ps.Port("db-primary"))
	}
}

func TestPortSetDuplicateName(t *testing.T) {
	ps := NewPortSet()
	if _, err := ps.Add("web", Range{}); err != nil {
		t.Fatal(err)
	}
	if _, err := ps.Add("web", Range{}); err == nil {
		t.Fatal("expected error for a duplicate service name")
	}
}

func TestAllocatePortRangeSkipsOccupied(t *testing.T) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	occupied := l.Addr().(*net.TCPAddr).Port

	if _, err := AllocatePort(occupied, occupied); err == nil {
		t.Fatal("expected error for a fully occupied range")
	}
}

func TestAllocatePortInvalidRange(t *testing.T) {
	if _, err := AllocatePort(5, 1); err == nil {
		t.Fatal("expected error for lo > hi")
	}
	if _, err := AllocatePort(0, 100); err == nil {
		t.Fatal("expected error for a one-sided range")
	}
}

func TestAllocatePortConcurrentUnique(t *testing.T) {
	const n = 16
	ports := make([]int, n)
	var wg sync.WaitGroup
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			p, err := AllocatePort(0, 0)
			if err != nil {
				t.Errorf("AllocatePort: %v", err)
				return
			}
			ports[i] = p
		}(i)
	}
	wg.Wait()

	seen := map[int]bool{}
	for _, p := range ports {
		if p == 0 {
			t.Fatal("a goroutine failed to allocate a port")
		}
		if seen[p] {
			t.Fatalf("port %d allocated twice", p)
		}
		seen[p] = true
	}
}

func TestWaitHealthyTimeout(t *testing.T) {
	// Reserve a port then close it so nothing is listening there.
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := l.Addr().String()
	l.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 120*time.Millisecond)
	defer cancel()
	if err := WaitHealthy(ctx, addr, 20*time.Millisecond); err == nil {
		t.Fatal("expected context deadline when nothing is listening")
	}
}
