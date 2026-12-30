//go:build linux

package stream

import (
	"fmt"
	"sync"
	"unsafe"

	"github.com/ebitengine/purego"
)

// VP8 soft encoder over libvpx, loaded at runtime through purego exactly the
// way golem loads libunicorn and webframe loads WebKitGTK: the build stays
// CGO_ENABLED=0, and the native library is only resolved when the encoder
// starts. If libvpx is missing or the ABI does not line up, New returns an
// error and the hub falls back to an unavailableEncoder, so the stream fails
// loudly and audited instead of emitting a broken one.
//
// ABI note (see docs/live-view.md §4): the struct layouts below are allocated
// generously and only a handful of stable early fields are written; every
// other field is left to vpx_codec_enc_config_default. The one version-
// sensitive constant is the encoder ABI version passed to init_ver; it is
// probed at startup across a candidate list and a mismatch fails the encoder
// setup cleanly, rather than corrupting a stream.

const (
	vpxImgFmtI420 = 0x100 | 2 // VPX_IMG_FMT_PLANAR | 2
	vpxDLRealtime = 1         // VPX_DL_REALTIME
	vpxForceKF    = 1         // VPX_EFLAG_FORCE_KF

	// vpx_codec_err_t values we branch on.
	vpxCodecOK          = 0
	vpxCodecABIMismatch = 3
)

// vpxEncoder is one libvpx VP8 encoder instance.
type vpxEncoder struct {
	// mu serialises Encode against Close. The stream's send loop encodes while
	// the stream Close path destroys the codec; without the lock, vpx_codec_
	// destroy can run under an in-flight vpx_codec_encode (DO-807 F1).
	mu     sync.Mutex
	closed bool

	handle uintptr
	ctx    []byte // vpx_codec_ctx_t (opaque to us)
	cfg    []byte // vpx_codec_enc_cfg_t
	img    []byte // vpx_image_t, filled by vpx_img_wrap
	plane  []byte // tightly packed I420: Y | U | V

	w, h int
	n    uint64
	kf   uint64 // force a keyframe every kf frames (new viewers need one)
}

// vpxABICandidates are the VPX_ENCODER_ABI_VERSION values across the libvpx
// releases a deployment may ship, newest first. The ABI version is a build
// constant of the library (not exposed as a symbol), so the only reliable way
// to pick the right one is to probe: a mismatched version makes init_ver fail
// with VPX_CODEC_ABI_MISMATCH and we move to the next candidate.
var vpxABICandidates = []int32{30, 29, 28, 27, 26, 25, 24, 23, 22, 21, 20, 19, 18, 17, 16, 15, 14, 13, 12, 11, 10, 9, 8}

// libvpx sonames to try, newest first. The runtime image installs one of these;
// the fallback list keeps a locally-built binary working too.
var libvpxNames = []string{
	"libvpx.so.9", "libvpx.so.8", "libvpx.so.7", "libvpx.so.6", "libvpx.so.5", "libvpx.so",
}

// libvpx is loaded once per process and never Dlclosed. A stream's send loop
// and its Close path race into the same encoder, and unmapping the library
// while a vpx_codec_encode call is still executing segfaults the whole process
// (DO-807 F1, crash at encoder_vpx.go encode). The handle therefore lives for
// the process lifetime; individual codec contexts are still created per
// encoder and destroyed in Close.
var (
	vpxLibOnce   sync.Once
	vpxLibHandle uintptr
	vpxLibErr    error
)

// loadVPXLib resolves the libvpx handle once. On first use it walks the soname
// list and registers the symbol set against the first library that loads.
func loadVPXLib() (uintptr, error) {
	vpxLibOnce.Do(func() {
		var lastErr error
		for _, name := range libvpxNames {
			handle, err := purego.Dlopen(name, purego.RTLD_NOW)
			if err != nil {
				lastErr = err
				continue
			}
			if err := loadVPX(handle); err != nil {
				_ = purego.Dlclose(handle)
				lastErr = err
				continue
			}
			vpxLibHandle = handle
			return
		}
		if lastErr == nil {
			lastErr = ErrEncoderUnavailable
		}
		vpxLibErr = lastErr
	})
	return vpxLibHandle, vpxLibErr
}

// libvpx symbols, resolved once per process against the singleton handle.
var (
	vpxVp8Cx            func() uintptr
	vpxEncConfigDefault func(iface, cfg uintptr, usage uint32) int32
	vpxEncInitVer       func(ctx, iface, cfg uintptr, flags uint64, ver int32) int32
	vpxImgWrap          func(img uintptr, fmt int32, w, h, align uint32, data uintptr) uintptr
	vpxEncode           func(ctx, img uintptr, pts int64, duration, flags, deadline uint64) int32
	vpxGetCxData        func(ctx, iter uintptr) unsafe.Pointer
	vpxDestroy          func(ctx uintptr) int32
)

