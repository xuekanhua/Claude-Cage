package workbench

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"
)

func TestBrowserVisibilityUsesGuestControllerAndIndependentDemand(t *testing.T) {
	s := testServer(t)
	s.ready = true
	changes := make(chan bool, 4)
	s.browserControl = browserClientForTest(t, s, browserTransport(func(r *http.Request) (*http.Response, error) {
		if r.Method != http.MethodPost || r.URL.Path != "/visibility" {
			t.Errorf("unexpected browser visibility request: %s %s", r.Method, r.URL.Path)
		}
		var input struct {
			Visible bool `json:"visible"`
		}
		if err := json.NewDecoder(r.Body).Decode(&input); err != nil {
			t.Error(err)
		}
		changes <- input.Visible
		return &http.Response{StatusCode: http.StatusOK, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(`{"ok":true}`))}, nil
	}))
	desktop, err := s.desktopViews.acquire(func(bool) error { return nil })
	if err != nil {
		t.Fatal(err)
	}
	defer desktop()
	first, err := s.browserViews.acquire(s.changeBrowserVisibility)
	if err != nil {
		t.Fatal(err)
	}
	if !<-changes {
		t.Fatal("browser was not restored before viewing")
	}
	second, err := s.browserViews.acquire(s.changeBrowserVisibility)
	if err != nil {
		t.Fatal(err)
	}
	first()
	select {
	case <-changes:
		t.Fatal("one browser viewer hid another viewer's window")
	case <-time.After(600 * time.Millisecond):
	}
	second()
	select {
	case visible := <-changes:
		if visible {
			t.Fatal("browser stayed visible without its viewers")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("Desktop viewing prevented the browser from hiding")
	}
}

func TestPhoneDesktopCloseReleasesOnlyPhoneDisplay(t *testing.T) {
	s := testServer(t)
	changes := make(chan bool, 4)
	update := func(show bool) error { changes <- show; return nil }
	computer, err := s.desktopViews.acquire(update)
	if err != nil {
		t.Fatal(err)
	}
	if !<-changes {
		t.Fatal("computer not shown")
	}
	phone, err := s.desktopViews.acquire(update)
	if err != nil {
		t.Fatal(err)
	}
	closed := false
	s.browserControl = browserClientForTest(t, s, browserTransport(func(r *http.Request) (*http.Response, error) {
		if r.URL.Path != "/phone-desktop/close" {
			t.Fatalf("unexpected guest operation: %s", r.URL.Path)
		}
		closed = true
		return &http.Response{StatusCode: 200, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(`{}`))}, nil
	}))
	ctx, cancel := context.WithCancel(t.Context())
	b := &phoneSurfaceSession{id: "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa", ctx: ctx, cancel: cancel, stopEpoch: func() bool { return false },
		releaseDisplay: func() {
			if !closed {
				t.Error("display released before phone layout restored")
			}
			phone()
		}}
	s.phones.desktop.session = b
	s.phones.desktop.op.Lock()
	s.retirePhoneSurface(phoneDesktop, b)
	s.retirePhoneSurface(phoneDesktop, b)
	s.phones.desktop.op.Unlock()
	if !closed || b.releaseDisplay != nil || s.phones.desktop.session != nil {
		t.Fatal("phone display not retired")
	}
	select {
	case show := <-changes:
		t.Fatalf("phone close changed computer display to %t", show)
	case <-time.After(600 * time.Millisecond):
	}
	computer()
	select {
	case show := <-changes:
		if show {
			t.Fatal("last computer close did not hide")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("phone lease leaked")
	}
}

