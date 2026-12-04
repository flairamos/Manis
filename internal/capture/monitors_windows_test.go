//go:build windows

package capture

import "testing"

func TestMonitors(t *testing.T) {
	c, err := New()
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	ms := c.Monitors()
	if len(ms) == 0 {
		t.Fatal("no monitors reported")
	}
	primary := 0
	for _, m := range ms {
		if m.W <= 0 || m.H <= 0 {
			t.Fatalf("monitor %d has invalid size %dx%d", m.Index, m.W, m.H)
		}
		if m.Primary {
			primary++
		}
	}
	if primary != 1 {
		t.Fatalf("primary monitors = %d, want 1", primary)
	}
	vr := c.VirtualRect()
	if vr.W <= 0 || vr.H <= 0 {
		t.Fatalf("invalid virtual rect %+v", vr)
	}
	t.Logf("monitors=%d virtual=%+v", len(ms), vr)
}