func loadVPX(handle uintptr) error {
	if err := registerLibFunc(&vpxVp8Cx, handle, "vpx_codec_vp8_cx"); err != nil {
		return err
	}
	if err := registerLibFunc(&vpxEncConfigDefault, handle, "vpx_codec_enc_config_default"); err != nil {
		return err
	}
	if err := registerLibFunc(&vpxEncInitVer, handle, "vpx_codec_enc_init_ver"); err != nil {
		return err
	}
	if err := registerLibFunc(&vpxImgWrap, handle, "vpx_img_wrap"); err != nil {
		return err
	}
	if err := registerLibFunc(&vpxEncode, handle, "vpx_codec_encode"); err != nil {
		return err
	}
	if err := registerLibFunc(&vpxGetCxData, handle, "vpx_codec_get_cx_data"); err != nil {
		return err
	}
	return registerLibFunc(&vpxDestroy, handle, "vpx_codec_destroy")
}

// registerLibFunc wraps purego.RegisterLibFunc, which panics when the symbol is
// missing; a missing libvpx symbol must fail the encoder setup, not the process.
func registerLibFunc(fptr any, handle uintptr, name string) (err error) {
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("symbol %s: %v", name, r)
		}
	}()
	purego.RegisterLibFunc(fptr, handle, name)
	return nil
}

// newVP8Encoder brings up a libvpx VP8 encoder at w×h (even dimensions), or
// returns an error explaining why it cannot (missing lib, ABI mismatch).
func newVP8Encoder(w, h, fps int) (VideoEncoder, error) {
	if fps <= 0 {
		fps = 15
	}
	handle, err := loadVPXLib()
	if err != nil {
		return nil, fmt.Errorf("stream: vp8 encoder: %w", err)
	}
	enc, err := initVPX(handle, w, h, fps)
	if err != nil {
		return nil, fmt.Errorf("stream: vp8 encoder init: %w", err)
	}
	return enc, nil
}

func initVPX(handle uintptr, w, h, fps int) (*vpxEncoder, error) {
	// Round to even; VP8 chroma is 2x2-subsampled.
	w = (w + 1) &^ 1
	h = (h + 1) &^ 1

	e := &vpxEncoder{
		handle: handle,
		ctx:    aligned(512, 16),
		cfg:    aligned(1024, 16),
		img:    aligned(512, 16),
		plane:  aligned(w*h*3/2, 32),
		w:      w,
		h:      h,
		kf:     uint64(fps * 2), // a keyframe at least every 2s
	}

	iface := vpxVp8Cx()
	if iface == 0 {
		return nil, fmt.Errorf("vpx_codec_vp8_cx returned null iface")
	}

	ctxPtr := slicePtr(e.ctx)
	cfgPtr := slicePtr(e.cfg)

	if rc := vpxEncConfigDefault(iface, cfgPtr, 0); rc != 0 {
		return nil, fmt.Errorf("vpx_codec_enc_config_default: rc=%d", rc)
	}

	// g_w @12, g_h @16, g_timebase struct @28 (num) / @32 (den),
	// g_lag_in_frames @44 — stable early fields of vpx_codec_enc_cfg_t.
	// Offsets verified against vpx_encoder.h; see the doc comment above.
	putU32(e.cfg, 12, uint32(w))
	putU32(e.cfg, 16, uint32(h))
	putU32(e.cfg, 28, 1)
	putU32(e.cfg, 32, uint32(fps))
	putU32(e.cfg, 44, 0) // no lookahead → low latency, one packet per frame

	// init_ver pins the ABI at compile time, so probe candidate versions until
	// one matches. A mismatch returns VPX_CODEC_ABI_MISMATCH and leaves ctx
	// untouched; we re-zero it and try the next.
	var lastRC int32
	initialized := false
	for _, ver := range vpxABICandidates {
		for i := range e.ctx {
			e.ctx[i] = 0
		}
		lastRC = vpxEncInitVer(ctxPtr, iface, cfgPtr, 0, ver)
		if lastRC == vpxCodecOK {
			initialized = true
			break
		}
		if lastRC != vpxCodecABIMismatch {
			break // not an ABI problem; a later version will fail the same way
		}
	}
	if !initialized {
		return nil, fmt.Errorf("vpx_codec_enc_init_ver: rc=%d (no matching ABI version)", lastRC)
	}

	// Smoke check: encode one frame at the configured resolution and read it
	// back. A wrong ABI or a broken lib fails here, not mid-stream.
	if _, _, err := e.encode(e.w, e.h, true); err != nil {
		e.Close()
		return nil, err
	}
	return e, nil
}

