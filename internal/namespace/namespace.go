// Package namespace defines the runvm:// resource namespace. The top level is
// four categories, agreed with dolfly (DO-715): user, resources, agent and
// system. Every URI is resolved through here, so the MCP catalog, the console
// resource browser and the artifact landing all agree on one layout.
//
//	runvm://
//	├── user/        user files (upload/edit)         — old runvm://files/<path> ≡ runvm://user/<path>
//	├── resources/   business output (referenceable)  — screenshot/<session>, pdf/<session>
//	├── agent/       agent capabilities (read-only)   — tools/, prompts/
//	└── system/      system built-ins (read-only)     — status, monitor, sessions, profiles, flags, gpu
package namespace

import "strings"

const (
	// Scheme is the runvm:// URI scheme.
	Scheme = "runvm"

	// The four top-level heads.
	HeadUser      = "user"
	HeadResources = "resources"
	HeadAgent     = "agent"
	HeadSystem    = "system"

	// Resource sources under resources/.
	SourceScreenshot = "screenshot"
	SourcePDF        = "pdf"
)

// SystemReserved are the read-only built-ins under system/, in presentation
// order.
var SystemReserved = []string{"status", "monitor", "sessions", "profiles", "flags", "gpu"}

// AgentReserved are the read-only capabilities under agent/, in presentation
// order.
var AgentReserved = []string{"tools", "prompts"}

// ResourceSources are the business-output sources under resources/, in
// presentation order.
var ResourceSources = []string{SourceScreenshot, SourcePDF}

// Heads returns the four top-level heads in presentation order.
func Heads() []string { return []string{HeadUser, HeadResources, HeadAgent, HeadSystem} }

// Kind classifies a resolved URI.
type Kind int

const (
	// KindUnknown is a non-runvm:// URI or an unrecognised head.
	KindUnknown Kind = iota
	// KindUser is a writable user file (runvm://user/<path>).
	KindUser
	// KindResource is a business output (runvm://resources/<source>/<path>).
	KindResource
	// KindAgent is a read-only capability (runvm://agent/<name>).
	KindAgent
	// KindSystem is a read-only built-in (runvm://system/<name>).
	KindSystem
)

// Parts is a parsed, canonical runvm:// URI: the canonical head and the
// /-separated remainder after it.
type Parts struct {
	Head string
	Rest string
}

// URI renders the canonical URI for p.
func (p Parts) URI() string {
	if p.Rest == "" {
		return Scheme + "://" + p.Head
	}
	return Scheme + "://" + p.Head + "/" + p.Rest
}

// Resolve parses uri and normalises the legacy aliases to their canonical
// head:
//
//	files/<path>        -> user/<path>
//	status              -> system/status
//	tools               -> agent/tools
//	screenshot/<session> -> resources/screenshot/<session>
//	pdf/<session>       -> resources/pdf/<session>
//
// It returns ok=false for anything that is not a runvm:// URI with a recognised
// head. Resolve is idempotent: a canonical URI resolves to itself.
func Resolve(uri string) (Parts, Kind, bool) {
	head, rest, ok := split(uri)
	if !ok {
		return Parts{}, KindUnknown, false
	}
	switch head {
	case "files":
		head = HeadUser
	case "status":
		head, rest = HeadSystem, join("status", rest)
	case "tools":
		head, rest = HeadAgent, join("tools", rest)
	case SourceScreenshot:
		head, rest = HeadResources, join(SourceScreenshot, rest)
	case SourcePDF:
		head, rest = HeadResources, join(SourcePDF, rest)
	}
	p := Parts{Head: head, Rest: rest}
	switch head {
	case HeadUser:
		return p, KindUser, true
	case HeadResources:
		return p, KindResource, true
	case HeadAgent:
		return p, KindAgent, true
	case HeadSystem:
		return p, KindSystem, true
	default:
		return Parts{}, KindUnknown, false
	}
}

// Key returns the namespace grouping key for a resolved URI: the canonical
// head. The console tree groups by it; the finer sub-path (screenshot/pdf,
// tools/prompts, status/…) is carried in Rest.
func Key(p Parts) string { return p.Head }

// ResourceSource splits a resources/ remainder into its source (screenshot or
// pdf) and the path after it (the session, optionally followed by a landed
// file name). ok=false when the head is not resources/ or the source is
// unknown.
func ResourceSource(p Parts) (source, path string, ok bool) {
	if p.Head != HeadResources || p.Rest == "" {
		return "", "", false
	}
	seg := p.Rest
	tail := ""
	if i := strings.IndexByte(seg, '/'); i >= 0 {
		seg = seg[:i]
		tail = strings.TrimPrefix(p.Rest[i+1:], "/")
	}
	switch seg {
	case SourceScreenshot, SourcePDF:
		return seg, tail, true
	default:
		return "", "", false
	}
}

// CanonicalURI returns the canonical URI for a head + remainder.
func CanonicalURI(head, rest string) string { return Parts{Head: head, Rest: rest}.URI() }

// Group describes one top-level namespace group for the overview and the
// console tree. Kind is "files" (a browsable file tree: user, resources) or
// "readonly" (a list of read-only sub-nodes: agent, system).
type Group struct {
	Name     string   `json:"name"`
	Kind     string   `json:"kind"`
	Writable bool     `json:"writable"`
	Children []string `json:"children,omitempty"`
}

// Overview returns the four groups in presentation order. agent and system
// carry their sub-node names; resources carries its two sources.
func Overview() []Group {
	return []Group{
		{Name: HeadUser, Kind: "files", Writable: true},
		{Name: HeadResources, Kind: "files", Children: append([]string(nil), ResourceSources...)},
		{Name: HeadAgent, Kind: "readonly", Children: append([]string(nil), AgentReserved...)},
		{Name: HeadSystem, Kind: "readonly", Children: append([]string(nil), SystemReserved...)},
	}
}

// split parses uri into its first path segment and the remainder, or ok=false
// when it is not a runvm:// URI with a non-empty head.
func split(uri string) (head, rest string, ok bool) {
	const prefix = Scheme + "://"
	if !strings.HasPrefix(uri, prefix) {
		return "", "", false
	}
	r := strings.TrimPrefix(uri, prefix)
	r = strings.TrimPrefix(r, "/")
	if r == "" {
		return "", "", false
	}
	head = r
	if i := strings.IndexByte(r, '/'); i >= 0 {
		head = r[:i]
		rest = strings.TrimPrefix(r[i+1:], "/")
	}
	if head == "" {
		return "", "", false
	}
	return head, rest, true
}

func join(a, b string) string {
	if b == "" {
		return a
	}
	return a + "/" + b
}
