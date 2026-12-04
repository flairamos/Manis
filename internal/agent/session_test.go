package agent

import (
	"path/filepath"
	"testing"
)

func TestSafePath(t *testing.T) {
	root := t.TempDir()
	s := &agentSession{a: &Agent{cfg: Config{FileRoot: root}}}

	got, err := s.safePath(`docs\a.txt`)
	if err != nil {
		t.Fatal(err)
	}
	want := filepath.Join(root, "docs", "a.txt")
	if got != want {
		t.Fatalf("got %q want %q", got, want)
	}
	for _, bad := range []string{"../secret", `..\secret`, `C:\Windows\win.ini`} {
		if _, err := s.safePath(bad); err == nil {
			t.Fatalf("accepted unsafe path %q", bad)
		}
	}
}
