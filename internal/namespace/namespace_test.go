package namespace

import "testing"

func TestParse(t *testing.T) {
	cases := []struct {
		uri  string
		head string
		rest string
		ok   bool
	}{
		{"runvm://status", "status", "", true},
		{"runvm://tools", "tools", "", true},
		{"runvm://files/user/a/b.txt", "files", "user/a/b.txt", true},
		{"runvm://files/a/b.txt", "files", "a/b.txt", true},
		{"runvm://files/artifact/screenshot/h5-1/x.png", "files", "artifact/screenshot/h5-1/x.png", true},
		{"runvm://screenshot/h5-1", "screenshot", "h5-1", true},
		{"runvm://pdf/h5-2", "pdf", "h5-2", true},
		{"runvm://gpu", "gpu", "", true},
		// not runvm://
		{"http://status", "", "", false},
		{"runvm://", "", "", false},
		{"runvm:///", "", "", false},
		{"", "", "", false},
	}
	for _, c := range cases {
		p, ok := Parse(c.uri)
		if ok != c.ok {
			t.Errorf("Parse(%q) ok = %v, want %v", c.uri, ok, c.ok)
			continue
		}
		if !ok {
			continue
		}
		if p.Head != c.head || p.Rest != c.rest {
			t.Errorf("Parse(%q) = {%q %q}, want {%q %q}", c.uri, p.Head, p.Rest, c.head, c.rest)
		}
	}
}

func TestResolveFiles(t *testing.T) {
	cases := []struct {
		uri  string
		sub  string
		path string
		ok   bool
	}{
		{"runvm://files/a.txt", "user", "a.txt", true},                // legacy alias
		{"runvm://files/docs/a.txt", "user", "docs/a.txt", true},      // legacy alias
		{"runvm://files/user/docs/a.txt", "user", "docs/a.txt", true}, // canonical user
		{"runvm://files/user", "user", "", true},                      // user root
		{"runvm://files", "user", "", true},                           // files root
		{"runvm://files/artifact/screenshot/h5-1/x.png", "artifact", "screenshot/h5-1/x.png", true},
		{"runvm://files/artifact", "artifact", "", true},
		{"runvm://status", "", "", false},                          // not files
		{"runvm://files/artifact2/x", "user", "artifact2/x", true}, // unknown sub → legacy user
	}
	for _, c := range cases {
		p, ok := Parse(c.uri)
		if !ok {
			t.Errorf("Parse(%q) not ok", c.uri)
			continue
		}
		sub, path, ok := ResolveFiles(p)
		if ok != c.ok || sub != c.sub || path != c.path {
			t.Errorf("ResolveFiles(%q) = (%q, %q, %v), want (%q, %q, %v)", c.uri, sub, path, ok, c.sub, c.path, c.ok)
		}
	}
}

func TestClassifyAndKey(t *testing.T) {
	cases := []struct {
		uri  string
		kind Kind
		key  string
	}{
		{"runvm://status", KindSystem, "status"},
		{"runvm://gpu", KindSystem, "gpu"},
		{"runvm://flags", KindSystem, "flags"},
		{"runvm://files/a.txt", KindFilesUser, "files:user"},
		{"runvm://files/user/a.txt", KindFilesUser, "files:user"},
		{"runvm://files/artifact/s/a.png", KindFilesArtifact, "files:artifact"},
		{"runvm://screenshot/h5-1", KindFunctional, "screenshot"},
		{"runvm://pdf/h5-1", KindFunctional, "pdf"},
		{"runvm://nope", KindUnknown, ""},
	}
	for _, c := range cases {
		p, ok := Parse(c.uri)
		if !ok {
			t.Errorf("Parse(%q) not ok", c.uri)
			continue
		}
		if got := Classify(p); got != c.kind {
			t.Errorf("Classify(%q) = %v, want %v", c.uri, got, c.kind)
		}
		if got := Key(p); got != c.key {
			t.Errorf("Key(%q) = %q, want %q", c.uri, got, c.key)
		}
	}
}

func TestCanonicalFilesURI(t *testing.T) {
	cases := []struct {
		sub, path, want string
	}{
		{"user", "a.txt", "runvm://files/user/a.txt"},
		{"artifact", "screenshot/h5-1/x.png", "runvm://files/artifact/screenshot/h5-1/x.png"},
		{"user", "", "runvm://files/user"},
	}
	for _, c := range cases {
		if got := CanonicalFilesURI(c.sub, c.path); got != c.want {
			t.Errorf("CanonicalFilesURI(%q, %q) = %q, want %q", c.sub, c.path, got, c.want)
		}
	}
}

func TestOverviewOrder(t *testing.T) {
	d := Overview()
	// Reserved paths come first, in order, then files + functional entries.
	if len(d) != len(Reserved)+3 {
		t.Fatalf("Overview len = %d, want %d", len(d), len(Reserved)+3)
	}
	for i, r := range Reserved {
		if d[i].Name != r || d[i].Kind != "system" || d[i].Writable {
			t.Errorf("Overview[%d] = %+v, want system %q read-only", i, d[i], r)
		}
	}
	files := d[len(Reserved)]
	if files.Name != "files" || files.Kind != "files" || !files.Writable {
		t.Errorf("files descriptor = %+v", files)
	}
	if d[len(Reserved)+1].Name != "screenshot" || d[len(Reserved)+2].Name != "pdf" {
		t.Errorf("functional descriptors out of order: %+v", d[len(Reserved):])
	}
}
