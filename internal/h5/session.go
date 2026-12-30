package h5

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	_ "image/png" // registers the PNG decoder used by PDF()
	"io"
	"os"
	"os/exec"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/dolfly/runvm/internal/persist"
	"github.com/dolfly/runvm/internal/reaper"
)

// defaultReadyTimeout covers a cold page load: spawning the host, starting
// Xvfb on a display-less Linux box, booting WebKit and running the hooks.
var defaultReadyTimeout = 30 * time.Second

// maxConsoleLines bounds the console backlog so a page in a loop cannot grow
// the server's memory without bound.
const maxConsoleLines = 500

// Session is one page in a child process.
type Session struct {
	target string
	cmd    *exec.Cmd
	stdin  io.WriteCloser

	visible   bool
	display   string
	own       bool
	lastUsed  atomic.Int64
	created   time.Time // when this page host was opened; immutable
	ephemeral bool      // storage kept in memory only, as Open was asked
	profile   string    // persistent profile name, empty when in-memory

	shotMu  sync.Mutex
	shotPNG []byte
	shotAt  time.Time
	pdfDoc  []byte

	// snapMu guards the cached answer to "can the host rasterize itself".
	// On Linux/Windows the first snapshot probe returns unsupported; caching
	// that keeps a continuous capture from paying a protocol round-trip per
	// frame just to learn "no" again.
	snapMu      sync.Mutex
	snapChecked bool
	snapOK      bool

	mu      sync.Mutex
	wmu     sync.Mutex // serializes writes to stdin: one line per JSON message
	evalMu  sync.Mutex // one evaluation at a time: statement order is part of the API
	seq     int
	pending map[int]*waiter
	lines   []Line
	closed  bool

	// webbrain structural guard (DO-493): the last observed screen fingerprint,
	// recorded after a perception read and checked before each control action.
	guardMu sync.Mutex
	guard   *WebbrainFingerprint

	ready chan struct{}
	done  chan struct{}
	exit  int

	readyOnce sync.Once
	doneOnce  sync.Once
}

// waiter is one outstanding host command: the channel its reply lands on, and
// which command it was, so a capability error can carry the right sentinel.
type waiter struct {
	op string
	ch chan evalReply
}

type evalReply struct {
	result string
	png    []byte
	pdf    []byte
	err    error
}

// errSnapshotUnsupported means the platform backend cannot rasterize the page,
// so the caller should fall back to capturing the window.
var errSnapshotUnsupported = errors.New("snapshot unsupported")

// errPrintUnsupported means the platform backend cannot print the page, so the
// caller should fall back to a raster capture.
var errPrintUnsupported = errors.New("print unsupported")

// OpenOptions configures one page host.
type OpenOptions struct {
	Env          map[string]string
	Ephemeral    bool
	Visible      bool // draw in a window (needed for screenshots)
	Width        int
	Height       int
	ReadyTimeout time.Duration
	// OnProgress, when set, is called at coarse stages of a page open. It
	// runs on the caller's goroutine, between blocking waits.
	OnProgress func(progress float64, message string)

	// Profile names a persistent browser profile. Cookies, localStorage and the
	// rest of the website data land under <DataDir>/profiles/<Profile>, so a
	// later process opens the same target still logged in. Ignored when
	// Ephemeral is true: an ephemeral page keeps everything in memory, exactly
	// as it did before profiles existed.
	Profile string
	// DataDir is the runvm data directory that holds the profiles. Required
	// when Profile is set.
	DataDir string
}

