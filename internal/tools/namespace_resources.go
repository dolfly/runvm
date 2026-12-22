package tools

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"time"

	"github.com/dolfly/runvm/internal/android"
	"github.com/dolfly/runvm/internal/mcp"
	"github.com/dolfly/runvm/internal/namespace"
	"github.com/dolfly/runvm/internal/persist"
)

// registerNamespaceResources adds the reserved system paths that the
// namespace consolidation introduces (DO-715): resources, monitor, sessions,
// profiles, flags and gpu. status and tools are registered in registerCatalog
// alongside the tools. Every one is read-only and returns live JSON/metadata.
func (s *Set) registerNamespaceResources(srv *mcp.Server) {
	srv.AddResource(mcp.Resource{
		URI:         "runvm://resources",
		Name:        "Resource overview",
		Description: "The runvm:// namespace: reserved system paths and the files prefix, grouped.",
		MimeType:    "application/json",
		Read: func(context.Context) (any, error) {
			return s.resourcesOverview(), nil
		},
	})

	srv.AddResource(mcp.Resource{
		URI:         "runvm://monitor",
		Name:        "Monitor metrics",
		Description: "Live session and call counters. The cumulative counters are reserved here and filled in by the metrics task.",
		MimeType:    "application/json",
		Read: func(context.Context) (any, error) {
			return s.monitorData(), nil
		},
	})

	srv.AddResource(mcp.Resource{
		URI:         "runvm://sessions",
		Name:        "Sessions",
		Description: "Live session details plus the reclaimed history.",
		MimeType:    "application/json",
		Read: func(context.Context) (any, error) {
			return s.sessionsData(), nil
		},
	})

	srv.AddResource(mcp.Resource{
		URI:         "runvm://profiles",
		Name:        "Browser profiles",
		Description: "Browser profile metadata only — names, directories, sizes and live sessions. Never cookie or localStorage contents.",
		MimeType:    "application/json",
		Read: func(ctx context.Context) (any, error) {
			return s.profilesData()
		},
	})

	srv.AddResource(mcp.Resource{
		URI:         "runvm://flags",
		Name:        "Runtime flags",
		Description: "Runtime configuration values. Read-only here; runtime mutation lands in the flags task.",
		MimeType:    "application/json",
		Read: func(context.Context) (any, error) {
			return s.flagsData(), nil
		},
	})

	srv.AddResource(mcp.Resource{
		URI:         "runvm://gpu",
		Name:        "Backend capability",
		Description: "Backend capability and asset status (android/ios/h5), read-only.",
		MimeType:    "application/json",
		Read: func(context.Context) (any, error) {
			return s.gpuData(), nil
		},
	})
}

// resourcesOverview is the runvm://resources document: the namespace layout in
// one place. It is a stable overview; the full grouped directory is what
// resources/list returns under its "namespaces" field.
func (s *Set) resourcesOverview() map[string]any {
	return map[string]any{
		"scheme":      namespace.Scheme + "://",
		"description": "runvm resource namespace (mirrors chrome://): reserved system paths are read-only live JSON; files/ maps onto real filesystem roots.",
		"namespaces":  namespace.Overview(),
		"files": map[string]any{
			namespace.FilesUser:     namespace.CanonicalFilesURI(namespace.FilesUser, "<path>") + " -> RUNVM_RESOURCES_DIR (writable)",
			namespace.FilesArtifact: namespace.CanonicalFilesURI(namespace.FilesArtifact, "<source>/<path>") + " -> <data_dir>/artifacts (business output)",
		},
	}
}

// monitorData is the runvm://monitor document. The live session count and the
// reclaim count are real; the cumulative counters are reserved placeholders
// that the metrics task fills in.
func (s *Set) monitorData() map[string]any {
	return map[string]any{
		"active_sessions": s.Android.Len() + s.IOS.Len() + s.H5.Len(),
		"total_sessions":  0, // reserved: filled by the metrics task
		"total_calls":     0, // reserved: filled by the metrics task
		"reclaimed":       len(s.reclaimedSnapshot()),
	}
}

