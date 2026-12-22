// Package namespace defines the runvm:// resource namespace: the set of
// reserved system paths (read-only, live JSON/metadata) and the files prefix
// that maps onto real filesystem roots. It is the single place that knows
// which runvm:// URIs exist and how they are classified, so the MCP catalog,
// the console resource browser and the artifact landing all agree.
//
// The scheme mirrors chrome://: the first path segment selects a namespace,
// everything after it is the path inside that namespace.
package namespace

import "strings"

const (
	// Scheme is the runvm:// URI scheme.
	Scheme = "runvm"

	// FilesHead is the unified files prefix. Every real on-disk file is
	// addressed under it, either as user content or as a business artifact.
	FilesHead = "files"

	// FilesUser and FilesArtifact are the two sub-namespaces of FilesHead.
	FilesUser     = "user"
	FilesArtifact = "artifact"

	// ScreenshotHead and PDFHead are functional entry points that read the
	// most recent output of a session. They are not files and not in the
	// reserved list: they are shortcuts onto the latest artifact.
	ScreenshotHead = "screenshot"
	PDFHead        = "pdf"
)

// Reserved is the canonical list of system reserved paths, in presentation
// order. Every one is read-only and returns live JSON/metadata. Adding one
// here makes it appear in the namespace overview and the console tree; its
// data provider is registered by the catalog.
var Reserved = []string{
	"status",
	"resources",
	"monitor",
	"sessions",
	"profiles",
	"tools",
	"flags",
	"gpu",
}

// Kind classifies a runvm:// URI family.
type Kind int

const (
	// KindUnknown is anything that does not parse as a runvm:// URI or is not
	// a recognised namespace.
	KindUnknown Kind = iota
	// KindSystem is a reserved system path (read-only, live JSON).
	KindSystem
	// KindFilesUser is a writable user file (runvm://files/user/<path>).
	KindFilesUser
	// KindFilesArtifact is a business output (runvm://files/artifact/<source>/<path>).
	KindFilesArtifact
	// KindFunctional is a latest-output shortcut (screenshot/pdf).
	KindFunctional
)

// Parts is a parsed runvm:// URI: the namespace head and the path after it.
type Parts struct {
	Head string // first path segment, e.g. "files" or "status"
	Rest string // remainder, /-separated, no leading slash
}

// Parse splits uri into its namespace head and the remainder. It returns
// ok=false for anything that is not a runvm:// URI with a non-empty head.
func Parse(uri string) (Parts, bool) {
	const prefix = Scheme + "://"
	if !strings.HasPrefix(uri, prefix) {
		return Parts{}, false
	}
	rest := strings.TrimPrefix(uri, prefix)
	rest = strings.TrimPrefix(rest, "/")
	if rest == "" {
		return Parts{}, false
	}
	head := rest
	path := ""
	if i := strings.IndexByte(rest, '/'); i >= 0 {
		head = rest[:i]
		path = strings.TrimPrefix(rest[i+1:], "/")
	}
	if head == "" {
		return Parts{}, false
	}
	return Parts{Head: head, Rest: path}, true
}

// IsReserved reports whether head is one of the reserved system paths.
func IsReserved(head string) bool {
	for _, r := range Reserved {
		if r == head {
			return true
		}
	}
	return false
}

// Classify maps a parsed URI to its namespace kind.
func Classify(p Parts) Kind {
	switch p.Head {
	case FilesHead:
		sub, _, ok := ResolveFiles(p)
		if !ok {
			return KindUnknown
		}
		if sub == FilesArtifact {
			return KindFilesArtifact
		}
		return KindFilesUser
	case ScreenshotHead, PDFHead:
		return KindFunctional
	default:
		if IsReserved(p.Head) {
			return KindSystem
		}
		return KindUnknown
	}
}

// ResolveFiles maps a files-family URI onto (sub-namespace, path). The legacy
// form files/<path> is an alias for files/user/<path>: runvm_upload and
// runvm_write keep returning the short form, and it must keep resolving to the
// same file. It returns ok=false when p.Head is not FilesHead.
func ResolveFiles(p Parts) (sub, path string, ok bool) {
	if p.Head != FilesHead {
		return "", "", false
	}
	if p.Rest == "" {
		return FilesUser, "", true
	}
	seg := p.Rest
	tail := ""
	if i := strings.IndexByte(seg, '/'); i >= 0 {
		seg = seg[:i]
		tail = strings.TrimPrefix(p.Rest[i+1:], "/")
	}
	switch seg {
	case FilesUser, FilesArtifact:
		return seg, tail, true
	default:
		// Legacy: files/<path> means files/user/<path>.
		return FilesUser, p.Rest, true
	}
}

// Key returns the grouping key for a parsed URI: the reserved head for system
// paths, "files:user" or "files:artifact" for files, and "screenshot"/"pdf"
// for functional entries. It returns "" when the URI is not recognised.
func Key(p Parts) string {
	switch Classify(p) {
	case KindSystem:
		return p.Head
	case KindFilesUser:
		return FilesHead + ":" + FilesUser
	case KindFilesArtifact:
		return FilesHead + ":" + FilesArtifact
	case KindFunctional:
		return p.Head
	default:
		return ""
	}
}

// CanonicalFilesURI returns the canonical runvm://files/<sub>/<path> URI for a
// file stored under sub (user or artifact).
func CanonicalFilesURI(sub, path string) string {
	if path == "" {
		return Scheme + "://" + FilesHead + "/" + sub
	}
	return Scheme + "://" + FilesHead + "/" + sub + "/" + path
}

// Descriptor describes one namespace group for the overview and the console
// tree. Kind is "system", "files" or "functional".
type Descriptor struct {
	Name     string `json:"name"`
	Kind     string `json:"kind"`
	Writable bool   `json:"writable"`
}

// Overview returns the canonical namespace descriptors in presentation order:
// the reserved system paths first, then the files prefix, then the functional
// entry points.
func Overview() []Descriptor {
	out := make([]Descriptor, 0, len(Reserved)+3)
	for _, r := range Reserved {
		out = append(out, Descriptor{Name: r, Kind: "system"})
	}
	out = append(out,
		Descriptor{Name: FilesHead, Kind: "files", Writable: true},
		Descriptor{Name: ScreenshotHead, Kind: "functional"},
		Descriptor{Name: PDFHead, Kind: "functional"},
	)
	return out
}