// Open starts a page host for target (a URL, a file path, or about:blank) and
// waits until its hooks are installed and the page is evaluable.
func Open(target string, opts OpenOptions) (*Session, error) {
	env := opts.Env
	ephemeral := opts.Ephemeral
	if target == "" {
		target = "about:blank"
	}
	readyTimeout := opts.ReadyTimeout
	if readyTimeout <= 0 {
		readyTimeout = defaultReadyTimeout
	}
	progress := func(p float64, msg string) {
		if opts.OnProgress != nil {
			opts.OnProgress(p, msg)
		}
	}
	progress(0.05, "locating runvm binary")

	exe, err := os.Executable()
	if err != nil {
		return nil, fmt.Errorf("h5_open: locate runvm binary: %w", err)
	}

	cmd := exec.Command(exe, "web-host", target)
	cmd.Env = append(os.Environ(), "RUNVM_HOST=1")
	if ephemeral {
		cmd.Env = append(cmd.Env, "RUNVM_EPHEMERAL=1")
	}
	// A named profile redirects the child's website data into the profile
	// directory. The engine decides where that data lives and each platform has
	// exactly one lever (see persist.ProfileEnv), so the child's environment is
	// the only place this can be expressed. An ephemeral page skips it: its
	// storage is in memory and must stay there.
	if opts.Profile != "" && !ephemeral {
		if opts.DataDir == "" {
			return nil, errors.New("h5_open: a persistent profile needs a data directory")
		}
		dir, err := persist.ProfileDir(opts.DataDir, opts.Profile)
		if err != nil {
			return nil, fmt.Errorf("h5_open: %w", err)
		}
		cmd.Env = append(cmd.Env, persist.ProfileEnv(runtime.GOOS, dir)...)
	}
	if opts.Visible {
		cmd.Env = append(cmd.Env, "RUNVM_VISIBLE=1")
	}
	// The viewport goes to the host even for a hidden page: a print takes its
	// page size from the view, so asking for 1280x720 is how a caller gets a
	// 16:9 document without opening a window. A visible page with no stated
	// size falls back to something worth capturing.
	w, h := opts.Width, opts.Height
	if (w <= 0 || h <= 0) && opts.Visible {
		w, h = 1280, 800
	}
	if w > 0 && h > 0 {
		cmd.Env = append(cmd.Env, fmt.Sprintf("RUNVM_VIEWPORT=%dx%d", w, h))
	}
	if len(env) > 0 {
		blob, err := json.Marshal(env)
		if err != nil {
			return nil, fmt.Errorf("h5_open: env: %w", err)
		}
		cmd.Env = append(cmd.Env, "RUNVM_HOST_ENV="+string(blob))
	}
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, fmt.Errorf("h5_open: stdin pipe: %w", err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, fmt.Errorf("h5_open: stdout pipe: %w", err)
	}
	// The host's stderr carries WebKit/GTK noise and is not part of the
	// protocol, so it goes straight to our stderr.
	cmd.Stderr = os.Stderr
	progress(0.2, "starting page host")
	if _, err := reaper.StartCmd(cmd); err != nil {
		return nil, fmt.Errorf("h5_open: start host: %w", err)
	}
	progress(0.4, "host started, waiting for the page")

	s := &Session{
		visible:   opts.Visible,
		target:    target,
		cmd:       cmd,
		stdin:     stdin,
		created:   time.Now(),
		ephemeral: ephemeral,
		profile:   profileName(opts, ephemeral),
		pending:   map[int]*waiter{},
		ready:     make(chan struct{}),
		done:      make(chan struct{}),
	}
	// Create-time touch matters: an untouched session reads as "idle since
	// 1970" and the reaper would close it before its first call.
	s.touch()
	go s.readLoop(stdout)

	select {
	case <-s.ready:
		progress(1, "page ready")
		return s, nil
	case <-s.done:
		if lines := s.Console(false); len(lines) > 0 {
			last := lines[len(lines)-1]
			return nil, fmt.Errorf("h5_open: page did not become ready (%s): %s", target, last.Text)
		}
		return nil, fmt.Errorf("h5_open: page did not become ready (%s)", target)
	case <-time.After(readyTimeout):
		_ = s.Close()
		return nil, fmt.Errorf("h5_open: timed out after %s waiting for %s", readyTimeout, target)
	}
}

func (s *Session) readLoop(r io.Reader) {
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 64*1024), 16*1024*1024)
	for sc.Scan() {
		var msg hostMsg
		if err := json.Unmarshal(sc.Bytes(), &msg); err != nil {
			continue
		}
		switch msg.Event {
		case "":
			s.deliver(msg)
		case "ready":
			s.readyOnce.Do(func() { close(s.ready) })
		case "display":
			s.mu.Lock()
			s.display, s.own = msg.Text, msg.Own
			s.mu.Unlock()
		case "console", "exception":
			s.appendLine(Line{Level: msg.Level, Text: msg.Text})
		case "loaded":
			s.appendLine(Line{Level: "load", Text: s.target})
		case "exit":
			s.mu.Lock()
			s.exit = msg.Code
			s.mu.Unlock()
		}
	}
	s.doneOnce.Do(func() { close(s.done) })
}

func (s *Session) deliver(msg hostMsg) {
	s.mu.Lock()
	w, ok := s.pending[msg.ID]
	delete(s.pending, msg.ID)
	s.mu.Unlock()
	if !ok {
		return
	}
	if msg.OK != nil && *msg.OK {
		w.ch <- evalReply{result: msg.Result, png: msg.PNG, pdf: msg.PDF}
		return
	}
	if strings.Contains(msg.Error, "unsupported") {
		sentinel := errSnapshotUnsupported
		if w.op == "printpdf" {
			sentinel = errPrintUnsupported
		}
		w.ch <- evalReply{err: fmt.Errorf("%w: %s", sentinel, msg.Error)}
		return
	}
	w.ch <- evalReply{err: errors.New(msg.Error)}
}

