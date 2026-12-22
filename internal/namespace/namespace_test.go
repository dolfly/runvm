package namespace

import "testing"

func TestResolveCanonical(t *testing.T) {
	cases := []struct {
		uri  string
		head string
		rest string
		kind Kind
		ok   bool
	}{
		// user files
		{"runvm://user/a/b.txt", "user", "a/b.txt", KindUser, true},
		{"runvm://user", "user", "", KindUser, true},
		// resources (business output)
		{"runvm://resources/screenshot/h5-1", "resources", "screenshot/h5-1", KindResource, true},
		{"runvm://resources/screenshot/h5-1/123.png", "resources", "screenshot/h5-1/123.png", KindResource, true},
		{"runvm://resources/pdf/h5-2", "resources", "pdf/h5-2", KindResource, true},
		// agent
		{"runvm://agent/tools", "agent", "tools", KindAgent, true},
		{"runvm://agent/prompts", "agent", "prompts", KindAgent, true},
		// system
		{"runvm://system/status", "system", "status", KindSystem, true},
		{"runvm://system/gpu", "system", "gpu", KindSystem, true},
		// not runvm:// or empty
		{"http://x", "", "", KindUnknown, false},
		{"runvm://", "", "", KindUnknown, false},
		{"", "", "", KindUnknown, false},
		{"runvm://nope", "", "", KindUnknown, false},
	}
	for _, c := range cases {
		p, k, ok := Resolve(c.uri)
		if ok != c.ok {
			t.Errorf("Resolve(%q) ok = %v, want %v", c.uri, ok, c.ok)
			continue
		}
		if !ok {
			continue
		}
		if p.Head != c.head || p.Rest != c.rest || k != c.kind {
			t.Errorf("Resolve(%q) = {%q %q %v}, want {%q %q %v}", c.uri, p.Head, p.Rest, k, c.head, c.rest, c.kind)
		}
	}
}

func TestResolveLegacyAliases(t *testing.T) {
	cases := []struct {
		uri  string
		want string // canonical URI
	}{
		{"runvm://files/a/b.txt", "runvm://user/a/b.txt"},
		{"runvm://files/a.txt", "runvm://user/a.txt"},
		{"runvm://status", "runvm://system/status"},
		{"runvm://tools", "runvm://agent/tools"},
		{"runvm://screenshot/h5-1", "runvm://resources/screenshot/h5-1"},
		{"runvm://pdf/h5-2", "runvm://resources/pdf/h5-2"},
	}
	for _, c := range cases {
		p, _, ok := Resolve(c.uri)
		if !ok {
			t.Errorf("Resolve(%q) not ok", c.uri)
			continue
		}
		if got := p.URI(); got != c.want {
			t.Errorf("Resolve(%q).URI() = %q, want %q", c.uri, got, c.want)
		}
	}
}

func TestResolveIdempotent(t *testing.T) {
	for _, uri := range []string{
		"runvm://user/a.txt",
		"runvm://resources/screenshot/h5-1",
		"runvm://agent/tools",
		"runvm://system/status",
	} {
		p, _, ok := Resolve(uri)
		if !ok {
			t.Fatalf("Resolve(%q) not ok", uri)
		}
		if got := p.URI(); got != uri {
			t.Errorf("Resolve(%q).URI() = %q, want unchanged %q", uri, got, uri)
		}
	}
}

func TestResourceSource(t *testing.T) {
	cases := []struct {
		uri    string
		source string
		path   string
		ok     bool
	}{
		{"runvm://resources/screenshot/h5-1", "screenshot", "h5-1", true},
		{"runvm://resources/screenshot/h5-1/x.png", "screenshot", "h5-1/x.png", true},
		{"runvm://resources/pdf/h5-2", "pdf", "h5-2", true},
		{"runvm://resources/bogus/x", "", "", false},
		{"runvm://user/a", "", "", false},
	}
	for _, c := range cases {
		p, _, ok := Resolve(c.uri)
		if !ok {
			t.Errorf("Resolve(%q) not ok", c.uri)
			continue
		}
		source, path, ok := ResourceSource(p)
		if ok != c.ok || source != c.source || path != c.path {
			t.Errorf("ResourceSource(%q) = (%q, %q, %v), want (%q, %q, %v)", c.uri, source, path, ok, c.source, c.path, c.ok)
		}
	}
}

func TestOverview(t *testing.T) {
	groups := Overview()
	if len(groups) != 4 {
		t.Fatalf("Overview len = %d, want 4", len(groups))
	}
	byName := map[string]Group{}
	for _, g := range groups {
		byName[g.Name] = g
	}
	if !byName["user"].Writable || byName["user"].Kind != "files" {
		t.Errorf("user group = %+v", byName["user"])
	}
	if byName["resources"].Kind != "files" {
		t.Errorf("resources group = %+v", byName["resources"])
	}
	if byName["agent"].Kind != "readonly" || len(byName["agent"].Children) != 2 {
		t.Errorf("agent group = %+v", byName["agent"])
	}
	if byName["system"].Kind != "readonly" || len(byName["system"].Children) != len(SystemReserved) {
		t.Errorf("system group = %+v", byName["system"])
	}
	// Order: user, resources, agent, system.
	if groups[0].Name != "user" || groups[1].Name != "resources" || groups[2].Name != "agent" || groups[3].Name != "system" {
		t.Errorf("overview order = %v", groups)
	}
}