func (e *vpxEncoder) Codec() Codec { return CodecVP8 }

func (e *vpxEncoder) Encode(f Frame) ([]byte, bool, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.closed {
		return nil, false, errEncoderClosed
	}
	if err := e.pack(f); err != nil {
		return nil, false, err
	}
	forceKF := e.n == 0 || e.n%e.kf == 0
	data, key, err := e.encode(f.Width, f.Height, forceKF)
	e.n++
	return data, key, err
}

// pack copies a Frame's planar Y/U/V into the contiguous I420 buffer libvpx
// expects (Y, then U, then V, tightly packed).
func (e *vpxEncoder) pack(f Frame) error {
	ys := f.Width * f.Height
	uvs := ys / 4
	if len(f.Y) < ys || len(f.U) < uvs || len(f.V) < uvs || len(e.plane) < ys+2*uvs {
		return fmt.Errorf("vpx: frame %dx%d does not match encoder buffer", f.Width, f.Height)
	}
	copy(e.plane[:ys], f.Y[:ys])
	copy(e.plane[ys:ys+uvs], f.U[:uvs])
	copy(e.plane[ys+uvs:ys+2*uvs], f.V[:uvs])
	return nil
}

func (e *vpxEncoder) encode(w, h int, forceKF bool) ([]byte, bool, error) {
	ctxPtr := slicePtr(e.ctx)

	// vpx_img_wrap fills e.img to point into a tightly packed I420 buffer.
	imgPtr := vpxImgWrap(slicePtr(e.img), vpxImgFmtI420, uint32(w), uint32(h), 1, slicePtr(e.plane))
	if imgPtr == 0 {
		return nil, false, fmt.Errorf("vpx_img_wrap: null image")
	}

	var flags uint64
	if forceKF {
		flags = vpxForceKF
	}
	if rc := vpxEncode(ctxPtr, imgPtr, int64(e.n), 1, flags, vpxDLRealtime); rc != 0 {
		return nil, false, fmt.Errorf("vpx_codec_encode: rc=%d", rc)
	}

	// Drain the cx_data packet list. With g_lag_in_frames=0 and default stats
	// off, each encode emits exactly one frame packet; we copy every non-empty
	// packet so the logic stays correct even if a build emits an extra one.
	var iter [8]byte // vpx_codec_iter_t, zero-initialised = NULL
	iterPtr := uintptr(unsafe.Pointer(&iter[0]))
	var out []byte
	for {
		pktPtr := vpxGetCxData(ctxPtr, iterPtr)
		if pktPtr == nil {
			break
		}
		// vpx_codec_cx_pkt_t layout: kind @0 (4 bytes, padded), then the
		// frame union: buf @8, sz @16. Offsets verified against vpx_encoder.h.
		buf := *(*unsafe.Pointer)(unsafe.Add(pktPtr, 8)) // data.frame.buf
		sz := *(*uint64)(unsafe.Add(pktPtr, 16))         // data.frame.sz
		if buf != nil && sz > 0 {
			out = append(out, unsafe.Slice((*byte)(buf), int(sz))...)
		}
	}
	if len(out) == 0 {
		return nil, false, fmt.Errorf("vpx_codec_get_cx_data: no frame packet")
	}
	return out, forceKF, nil
}

func (e *vpxEncoder) Close() error {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.closed {
		return nil
	}
	e.closed = true
	if e.ctx != nil {
		_ = vpxDestroy(slicePtr(e.ctx))
		e.ctx = nil
	}
	// The libvpx handle is process-wide (see loadVPXLib) and must not be
	// Dlclosed: another stream, or an in-flight encode under e.mu, may still
	// need it.
	return nil
}

// slicePtr returns the address of a (non-empty) byte slice's first element.
func slicePtr(b []byte) uintptr {
	return uintptr(unsafe.Pointer(&b[0]))
}

func putU32(b []byte, off int, v uint32) {
	*(*uint32)(unsafe.Pointer(&b[off])) = v
}

// aligned returns a byte slice whose backing store starts on an align-byte
// boundary. The first returned byte is the aligned address.
func aligned(size, align int) []byte {
	raw := make([]byte, size+align)
	addr := uintptr(unsafe.Pointer(&raw[0]))
	pad := (uintptr(align) - addr%uintptr(align)) % uintptr(align)
	return raw[pad : pad+uintptr(size)]
}