func (s *Session) appendLine(l Line) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.lines = append(s.lines, l)
	if len(s.lines) > maxConsoleLines {
		s.lines = s.lines[len(s.lines)-maxConsoleLines:]
	}
}

// Eval runs js in the page and returns webframe's formatted result. The
// statement may be an expression or a block; webframe awaits promises.
func (s *Session) Eval(ctx context.Context, js string, timeout time.Duration) (string, error) {
	if js == "" {
		return "", errors.New("h5_eval: empty script")
	}
	if timeout <= 0 {
		timeout = 30 * time.Second
	}

	s.touch()
	// A page is single-threaded; two interleaved evaluations would make the
	// order of side effects unpredictable, so callers queue here.
	s.evalMu.Lock()
	defer s.evalMu.Unlock()

	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return "", errors.New("h5_eval: session is closed")
	}
	s.seq++
	id := s.seq
	ch := make(chan evalReply, 1)
	s.pending[id] = &waiter{op: "eval", ch: ch}
	s.mu.Unlock()

	payload, err := json.Marshal(hostCmd{ID: id, Op: "eval", JS: js})
	if err != nil {
		return "", fmt.Errorf("h5_eval: %w", err)
	}
	s.wmu.Lock()
	_, werr := s.stdin.Write(append(payload, '\n'))
	s.wmu.Unlock()
	if werr != nil {
		s.dropPending(id)
		return "", fmt.Errorf("h5_eval: write to host: %w", werr)
	}

	select {
	case r := <-ch:
		return r.result, r.err
	case <-ctx.Done():
		s.dropPending(id)
		return "", ctx.Err()
	case <-s.done:
		s.dropPending(id)
		return "", errors.New("h5_eval: page closed before the result arrived")
	case <-time.After(timeout):
		s.dropPending(id)
		return "", fmt.Errorf("h5_eval: timed out after %s", timeout)
	}
}

func (s *Session) dropPending(id int) {
	s.mu.Lock()
	delete(s.pending, id)
	s.mu.Unlock()
}

// Done returns a channel closed when the page host process exits, whether the
// page closed itself, the parent closed it, or the child was killed. The
// watcher that removes dead sessions from the store waits on this channel.
func (s *Session) Done() <-chan struct{} { return s.done }

// Alive reports whether the page host process is still running. A session that
// is no longer alive is unusable (every later call fails with "page closed")
// and must be removed from the store so it stops holding a session slot.
func (s *Session) Alive() bool {
	select {
	case <-s.done:
		return false
	default:
		return true
	}
}

// touch records use, so an idle session can be reaped.
func (s *Session) touch() { s.lastUsed.Store(time.Now().UnixNano()) }

// LastUsed reports the last time this page did work.
func (s *Session) LastUsed() time.Time { return time.Unix(0, s.lastUsed.Load()) }

// CreatedAt is when this page host was opened.
func (s *Session) CreatedAt() time.Time { return s.created }

// Ephemeral reports whether this page keeps cookies and storage in memory only.
func (s *Session) Ephemeral() bool { return s.ephemeral }

// Profile is the persistent browser profile this page uses, or "" when its
// storage is in memory only.
func (s *Session) Profile() string { return s.profile }

// Visible reports whether the page draws in a window (the screenshot path).
func (s *Session) Visible() bool { return s.visible }

// profileName is the profile a session actually uses: none when the page is
// ephemeral, since an in-memory store has nothing to keep.
func profileName(opts OpenOptions, ephemeral bool) string {
	if ephemeral {
		return ""
	}
	return opts.Profile
}

// Console returns buffered console lines, optionally clearing them.
func (s *Session) Console(clear bool) []Line {
	s.touch()
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]Line, len(s.lines))
	copy(out, s.lines)
	if clear {
		s.lines = nil
	}
	return out
}

// request sends one host command that carries no payload (snapshot, printpdf)
// and waits for its reply. Failures are returned unwrapped: the caller knows
// which tool it is answering for and adds that context itself.
func (s *Session) request(op string, timeout time.Duration) (evalReply, error) {
	s.touch()
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return evalReply{}, errors.New("session is closed")
	}
	s.seq++
	id := s.seq
	ch := make(chan evalReply, 1)
	s.pending[id] = &waiter{op: op, ch: ch}
	s.mu.Unlock()

	payload, err := json.Marshal(hostCmd{ID: id, Op: op})
	if err != nil {
		s.dropPending(id)
		return evalReply{}, err
	}
	s.wmu.Lock()
	_, werr := s.stdin.Write(append(payload, '\n'))
	s.wmu.Unlock()
	if werr != nil {
		s.dropPending(id)
		return evalReply{}, fmt.Errorf("write to host: %w", werr)
	}

	select {
	case r := <-ch:
		return r, r.err
	case <-s.done:
		s.dropPending(id) // page closed before the reply
		return evalReply{}, errors.New("page closed before the reply arrived")
	case <-time.After(timeout):
		s.dropPending(id)
		return evalReply{}, fmt.Errorf("timed out after %s", timeout)
	}
}

