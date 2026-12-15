package workbench

import (
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/Lee-xeo/Claude-Cage/internal/cage"
	"github.com/Lee-xeo/Claude-Cage/internal/host"
)

func TestResourceAllocationSaveAndStartup(t *testing.T) {
	oldMem, oldCPU := host.MemGiB, host.CPUs
	oldAvailable, oldCommit := host.WindowsAvailableMemory, host.WindowsCommitAvailable
	t.Cleanup(func() { host.WindowsAvailableMemory, host.WindowsCommitAvailable = oldAvailable, oldCommit })
	host.WindowsAvailableMemory = func() uint64 { return 16 << 30 }
	host.WindowsCommitAvailable = func() (uint64, bool) { return 0, false }
	t.Cleanup(func() { host.MemGiB, host.CPUs = oldMem, oldCPU })
	host.MemGiB = func() int { return 24 }
	host.CPUs = func() int { return 10 }
	t.Setenv("AGENT_VM_HOST_SHARE", "2")
	s := testServer(t)
	check := func(memory, cpus int) {
		t.Helper()
		m, c, err := cage.ConfiguredResourceLimits(s.configPath)
		if err != nil || m != memory || c != cpus {
			t.Fatalf("startup limits = %d/%d, %v", m, c, err)
		}
	}
	check(8, 5)
	for _, body := range []string{
		`{"allocation":{"automatic":false,"memory_gib":0,"cpus":2}}`,
		`{"allocation":{"automatic":false,"memory_gib":13,"cpus":2}}`,
		`{"allocation":{"automatic":false,"memory_gib":4,"cpus":6}}`,
		`{"allocation":{"automatic":false,"memory_gib":4.5,"cpus":2}}`,
	} {
		if w := request(s, "POST", "/api/environment/resources", s.origin, body, true); w.Code == 200 {
			t.Fatalf("accepted invalid allocation: %s", body)
		}
		check(8, 5)
	}
	before, _ := os.ReadFile(s.configPath)
	if w := request(s, "POST", "/api/environment/resources", s.origin, `{"allocation":{"automatic":false,"memory_gib":4,"cpus":2}}`, true); w.Code != 200 {
		t.Fatal(w.Code, w.Body.String())
	}
	check(4, 2)
	after, _ := os.ReadFile(s.configPath)
	if string(before) != string(after) {
		t.Fatal("resource save changed network configuration")
	}
	w := request(s, "GET", "/api/environment/resources", "", "", true)
	var status struct {
		Automatic  bool `json:"automatic"`
		Memory     int  `json:"memory_gib"`
		CPUs       int  `json:"cpus"`
		Disk       int  `json:"disk_gib"`
		MinDiskGiB int  `json:"min_disk_gib"`
		MaxDiskGiB int  `json:"max_disk_gib"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &status); err != nil || status.Automatic || status.Memory != 4 || status.CPUs != 2 || status.Disk != cage.DefaultDiskGiB || status.MinDiskGiB < cage.MinDiskGiB || status.MaxDiskGiB < 64 {
		t.Fatal(w.Body.String(), err)
	}
	// Saving a custom disk size within range succeeds and persists; out-of-range fails.
	if w = request(s, "POST", "/api/environment/resources", s.origin, `{"allocation":{"automatic":false,"memory_gib":4,"cpus":2,"disk_gib":48}}`, true); w.Code != 200 {
		t.Fatalf("valid disk allocation rejected: %d %s", w.Code, w.Body.String())
	}
	if disk, err := cage.ConfiguredDiskLimit(s.configPath); err != nil || disk != 48 {
		t.Fatalf("saved disk limit = %d, %v; want 48", disk, err)
	}
	if w = request(s, "POST", "/api/environment/resources", s.origin, `{"allocation":{"automatic":false,"memory_gib":4,"cpus":2,"disk_gib":4}}`, true); w.Code == 200 {
		t.Fatalf("accepted disk below minimum: %s", w.Body.String())
	}
	s.op.Lock()
	w = request(s, "POST", "/api/environment/resources", s.origin, `{"allocation":{"automatic":true}}`, true)
	s.op.Unlock()
	if w.Code != 409 {
		t.Fatal("save must not race an environment operation", w.Code)
	}
	check(4, 2)
	if w = request(s, "POST", "/api/environment/resources", s.origin, `{"allocation":{"automatic":true}}`, true); w.Code != 200 {
		t.Fatal(w.Body.String())
	}
	check(8, 5)
}

func TestWindowsAutomaticMemoryForStoppedAndRunningVM(t *testing.T) {
	oldMem, oldCPU, oldAvailable, oldCommit := host.MemGiB, host.CPUs, host.WindowsAvailableMemory, host.WindowsCommitAvailable
	t.Cleanup(func() {
		host.MemGiB, host.CPUs, host.WindowsAvailableMemory, host.WindowsCommitAvailable = oldMem, oldCPU, oldAvailable, oldCommit
	})
	t.Setenv("AGENT_VM_HOST_SHARE", "2")
	host.MemGiB = func() int { return 15 }
	host.CPUs = func() int { return 32 }
	host.WindowsAvailableMemory = func() uint64 { return 6042 << 20 }
	host.WindowsCommitAvailable = func() (uint64, bool) { return 0, false }
	s := testServer(t)
	if err := writePrivate(filepath.Join(s.profile, "environment.json"), cage.EnvironmentRecord{Directory: t.TempDir()}); err != nil {
		t.Fatal(err)
	}
	check := func(wantMemory int, wantRestart bool) string {
		t.Helper()
		w := request(s, "GET", "/api/environment/resources", "", "", true)
		var data struct {
			CPUs        int    `json:"cpus"`
			Memory      int    `json:"memory_gib"`
			Recommended int64  `json:"recommended_memory_bytes"`
			Restart     bool   `json:"restart_required"`
			Error       string `json:"resource_error"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &data); err != nil || data.CPUs != 16 || data.Memory != wantMemory || data.Recommended != int64(wantMemory)<<30 || data.Restart != wantRestart {
			t.Fatalf("unexpected resource settings: %s (%v)", w.Body, err)
		}
		return data.Error
	}
	check(4, false)
	// #1737: the stopped environment offers manual sizing and explains the risk.
	host.WindowsAvailableMemory = func() uint64 { return 2560 << 20 }
	host.WindowsCommitAvailable = func() (uint64, bool) { return 19046 << 20, true }
	msg := check(cage.MinGuestMemoryGiB, false)
	for _, part := range []string{"2.5 GiB", "18.6 GiB", "预留 1 GiB", "计算资源", "手动", "内存上限 2 GiB", "卡顿"} {
		if !strings.Contains(msg, part) {
			t.Errorf("resource status missing %q in %q", part, msg)
		}
	}
	// Saving the same 2 GiB manually should clear the automatic-mode error.
	if w := request(s, "POST", "/api/environment/resources", s.origin, `{"allocation":{"automatic":false,"memory_gib":2,"cpus":16}}`, true); w.Code != 200 {
		t.Fatal(w.Body.String())
	}
	if msg := check(2, false); msg != "" {
		t.Fatalf("manual 2 GiB allocation still reports %q", msg)
	}
	if w := request(s, "POST", "/api/environment/resources", s.origin, `{"allocation":{"automatic":true}}`, true); w.Code != 200 {
		t.Fatal(w.Body.String())
	}
	// Issue #1395: plenty of physical memory, little commit headroom. The
	// stopped VM's recommendation follows the smaller sample.
	host.WindowsAvailableMemory = func() uint64 { return 18257 << 20 }
	host.WindowsCommitAvailable = func() (uint64, bool) { return 4 << 30, true }
	check(3, false)
	host.WindowsCommitAvailable = func() (uint64, bool) { return 0, true }
	if msg := check(cage.MinGuestMemoryGiB, false); !strings.Contains(msg, cage.WindowsCommitLow) || !strings.Contains(msg, "17.8 GiB") || !strings.Contains(msg, "0.0 GiB") {
		t.Fatalf("stopped VM did not explain why its minimum cannot start: %q", msg)
	}
	host.WindowsAvailableMemory = func() uint64 { return 6042 << 20 }
	host.WindowsCommitAvailable = func() (uint64, bool) { return 0, false }
	dir := s.instanceDir()
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "lima.yaml"), []byte("memory: 4GiB\ncpus: 16\ndisk: 24GiB\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := writePrivate(filepath.Join(dir, "cage-running.json"), map[string]int{"pid": os.Getpid()}); err != nil {
		t.Fatal(err)
	}
	host.WindowsAvailableMemory = func() uint64 { t.Fatal("sampled available memory while the VM was running"); return 0 }
	host.WindowsCommitAvailable = func() (uint64, bool) {
		t.Fatal("sampled commit headroom while the VM was running")
		return 0, false
	}
	for _, automatic := range []bool{true, false} {
		status := cage.ResourceStatus{Version: 1, UpdatedAt: time.Now(), Maximum: 4 << 30, CPUs: 16, AutomaticAtStart: automatic}
		if err := writePrivate(filepath.Join(dir, "cage-resources.json"), status); err != nil {
			t.Fatal(err)
		}
		if automatic {
			check(4, false)
		} else {
			// The running VM was manually sized before the user restored auto.
			check(7, true)
		}
	}
}

