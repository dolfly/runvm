package tools

import (
	"strings"
	"testing"
)

// QA cross-check cases (TO, DO-362): edge paths the dev tests don't cover.
func TestQAScreenshotMappingEdgeCases(t *testing.T) {
	// 1. dpr invalid (0/NaN) + pixel/css ratio differs → fallback measured ratio
	got := screenshotMapping(2000, 1000, 1000, 500, 0, 0, 0)
	if !strings.Contains(got, "x_视口 = x_像素 / 2") {
		t.Errorf("dpr=0 fallback should use measured ratio 2; got %q", got)
	}
	if strings.Contains(got, "DPR") {
		t.Errorf("dpr=0 must not print a DPR note; got %q", got)
	}

	// 2. Non-integer DPR (1.5): formula must carry the real factor
	got = screenshotMapping(1920, 1080, 1280, 720, 1.5, 0, 0)
	if !strings.Contains(got, "x_视口 = x_像素 / 1.5") || !strings.Contains(got, "（DPR 1.5）") {
		t.Errorf("dpr=1.5 must appear in formula and note; got %q", got)
	}

	// 3. Sizes equal but dpr≠1 (page lied / weird capture) → must NOT claim 坐标一致
	got = screenshotMapping(1280, 800, 1280, 800, 2, 0, 0)
	if strings.Contains(got, "坐标一致") {
		t.Errorf("equal sizes but dpr=2 must not claim 坐标一致; got %q", got)
	}

	// 4. Invalid inputs → explicit no-mapping message, never a fake formula
	for _, args := range [][4]int{{0, 0, 1280, 800}, {1280, 800, 0, 0}} {
		got = screenshotMapping(args[0], args[1], args[2], args[3], 1, 0, 0)
		if strings.Contains(got, "=") && strings.Contains(got, "/") {
			t.Errorf("invalid size %v must not emit a formula; got %q", args, got)
		}
		if !strings.Contains(got, "无法给出坐标换算") {
			t.Errorf("invalid size %v must say no mapping; got %q", args, got)
		}
	}

	// 5. Crop on x only: y must stay clean (no "+ 0")
	got = screenshotMapping(100, 50, 50, 25, 2, 10, 0)
	if !strings.Contains(got, "x_视口 = (x_像素 + 10) / 2") || !strings.Contains(got, "y_视口 = y_像素 / 2") {
		t.Errorf("asymmetric crop wrong; got %q", got)
	}
}

func TestQAH5ScreenshotDescriptionStatesMapping(t *testing.T) {
	srv, _ := New("test", Limits{})
	found := false
	for _, tool := range srv.Tools() {
		if tool.Name == "h5_screenshot" {
			found = true
			d := tool.Description
			if !strings.Contains(d, "pixel size") || !strings.Contains(d, "viewport") || !strings.Contains(d, "conversion") {
				t.Errorf("h5_screenshot description must state the mapping contract; got %q", d)
			}
		}
	}
	if !found {
		t.Fatal("h5_screenshot not registered")
	}
}