// snapshot asks the page host to rasterize itself. macOS is the only backend
// that implements it; everywhere else this returns errSnapshotUnsupported and
// the caller captures the window instead.
func (s *Session) snapshot() ([]byte, error) {
	r, err := s.request("snapshot", 30*time.Second)
	if err != nil {
		return nil, fmt.Errorf("h5_screenshot: %w", err)
	}
	if len(r.png) == 0 {
		return nil, errors.New("h5_screenshot: host returned an empty image")
	}
	return r.png, nil
}

// snapshotCached is snapshot() with the unsupported answer memoised. The first
// call probes the host; when it reports errSnapshotUnsupported, every later
// call returns that immediately instead of repeating the round-trip.
func (s *Session) snapshotCached() ([]byte, error) {
	s.snapMu.Lock()
	checked, ok := s.snapChecked, s.snapOK
	s.snapMu.Unlock()
	if checked && !ok {
		return nil, errSnapshotUnsupported
	}
	png, err := s.snapshot()
	s.snapMu.Lock()
	s.snapChecked = true
	s.snapOK = err == nil
	s.snapMu.Unlock()
	return png, err
}

// printPDF asks the page host to print itself. macOS is the only backend that
// implements it; everywhere else this returns errPrintUnsupported and the
// caller rasterizes instead.
func (s *Session) printPDF() ([]byte, error) {
	r, err := s.request("printpdf", 60*time.Second)
	if err != nil {
		return nil, fmt.Errorf("h5_pdf: %w", err)
	}
	if len(r.pdf) == 0 {
		return nil, errors.New("h5_pdf: host returned an empty document")
	}
	return r.pdf, nil
}

// Screenshot captures the page as PNG.
//
// Three things have to be true, and each has its own message because they are
// fixed in different ways: the page must be drawn in a window (visible), the
// host must own its display (so the capture is that page, not a desktop), and
// the platform must be able to grab pixels at all.
func (s *Session) Screenshot() ([]byte, error) {
	// Native first: on macOS the page can rasterize itself, so no window and no
	// display ownership are needed.
	if png, err := s.snapshot(); err == nil {
		return png, nil
	} else if !errors.Is(err, errSnapshotUnsupported) {
		return nil, err
	}

	if !s.visible {
		return nil, errors.New("h5_screenshot: page is hidden; open it with \"visible\": true to capture it")
	}
	s.mu.Lock()
	display, own := s.display, s.own
	s.mu.Unlock()
	if err := captureSupported(own, display); err != nil {
		return nil, fmt.Errorf("h5_screenshot: %w", err)
	}
	// A freshly ready page has layout but may not have painted: two animation
	// frames plus a settle beat is enough for WebKit to put pixels on screen.
	_, _ = s.Eval(context.Background(),
		"new Promise(r => requestAnimationFrame(() => requestAnimationFrame(() => r(1))))",
		2*time.Second)
	time.Sleep(120 * time.Millisecond)
	// The window belongs to the page host process, not to us: hand its pid to
	// the platform capture instead of asking for "our" window.
	var pid uint32
	if s.cmd != nil && s.cmd.Process != nil {
		pid = uint32(s.cmd.Process.Pid)
	}
	return capturePNG(display, pid)
}

// CaptureFrame grabs one frame as a decoded image for live streaming. It is
// Screenshot() minus the rAF double-wait and 120ms settle — those guarantee a
// single screenshot never comes back blank, but a continuous stream wants the
// fastest honest capture — and, unlike Screenshot, it does not require the
// page to be visible: only that the host owns its display, so a headless
// session on its private Xvfb can be captured too. It also skips the PNG
// round-trip (capture → encode → decode) the screenshot path needs, so the
// stream source can convert pixels straight to I420.
func (s *Session) CaptureFrame() (image.Image, error) {
	// Native first: on macOS the page rasterizes itself, so no window and no
	// display ownership are needed.
	if png, err := s.snapshotCached(); err == nil {
		img, _, derr := image.Decode(bytes.NewReader(png))
		return img, derr
	} else if !errors.Is(err, errSnapshotUnsupported) {
		return nil, err
	}

	s.mu.Lock()
	display, own := s.display, s.own
	s.mu.Unlock()
	if err := captureSupported(own, display); err != nil {
		return nil, fmt.Errorf("h5_capture: %w", err)
	}
	var pid uint32
	if s.cmd != nil && s.cmd.Process != nil {
		pid = uint32(s.cmd.Process.Pid)
	}
	return captureFrame(display, pid)
}