// sessionsData is the runvm://sessions document: the same live session details
// runvm_status reports, plus the reclaimed history.
func (s *Set) sessionsData() map[string]any {
	return map[string]any{
		"sessions": map[string]any{
			"android": s.androidDetails(),
			"ios":     s.IOS.IDs(),
			"h5":      s.h5Details(),
		},
		"reclaimed": s.reclaimedSnapshot(),
	}
}

// gpuData is the runvm://gpu document: backend capability and asset status,
// deliberately lightweight and read-only (it never probes hardware).
func (s *Set) gpuData() map[string]any {
	assets := android.AssetsDir()
	return map[string]any{
		"android": map[string]any{
			"sessions":  s.Android.Len(),
			"assets":    assets,
			"assets_ok": android.AssetsPresent(assets),
		},
		"ios": map[string]any{
			"sessions": s.IOS.Len(),
			"scope":    "macho arm64 dylibs; no JNI, no bionic, no libSystem",
		},
		"h5": map[string]any{
			"sessions": s.H5.Len(),
		},
	}
}

// flagsData is the runvm://flags document: the runtime configuration values.
// It is a read-only snapshot here; the flags task adds the full list, the
// mutability/persistence annotations and the dynamic-modification path.
func (s *Set) flagsData() map[string]any {
	return map[string]any{
		"flags": []map[string]any{
			{"name": "max_sessions", "value": s.Limits.MaxSessions},
			{"name": "idle_timeout", "value": s.Limits.IdleTimeout.String()},
		},
	}
}

// profilesData lists browser profile metadata, never profile contents. A
// profile directory holds a live login, so only its name, path, size, last
// modification and the sessions currently using it are exposed.
func (s *Set) profilesData() ([]map[string]any, error) {
	out := make([]map[string]any, 0)
	if s.Persist == nil {
		return out, nil
	}
	root := filepath.Join(s.Persist.Dir(), persist.ProfilesSubdir)
	entries, err := os.ReadDir(root)
	if err != nil {
		if os.IsNotExist(err) {
			return out, nil
		}
		return nil, err
	}
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		name := e.Name()
		dir := filepath.Join(root, name)
		info, err := os.Stat(dir)
		if err != nil {
			continue
		}
		out = append(out, map[string]any{
			"name":            name,
			"directory":       dir,
			"size_bytes":      dirSize(dir),
			"last_modified":   info.ModTime().UTC().Format(time.RFC3339),
			"active_sessions": s.profileSessions(name),
			"persistent":      true,
		})
	}
	sort.Slice(out, func(i, j int) bool { return out[i]["name"].(string) < out[j]["name"].(string) })
	return out, nil
}

// profileSessions counts the live h5 sessions using a given profile.
func (s *Set) profileSessions(name string) int {
	n := 0
	for _, id := range s.H5.IDs() {
		sess, ok := s.H5.Get(id)
		if ok && sess.Profile() == name {
			n++
		}
	}
	return n
}

// dirSize sums the regular files under dir, skipping symlinks (which may point
// outside and must not be followed). It is metadata (a byte count), not a read
// of any profile content.
func dirSize(dir string) int64 {
	var total int64
	_ = filepath.WalkDir(dir, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if d.Type()&os.ModeSymlink != 0 {
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		if d.IsDir() {
			return nil
		}
		if info, err := d.Info(); err == nil {
			total += info.Size()
		}
		return nil
	})
	return total
}

// landArtifact persists a business output (a screenshot or PDF) under
// files/artifact/<source>/<session>/. It is best-effort: the functional entry
// (runvm://screenshot/<session>, runvm://pdf/<session>) still reads the latest
// from memory, so a landing failure never hides the output.
func (s *Set) landArtifact(source, session, ext string, data []byte) {
	if s.Artifacts == nil {
		return
	}
	name := fmt.Sprintf("%s/%s/%d.%s", source, session, time.Now().UnixNano(), ext)
	if _, err := s.Artifacts.Write(name, data); err != nil {
		// Landing is a durability nicety, not a correctness requirement.
		_ = err
	}
}
