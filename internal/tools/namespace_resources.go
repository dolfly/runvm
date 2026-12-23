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
	"github.com/dolfly/runvm/internal/persist"
)

// registerNamespaceResources adds the system built-ins (system/) and the agent
// capabilities (agent/prompts) that the namespace consolidation introduces
// (DO-715). system/status and agent/tools are registered in registerCatalog
// next to the tools; every one here is read-only and returns live JSON.
func (s *Set) registerNamespaceResources(srv *mcp.Server) {
	srv.AddResource(mcp.Resource{
		URI:         "runvm://system/monitor",
		Name:        "Monitor metrics",
		Description: "Live session and call counters. The cumulative counters are reserved here and filled in by the metrics task.",
		MimeType:    "application/json",
		Read: func(context.Context) (any, error) {
			return s.monitorData(), nil
		},
	})

	srv.AddResource(mcp.Resource{
		URI:         "runvm://system/sessions",
		Name:        "Sessions",
		Description: "Live session details plus the reclaimed history.",
		MimeType:    "application/json",
		Read: func(context.Context) (any, error) {
			return s.sessionsData(), nil
		},
	})

	srv.AddResource(mcp.Resource{
		URI:         "runvm://system/profiles",
		Name:        "Browser profiles",
		Description: "Browser profile metadata only — names, directories, sizes and live sessions. Never cookie or localStorage contents.",
		MimeType:    "application/json",
		Read: func(ctx context.Context) (any, error) {
			return s.profilesData()
		},
	})

	srv.AddResource(mcp.Resource{
		URI:         "runvm://system/flags",
		Name:        "Runtime flags",
		Description: "Runtime configuration values with type, mutability (runtime|restart|locked) and persistence annotations. Runtime-editable flags can be changed through the console.",
		MimeType:    "application/json",
		Read: func(context.Context) (any, error) {
			return s.flagsData(), nil
		},
	})

	srv.AddResource(mcp.Resource{
		URI:         "runvm://system/gpu",
		Name:        "Backend capability",
		Description: "Backend capability and asset status (android/ios/h5), read-only.",
		MimeType:    "application/json",
		Read: func(context.Context) (any, error) {
			return s.gpuData(), nil
		},
	})

	srv.AddResource(mcp.Resource{
		URI:         "runvm://agent/prompts",
		Name:        "Prompts",
		Description: "The parameterised prompt templates this server exposes.",
		MimeType:    "application/json",
		Read: func(context.Context) (any, error) {
			prompts := make([]map[string]any, 0)
			for _, p := range srv.Prompts() {
				entry := map[string]any{"name": p.Name, "description": p.Description}
				if len(p.Arguments) > 0 {
					entry["arguments"] = p.Arguments
				}
				prompts = append(prompts, entry)
			}
			return map[string]any{"prompts": prompts}, nil
		},
	})
}

// monitorData is the runvm://system/monitor document: the live session count,
// the cumulative session/call counters this process has accumulated (DO-717),
// and the monotonic reclaim counter.
func (s *Set) monitorData() map[string]any {
	m := s.metricsSnapshot()
	return map[string]any{
		"active_sessions": s.Android.Len() + s.IOS.Len() + s.H5.Len(),
		"total_sessions":  m.TotalSessions,
		"total_calls":     m.TotalCalls,
		"reclaimed":       m.TotalReclaimed,
	}
}

// sessionsData is the runvm://system/sessions document: the same live session
// details runvm_status reports, plus the reclaimed history.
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

// gpuData is the runvm://system/gpu document: backend capability and asset
// status, deliberately lightweight and read-only (it never probes hardware).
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
		size, stale := s.profileSize(dir)
		out = append(out, map[string]any{
			"name":            name,
			"directory":       dir,
			"size_bytes":      size,
			"size_stale":      stale,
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

// profileSizeTTL bounds how long a cached profile size is served before it is
// recomputed. Browser profiles overwrite SQLite/WAL files in place, so the
// directory mtime does not move and cannot serve as a cheap invalidation
// signal; a short TTL bounds how stale the byte count can be.
const profileSizeTTL = 5 * time.Second

// profileSizeCacheEntry is one cached profile byte count and the time it was
// computed, keyed by the profile directory path.
type profileSizeCacheEntry struct {
	size int64
	at   time.Time
}

// profileSize returns the byte count of dir for runvm://system/profiles,
// serving a cached value within the TTL so repeated reads do not walk a full
// profile tree. The bool reports whether the value is stale (served from the
// cache, possibly lagging the live directory).
func (s *Set) profileSize(dir string) (size int64, stale bool) {
	return s.profileSizeAt(dir, time.Now())
}

// profileSizeAt is profileSize with an explicit clock, so tests can exercise
// the cache-hit and invalidation paths deterministically.
func (s *Set) profileSizeAt(dir string, now time.Time) (size int64, stale bool) {
	s.profileSizeMu.Lock()
	if s.profileSizes == nil {
		s.profileSizes = make(map[string]profileSizeCacheEntry)
	}
	if e, ok := s.profileSizes[dir]; ok && now.Sub(e.at) < profileSizeTTL {
		size, stale = e.size, true
		s.profileSizeMu.Unlock()
		return size, stale
	}
	s.profileSizeMu.Unlock()

	size = dirSize(dir)

	s.profileSizeMu.Lock()
	s.profileSizes[dir] = profileSizeCacheEntry{size: size, at: now}
	s.profileSizeMu.Unlock()
	return size, false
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
// resources/<source>/<session>/ on disk (in the artifact store), exposed as
// runvm://resources/<source>/<session>/<file>. It is best-effort: the
// functional entry (runvm://resources/<source>/<session>) still reads the
// latest from memory, so a landing failure never hides the output.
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
