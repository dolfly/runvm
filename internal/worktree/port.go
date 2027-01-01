package worktree

import (
	"context"
	"fmt"
	"net"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// defaultProbeInterval is Paseo's health-check cadence.
const defaultProbeInterval = 3 * time.Second

// Range is an inclusive port range; the zero value means "let the OS choose an
// ephemeral port".
type Range struct {
	Lo, Hi int
}

// AllocatePort returns a free TCP port. When lo and hi are both non-zero it
// scans the inclusive range [lo, hi]; otherwise it binds :0 and returns the
// port the OS picked. The listener is closed before returning — the caller
// re-binds it, so a tiny TOCTOU window exists. That is acceptable for service
// bring-up: the OS hands the just-released port back in practice, and
// WaitHealthy surfaces a real collision instead of masking it.
func AllocatePort(lo, hi int) (int, error) {
	if lo > 0 || hi > 0 {
		if lo <= 0 || hi <= 0 || lo > hi {
			return 0, fmt.Errorf("worktree: invalid port range [%d, %d]", lo, hi)
		}
		for p := lo; p <= hi; p++ {
			if l, err := net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", p)); err == nil {
				l.Close()
				return p, nil
			}
		}
		return 0, fmt.Errorf("worktree: no free port in range [%d, %d]", lo, hi)
	}
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return 0, err
	}
	port := l.Addr().(*net.TCPAddr).Port
	l.Close()
	return port, nil
}

// PortSet allocates a port per named service and renders the PASEO_*
// environment variables Paseo injects into each service process. Services are
// remembered in insertion order so Env is deterministic.
type PortSet struct {
	names []string
	ports map[string]int
}

// NewPortSet returns an empty PortSet.
func NewPortSet() *PortSet {
	return &PortSet{ports: map[string]int{}}
}

// Add allocates a port for name. A zero Range asks the OS; a non-zero Range
// scans [Lo, Hi]. A name may only be registered once, and must be non-empty.
func (p *PortSet) Add(name string, r Range) (int, error) {
	if name == "" {
		return 0, fmt.Errorf("worktree: service name must not be empty")
	}
	if _, ok := p.ports[name]; ok {
		return 0, fmt.Errorf("worktree: service %q already registered", name)
	}
	port, err := AllocatePort(r.Lo, r.Hi)
	if err != nil {
		return 0, err
	}
	p.ports[name] = port
	p.names = append(p.names, name)
	return port, nil
}

// Port returns the allocated port for name (0 if it was never registered).
func (p *PortSet) Port(name string) int {
	return p.ports[name]
}

// Env returns the environment additions for the registered services. The first
// service added is the primary one: it also gets PASEO_PORT and PASEO_URL.
// Every service gets PASEO_SERVICE_<NAME>_PORT, where <NAME> is the uppercased
// service name with non-alphanumerics replaced by "_".
func (p *PortSet) Env() map[string]string {
	env := make(map[string]string, len(p.names)+2)
	for i, name := range p.names {
		env[serviceEnvKey(name)] = strconv.Itoa(p.ports[name])
		if i == 0 {
			env["PASEO_PORT"] = strconv.Itoa(p.ports[name])
			env["PASEO_URL"] = fmt.Sprintf("http://127.0.0.1:%d", p.ports[name])
		}
	}
	return env
}

var serviceKeyInvalid = regexp.MustCompile(`[^A-Za-z0-9]+`)

func serviceEnvKey(name string) string {
	up := serviceKeyInvalid.ReplaceAllString(strings.ToUpper(name), "_")
	return "PASEO_SERVICE_" + strings.Trim(up, "_") + "_PORT"
}

// WaitHealthy polls addr with a TCP dial every interval until one connects or
// ctx is done. A bare accept is enough to judge a service up, so the
// connection is closed immediately. interval <= 0 uses Paseo's 3-second
// default; the first probe is immediate.
func WaitHealthy(ctx context.Context, addr string, interval time.Duration) error {
	if interval <= 0 {
		interval = defaultProbeInterval
	}
	t := time.NewTicker(interval)
	defer t.Stop()
	for {
		if d, err := net.DialTimeout("tcp", addr, interval); err == nil {
			d.Close()
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-t.C:
		}
	}
}