// SetLastScreenshot remembers the most recent capture, so it can be read back
// as a resource instead of only through the tool result.
func (s *Session) SetLastScreenshot(png []byte) {
	s.shotMu.Lock()
	defer s.shotMu.Unlock()
	s.shotPNG = png
	s.shotAt = time.Now()
}

// LastScreenshot returns the most recent capture and when it was taken.
func (s *Session) LastScreenshot() ([]byte, time.Time, bool) {
	s.shotMu.Lock()
	defer s.shotMu.Unlock()
	if s.shotPNG == nil {
		return nil, time.Time{}, false
	}
	return s.shotPNG, s.shotAt, true
}

// PDF renders the page into a single-page PDF and reports whether the result
// is vector.
//
// Native print first: macOS can print the page, and that document keeps text as
// text and covers the whole scrollable page. Everywhere else the honest option
// is still a raster capture (see encodePDF), so the same call falls back to it
// and says so. The bool is what stops the caller from calling a picture of a
// page a printed page.
func (s *Session) PDF() ([]byte, bool, error) {
	if doc, err := s.printPDF(); err == nil {
		s.setPDF(doc)
		return doc, true, nil
	} else if !errors.Is(err, errPrintUnsupported) {
		return nil, false, err
	}

	capture, err := s.Screenshot()
	if err != nil {
		return nil, false, err
	}
	img, _, err := image.Decode(bytes.NewReader(capture))
	if err != nil {
		return nil, false, fmt.Errorf("h5_pdf: decode capture: %w", err)
	}
	doc, err := encodePDF(img, 92)
	if err != nil {
		return nil, false, err
	}
	s.setPDF(doc)
	return doc, false, nil
}

// setPDF remembers the document so it can be read back as a resource.
func (s *Session) setPDF(doc []byte) {
	s.shotMu.Lock()
	s.pdfDoc = doc
	s.shotMu.Unlock()
}

// LastPDF returns the most recent PDF export.
func (s *Session) LastPDF() ([]byte, bool) {
	s.shotMu.Lock()
	defer s.shotMu.Unlock()
	if s.pdfDoc == nil {
		return nil, false
	}
	return s.pdfDoc, true
}

// Target is the page this session opened.
func (s *Session) Target() string { return s.target }

// NewDetached returns a Session that is not connected to any host process,
// for callers — notably tests — that exercise session bookkeeping (touch,
// alive/dead state, store sweeps) without booting a real browser. It has no
// process, so Close is a no-op. alive selects whether the session models a
// live host (open done channel) or one that has already exited (closed done
// channel).
func NewDetached(target string, alive bool) *Session {
	s := &Session{
		target:  target,
		created: time.Now(),
		pending: map[int]*waiter{},
		done:    make(chan struct{}),
	}
	if !alive {
		s.doneOnce.Do(func() { close(s.done) })
	}
	return s
}

// Close stops the page host. Safe to call twice.
func (s *Session) Close() error {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return nil
	}
	s.closed = true
	s.mu.Unlock()

	// A detached session (NewDetached) has no host process to signal or kill.
	if s.cmd == nil || s.cmd.Process == nil {
		if s.stdin != nil {
			_ = s.stdin.Close()
		}
		return nil
	}

	select {
	case <-s.done:
	default:
		s.wmu.Lock()
		_, _ = s.stdin.Write([]byte("{\"op\":\"close\"}\n"))
		s.wmu.Unlock()
		select {
		case <-s.done:
		case <-time.After(3 * time.Second):
			_ = s.cmd.Process.Kill()
		}
	}
	_ = s.stdin.Close()
	return reaper.Wait(s.cmd)
}

// EnvFromHost reads the env blob the parent passed on the command line.
func EnvFromHost() (map[string]string, bool) {
	blob := os.Getenv("RUNVM_HOST_ENV")
	ephemeral := os.Getenv("RUNVM_EPHEMERAL") == "1"
	if blob == "" {
		return map[string]string{}, ephemeral
	}
	var env map[string]string
	if err := json.Unmarshal([]byte(blob), &env); err != nil {
		return map[string]string{}, ephemeral
	}
	return env, ephemeral
}