func TestResourceStatusAppleSiliconHighCoreRecommendationAndManualPreservation(t *testing.T) {
	if runtime.GOOS != "darwin" || runtime.GOARCH != "arm64" {
		t.Skip("Apple Silicon default path")
	}
	oldMem, oldCPU := host.MemGiB, host.CPUs
	t.Cleanup(func() { host.MemGiB, host.CPUs = oldMem, oldCPU })
	host.MemGiB = func() int { return 32 }
	host.CPUs = func() int { return 16 }
	if prev, ok := os.LookupEnv("AGENT_VM_HOST_SHARE"); ok {
		t.Cleanup(func() { _ = os.Setenv("AGENT_VM_HOST_SHARE", prev) })
		_ = os.Unsetenv("AGENT_VM_HOST_SHARE")
	}
	s := testServer(t)
	w := request(s, "GET", "/api/environment/resources", "", "", true)
	if w.Code != 200 {
		t.Fatalf("GET /api/environment/resources = %d %s", w.Code, w.Body.String())
	}
	var status struct {
		Automatic       bool `json:"automatic"`
		CPUs            int  `json:"cpus"`
		MaxCPUs         int  `json:"max_cpus"`
		RecommendedCPUs int  `json:"recommended_cpus"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &status); err != nil {
		t.Fatal(err)
	}
	if !status.Automatic || status.CPUs != 12 || status.MaxCPUs != 12 || status.RecommendedCPUs != 12 {
		t.Fatalf("unexpected 16-core Apple Silicon status: %+v", status)
	}
	// Save a manual 4-vCPU limit and confirm subsequent reads preserve it untouched.
	if w := request(s, "POST", "/api/environment/resources", s.origin, `{"allocation":{"automatic":false,"memory_gib":6,"cpus":4}}`, true); w.Code != 200 {
		t.Fatalf("POST manual allocation = %d %s", w.Code, w.Body.String())
	}
	w = request(s, "GET", "/api/environment/resources", "", "", true)
	if err := json.Unmarshal(w.Body.Bytes(), &status); err != nil {
		t.Fatal(err)
	}
	if status.Automatic || status.CPUs != 4 || status.RecommendedCPUs != 12 {
		t.Fatalf("manual CPU limit overwritten or recommendation wrong: %+v", status)
	}
}

func TestResourceStatusReportsActiveCanvasResolutionAndBudgetScaling(t *testing.T) {
	s := testServer(t)
	s.ready = true
	s.preferences.DisplayPreset = "balanced"
	s.preferences.BalancedDisplay = true
	if err := writePrivate(filepath.Join(s.profile, "environment.json"), cage.EnvironmentRecord{Directory: t.TempDir()}); err != nil {
		t.Fatal(err)
	}
	dir := s.instanceDir()
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := writePrivate(filepath.Join(dir, "cage-running.json"), map[string]int{"pid": os.Getpid()}); err != nil {
		t.Fatal(err)
	}
	s.browserControl = browserClientForTest(t, s, browserTransport(func(r *http.Request) (*http.Response, error) {
		if r.Method != http.MethodPost || r.URL.Path != "/resize" {
			t.Fatalf("unexpected browser request: %s %s", r.Method, r.URL.Path)
		}
		return &http.Response{StatusCode: http.StatusOK, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(`{"ok":true,"scale":1.0625}`))}, nil
	}))

	// Browser resize that hit pixel budget scaling.
	w := request(s, "POST", "/api/browser/resize", s.origin, `{"width":2320,"height":1284,"scale":1.0625,"budget_scaled":true}`, true)
	if w.Code != 200 {
		t.Fatalf("POST /api/browser/resize = %d %s", w.Code, w.Body.String())
	}

	w = request(s, "GET", "/api/environment/resources", "", "", true)
	if w.Code != 200 {
		t.Fatalf("GET /api/environment/resources = %d %s", w.Code, w.Body.String())
	}
	var status struct {
		Display *struct {
			Source       string  `json:"source"`
			Preset       string  `json:"preset"`
			Width        int     `json:"width"`
			Height       int     `json:"height"`
			Scale        float64 `json:"scale"`
			Pixels       int64   `json:"pixels"`
			PixelBudget  int64   `json:"pixel_budget"`
			BudgetScaled bool    `json:"budget_scaled"`
		} `json:"display"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &status); err != nil {
		t.Fatal(err)
	}
	if status.Display == nil {
		t.Fatalf("expected display canvas status in /api/environment/resources: %s", w.Body.String())
	}
	if status.Display.Source != "browser" || status.Display.Preset != "balanced" ||
		status.Display.Width != 2320 || status.Display.Height != 1284 ||
		status.Display.Pixels != 2320*1284 || status.Display.PixelBudget != 3_000_000 ||
		!status.Display.BudgetScaled {
		t.Fatalf("unexpected display status: %+v", status.Display)
	}

	// Non-scaled resize clears budget_scaled flag.
	w = request(s, "POST", "/api/browser/resize", s.origin, `{"width":1500,"height":1050,"scale":1.5}`, true)
	if w.Code != 200 {
		t.Fatalf("POST /api/browser/resize = %d %s", w.Code, w.Body.String())
	}
	w = request(s, "GET", "/api/environment/resources", "", "", true)
	if err := json.Unmarshal(w.Body.Bytes(), &status); err != nil || status.Display == nil {
		t.Fatalf("GET /api/environment/resources = %s (%v)", w.Body.String(), err)
	}
	if status.Display.Width != 1500 || status.Display.Height != 1050 || status.Display.Pixels != 1_575_000 || status.Display.BudgetScaled {
		t.Fatalf("expected unscaled display status: %+v", status.Display)
	}
}