func TestDesktopViewsKeepAnotherViewerVisible(t *testing.T) {
	var demand displayViewDemand
	changes := make(chan bool, 4)
	update := func(show bool) error { changes <- show; return nil }
	first, err := demand.acquire(update)
	if err != nil {
		t.Fatal(err)
	}
	if !<-changes {
		t.Fatal("first viewer did not restore window")
	}
	second, err := demand.acquire(update)
	if err != nil {
		t.Fatal(err)
	}
	first()
	first()
	select {
	case show := <-changes:
		t.Fatalf("closing one viewer changed display to %t", show)
	case <-time.After(600 * time.Millisecond):
	}
	second()
	select {
	case show := <-changes:
		if show {
			t.Fatal("last viewer did not hide window")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("last viewer left display running")
	}
}

func TestDesktopNewViewerWaitsForPendingHide(t *testing.T) {
	var demand displayViewDemand
	hiding, finishHide := make(chan struct{}), make(chan struct{})
	cleanup := make(chan struct{})
	hides := 0
	update := func(show bool) error {
		if !show {
			hides++
			if hides == 1 {
				close(hiding)
				<-finishHide
			} else {
				close(cleanup)
			}
		}
		return nil
	}
	release, err := demand.acquire(update)
	if err != nil {
		t.Fatal(err)
	}
	release()
	<-hiding
	resumed := make(chan func(), 1)
	go func() { release, _ := demand.acquire(update); resumed <- release }()
	select {
	case <-resumed:
		close(finishHide)
		t.Fatal("new viewer resumed before old hide completed")
	case <-time.After(100 * time.Millisecond):
	}
	close(finishHide)
	release = <-resumed
	release()
	<-cleanup
}

func TestDesktopFailedRestoreReleasesItsViewer(t *testing.T) {
	var demand displayViewDemand
	if _, err := demand.acquire(func(bool) error { return errors.New("guest unavailable") }); err == nil {
		t.Fatal("failed restore accepted")
	}
	changes := make(chan bool, 4)
	release, err := demand.acquire(func(show bool) error { changes <- show; return nil })
	if err != nil {
		t.Fatal(err)
	}
	if !<-changes {
		t.Fatal("restore was not retried")
	}
	release()
	select {
	case show := <-changes:
		if show {
			t.Fatal("failed restore retained a display lease")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("viewer leaked after failure")
	}
}

func TestDesktopInstanceVisibilityAcquiresAndSuspendsPerInstance(t *testing.T) {
	s := testServer(t)
	type event struct {
		id   string
		show bool
	}
	events := make(chan event, 8)
	s.desktopInstanceDisplayUpdate = func(id string, show bool) error {
		events <- event{id: id, show: show}
		return nil
	}

	relA1, err := s.acquireDesktopInstanceView("aaaaaaaaaaaaaaaaaaaaaaaa")
	if err != nil {
		t.Fatal(err)
	}
	if ev := <-events; ev.id != "aaaaaaaaaaaaaaaaaaaaaaaa" || !ev.show {
		t.Fatalf("expected instance A show, got %+v", ev)
	}

	relB, err := s.acquireDesktopInstanceView("bbbbbbbbbbbbbbbbbbbbbbbb")
	if err != nil {
		t.Fatal(err)
	}
	if ev := <-events; ev.id != "bbbbbbbbbbbbbbbbbbbbbbbb" || !ev.show {
		t.Fatalf("expected instance B show, got %+v", ev)
	}

	// Second viewer on A keeps A visible when first viewer releases.
	relA2, err := s.acquireDesktopInstanceView("aaaaaaaaaaaaaaaaaaaaaaaa")
	if err != nil {
		t.Fatal(err)
	}
	relA1()
	select {
	case ev := <-events:
		t.Fatalf("unexpected visibility change while second viewer active: %+v", ev)
	case <-time.After(150 * time.Millisecond):
	}

	// Releasing last viewer on A suspends A quickly without touching B.
	relA2()
	select {
	case ev := <-events:
		if ev.id != "aaaaaaaaaaaaaaaaaaaaaaaa" || ev.show {
			t.Fatalf("expected instance A hide, got %+v", ev)
		}
	case <-time.After(500 * time.Millisecond):
		t.Fatal("instance A was not suspended promptly after last viewer disconnected")
	}

	relB()
	select {
	case ev := <-events:
		if ev.id != "bbbbbbbbbbbbbbbbbbbbbbbb" || ev.show {
			t.Fatalf("expected instance B hide, got %+v", ev)
		}
	case <-time.After(500 * time.Millisecond):
		t.Fatal("instance B was not suspended promptly after last viewer disconnected")
	}
}

func TestUpdateDesktopInstanceVisibilityReturnsGuestErrorsWithoutCachingKnown(t *testing.T) {
	s := testServer(t)
	markTestVMRunning(t, s)
	id := "aaaaaaaaaaaaaaaaaaaaaaaa"

	// With no reachable guest SSH endpoint, updateDesktopInstanceVisibility must
	// propagate the guest error (matching updateDesktopVisibility) rather than
	// swallowing it and caching known=true.
	if err := s.updateDesktopInstanceVisibility(id, true); err == nil {
		t.Fatal("updateDesktopInstanceVisibility swallowed guest error")
	}
	if _, err := s.acquireDesktopInstanceView(id); err == nil {
		t.Fatal("acquireDesktopInstanceView succeeded despite failing guest visibility update")
	}
	demand := s.desktopInstanceView(id)
	demand.op.Lock()
	known := demand.known
	demand.op.Unlock()
	if known {
		t.Fatal("failed guest visibility update cached known=true")
	}
}

func TestDesktopInstanceViewsResetOnLifecycleTransitions(t *testing.T) {
	s := testServer(t)
	id := "aaaaaaaaaaaaaaaaaaaaaaaa"
	var calls int
	s.desktopInstanceDisplayUpdate = func(gotID string, show bool) error {
		if gotID == id && show {
			calls++
		}
		return nil
	}
	s.desktopAction = func(_ context.Context, _ string, _ claudeAccount, _ string) error {
		return nil
	}
	s.desktopAppOpRunner = func(_ context.Context, _ desktopAppTarget, _ string) error {
		return nil
	}

	// 1. Acquire viewer -> show #1.
	rel1, err := s.acquireDesktopInstanceView(id)
	if err != nil {
		t.Fatal(err)
	}
	if calls != 1 {
		t.Fatalf("expected 1 show call, got %d", calls)
	}

	// 2. Stopping an account desktop resets and removes its cached view entry.
	if err := s.changeAccountDesktop(t.Context(), id, claudeAccount{ID: id}, "stop"); err != nil {
		t.Fatal(err)
	}
	s.desktopInstanceViewsMu.Lock()
	_, stillTracked := s.desktopInstanceViews[id]
	s.desktopInstanceViewsMu.Unlock()
	if stillTracked {
		t.Fatal("stopped desktop instance leaked entry in desktopInstanceViews")
	}

	// Starting and acquiring again must issue a fresh show call (not suppressed by stale known=true).
	if err := s.changeAccountDesktop(t.Context(), id, claudeAccount{ID: id}, "start"); err != nil {
		t.Fatal(err)
	}
	rel2, err := s.acquireDesktopInstanceView(id)
	if err != nil {
		t.Fatal(err)
	}
	if calls != 2 {
		t.Fatalf("expected fresh show call after stop/start, got %d", calls)
	}

	// 3. Stopping a desktop app session removes its entry too.
	appID := "bbbbbbbbbbbbbbbbbbbbbbbb"
	s.desktopInstanceDisplayUpdate = func(gotID string, show bool) error {
		if gotID == appID && show {
			calls++
		}
		return nil
	}
	relApp, err := s.acquireDesktopInstanceView(appID)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.runDesktopAppSession(t.Context(), desktopAppTarget{id: appID}, "stop"); err != nil {
		t.Fatal(err)
	}
	s.desktopInstanceViewsMu.Lock()
	_, appStillTracked := s.desktopInstanceViews[appID]
	s.desktopInstanceViewsMu.Unlock()
	if appStillTracked {
		t.Fatal("stopped desktop app leaked entry in desktopInstanceViews")
	}

	// 4. VM restart reset clears all cached instance views so next acquire sends show.
	relApp2, err := s.acquireDesktopInstanceView(appID)
	if err != nil {
		t.Fatal(err)
	}
	beforeRestart := calls
	s.resetAllDesktopInstanceViews()
	s.desktopInstanceViewsMu.Lock()
	remaining := len(s.desktopInstanceViews)
	s.desktopInstanceViewsMu.Unlock()
	if remaining != 0 {
		t.Fatalf("resetAllDesktopInstanceViews left %d entries", remaining)
	}
	relApp3, err := s.acquireDesktopInstanceView(appID)
	if err != nil {
		t.Fatal(err)
	}
	if calls != beforeRestart+1 {
		t.Fatalf("expected show call after VM restart reset, calls=%d before=%d", calls, beforeRestart)
	}

	// Clean up test leases.
	rel1()
	rel2()
	relApp()
	relApp2()
	relApp3()
}
