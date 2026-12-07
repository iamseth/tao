package tui

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/iamseth/tao/internal/monitor"
	"github.com/iamseth/tao/internal/note"
	"github.com/iamseth/tao/internal/plan"
	"github.com/iamseth/tao/internal/term"
	"github.com/iamseth/tao/internal/term/cells"
	"github.com/iamseth/tao/internal/theme"
)

type fakeTerminal struct {
	mu           sync.Mutex
	size         term.Size
	resizes      chan struct{}
	entered      bool
	restored     bool
	enterCalls   int
	restoreCalls int
}

func (t *fakeTerminal) EnterRaw() error {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.entered = true
	t.enterCalls++
	return nil
}

func (*fakeTerminal) PreserveBaseline() func() error { return func() error { return nil } }

func (t *fakeTerminal) Restore() error {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.restored = true
	t.restoreCalls++
	return nil
}

func (t *fakeTerminal) Size() (term.Size, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.size, nil
}

func (t *fakeTerminal) ResizeEvents(context.Context) <-chan struct{} { return t.resizes }

func (t *fakeTerminal) setSize(size term.Size) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.size = size
}

func (t *fakeTerminal) state() (bool, bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.entered, t.restored
}

type fakeTicker struct {
	channel chan time.Time
	mu      sync.Mutex
	stopped bool
}

func (t *fakeTicker) C() <-chan time.Time { return t.channel }
func (t *fakeTicker) Stop() {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.stopped = true
}

func (t *fakeTicker) wasStopped() bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.stopped
}

type fakeCollector struct {
	mu        sync.Mutex
	snapshots []monitor.Snapshot
	calls     int
	panic     bool
}

func (c *fakeCollector) Collect(context.Context) (monitor.Snapshot, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.panic {
		panic("collector panic")
	}
	index := c.calls
	if index >= len(c.snapshots) {
		index = len(c.snapshots) - 1
	}
	c.calls++
	return c.snapshots[index], nil
}

type fakeNoteCollector struct {
	mu        sync.Mutex
	snapshots []note.Snapshot
	calls     int
}

func (c *fakeNoteCollector) Collect(context.Context) (note.Snapshot, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	index := c.calls
	if index >= len(c.snapshots) {
		index = len(c.snapshots) - 1
	}
	c.calls++
	return c.snapshots[index], nil
}

func (c *fakeNoteCollector) callCount() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.calls
}

type noteEditorFunc func(context.Context, note.CatalogNote) (bool, error)

func (edit noteEditorFunc) Edit(ctx context.Context, item note.CatalogNote) (bool, error) {
	return edit(ctx, item)
}

type fakeNoteActions struct {
	deleted   []note.CatalogNote
	tiers     []int
	tierNotes []note.CatalogNote
	err       error
	changed   bool
}

type fakeClipboard struct {
	values []string
	err    error
}

func (clipboard *fakeClipboard) Copy(_ context.Context, value string) error {
	clipboard.values = append(clipboard.values, value)
	return clipboard.err
}

func (actions *fakeNoteActions) Delete(_ context.Context, item note.CatalogNote) error {
	actions.deleted = append(actions.deleted, item)
	return actions.err
}

func (actions *fakeNoteActions) SetTier(_ context.Context, item note.CatalogNote, tier int) (bool, error) {
	actions.tiers = append(actions.tiers, tier)
	actions.tierNotes = append(actions.tierNotes, item)
	return actions.changed, actions.err
}

type recordingWriter struct {
	writes chan string
}

func (w *recordingWriter) Write(value []byte) (int, error) {
	copyValue := string(append([]byte(nil), value...))
	w.writes <- copyValue
	return len(value), nil
}

type fakeFilterStore struct {
	filter           Filter
	loadErr, saveErr error
	loads            int
	saves            []Filter
}

func (s *fakeFilterStore) Load(context.Context) (Filter, error) {
	s.loads++
	return s.filter, s.loadErr
}

func (s *fakeFilterStore) Save(_ context.Context, filter Filter) error {
	filter.Repositories = slices.Clone(filter.Repositories)
	filter.Statuses = slices.Clone(filter.Statuses)
	s.saves = append(s.saves, filter)
	return s.saveErr
}

func TestWIPChangesShortcut(t *testing.T) {
	for _, mode := range []string{"nil actions", "actions", "missing directory", "search", "filter"} {
		t.Run(mode, func(t *testing.T) {
			starts := make(chan struct{}, 1)
			app := App{Details: &fakeDetailRepository{detail: &plan.PlanDetail{}}, Changes: DetailChangesFuncs{SnapshotFunc: func(context.Context, *plan.PlanDetail, string) (DetailChangesSnapshot, error) {
				starts <- struct{}{}
				return DetailChangesSnapshot{}, nil
			}}}
			row := testActionRow()
			row.PlanDir = "/plan"
			if mode == "actions" {
				app.Actions = newTestActions(t, &recordingActionLauncher{}, nil, nil)
			}
			if mode == "missing directory" {
				row.PlanDir = ""
			}
			state := loopState{page: PagePlans, snapshot: monitor.Snapshot{Rows: []monitor.Row{row}}, size: term.Size{Width: 120, Height: 30}}
			defer state.closeDetail()
			if mode == "search" {
				state.searchActive = true
			}
			if mode == "filter" {
				state.filterMenu = newFilterMenu(state.filter, state.snapshot, state.noteSnapshot)
			}
			app.handleKey(context.Background(), &state, term.KeyEvent{Key: term.KeyRune, Rune: 'c'})
			if mode == "nil actions" || mode == "actions" {
				if state.detail == nil || state.detail.activeTab != detailTabChanges {
					t.Fatal("c did not open Changes")
				}
				receiveChanges(t, starts)
			} else if state.detail != nil {
				t.Fatal("c bypassed input precedence or missing directory")
			}
			if mode == "search" && state.searchQuery != "c" {
				t.Fatal("search did not consume c")
			}
		})
	}
}

type fakeSortStore struct {
	sorts PageSorts
	err   error
	loads int
}

func (s *fakeSortStore) Load(context.Context) (PageSorts, error) { s.loads++; return s.sorts, s.err }
func (s *fakeSortStore) Save(context.Context, PageSorts) error   { return errors.New("unexpected save") }

func TestRunLoadsSortBestEffort(t *testing.T) {
	for _, tc := range []struct {
		name     string
		sort     Sort
		err      error
		reversed bool
	}{
		{name: "sorted", sort: Sort{Column: SortPlan, Descending: true}, reversed: true},
		{name: "unknown", sort: Sort{Column: "unknown", Descending: true}},
		{name: "old file"},
		{name: "corrupt", err: errors.New("invalid JSON")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			store := &fakeSortStore{sorts: PageSorts{Plans: tc.sort}, err: tc.err}
			var output bytes.Buffer
			app := App{
				Input: strings.NewReader("q"), Output: &output,
				Terminal: &fakeTerminal{size: term.Size{Width: 120, Height: 30}, resizes: make(chan struct{})},
				Ticker:   &fakeTicker{channel: make(chan time.Time)},
				Collector: &fakeCollector{snapshots: []monitor.Snapshot{{Rows: []monitor.Row{
					{PlanID: "alpha-title", Status: "planned"},
					{PlanID: "zulu-title", Status: "planned"},
				}}}}, SortStore: store,
			}
			if err := app.Run(context.Background()); err != nil {
				t.Fatal(err)
			}
			text := output.String()
			if store.loads != 1 {
				t.Fatalf("loads = %d", store.loads)
			}
			if tc.err != nil {
				if !strings.Contains(text, "Load sorts: invalid JSON") {
					t.Fatalf("missing warning: %s", text)
				}
			} else if strings.Contains(text, "Load sorts:") {
				t.Fatalf("unexpected warning: %s", text)
			}
			a, z := strings.Index(text, "alpha-title"), strings.Index(text, "zulu-title")
			if a < 0 || z < 0 || (z < a) != tc.reversed {
				t.Fatalf("wrong sort order: %s", text)
			}
		})
	}
}

func TestRunLoadsFilterBestEffort(t *testing.T) {
	for _, tc := range []struct {
		name   string
		filter Filter
		err    error
		want   string
	}{
		{"enabled", repositoryFilter("repo-b"), nil, "1 plan"},
		{"disabled", Filter{Repositories: []string{"repo-b"}}, nil, "filter off"},
		{"empty", Filter{}, nil, "all repos"},
		{"corrupt", repositoryFilter("repo-b"), errors.New("invalid JSON"), "Load filters: invalid JSON"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			store := &fakeFilterStore{filter: tc.filter, loadErr: tc.err}
			var output bytes.Buffer
			app := App{
				Input: strings.NewReader("q"), Output: &output,
				Terminal: &fakeTerminal{size: term.Size{Width: 120, Height: 30}, resizes: make(chan struct{})},
				Ticker:   &fakeTicker{channel: make(chan time.Time)},
				Collector: &fakeCollector{snapshots: []monitor.Snapshot{{Rows: []monitor.Row{
					{RepositoryID: "repo-a", PlanID: "one", Status: "planned"},
					{RepositoryID: "repo-b", PlanID: "two", Status: "planned"},
				}}}},
				FilterStore: store,
			}
			if err := app.Run(context.Background()); err != nil {
				t.Fatal(err)
			}
			if store.loads != 1 || len(store.saves) != 0 || !strings.Contains(output.String(), tc.want) {
				t.Fatalf("loads=%d saves=%+v output=%s", store.loads, store.saves, output.String())
			}
			if !tc.filter.Enabled || tc.err != nil {
				if !strings.Contains(output.String(), "2 plans") {
					t.Fatalf("default/disabled filter hid plans: %s", output.String())
				}
			}
		})
	}
}

func TestFilterMenuLoopAutoEnablesRepository(t *testing.T) {
	store := &fakeFilterStore{}
	app := App{FilterStore: store}
	state := loopState{
		filter: Filter{},
		size:   term.Size{Width: 120, Height: 35},
		snapshot: monitor.Snapshot{Rows: []monitor.Row{
			{RepositoryID: "repo-a", PlanID: "one", Status: "planned"},
			{RepositoryID: "repo-b", PlanID: "two", Status: "planned"},
		}},
	}
	for _, r := range "fj " {
		if app.handleKey(context.Background(), &state, term.KeyEvent{Key: term.KeyRune, Rune: r}) {
			t.Fatalf("key %q quit", r)
		}
	}
	want := repositoryFilter("repo-a")
	if !reflect.DeepEqual(state.filter, want) || len(store.saves) == 0 || !reflect.DeepEqual(store.saves[len(store.saves)-1], want) {
		t.Fatalf("selection not immediately applied and saved: filter=%+v saves=%+v", state.filter, store.saves)
	}
	if app.handleKey(context.Background(), &state, term.KeyEvent{Key: term.KeyEsc}) || state.filterMenu != nil {
		t.Fatal("menu did not close")
	}
	if !reflect.DeepEqual(state.filter, want) || !reflect.DeepEqual(store.saves[len(store.saves)-1], want) {
		t.Fatalf("close lost enabled criterion: filter=%+v saves=%+v", state.filter, store.saves)
	}
	var visible []string
	for _, section := range BuildPageSections(state.snapshot.Rows, state.filter, PagePlans, Sort{}) {
		for _, row := range section.Rows {
			visible = append(visible, row.PlanID)
		}
	}
	if !slices.Equal(visible, []string{"one"}) {
		t.Fatalf("visible plans = %v, want only one", visible)
	}
}

func TestFilterMenuLoopSavesAndPreservesSelections(t *testing.T) {
	ctx := context.Background()
	for _, closeKey := range []term.KeyEvent{{Key: term.KeyEsc}, {Key: term.KeyRune, Rune: 'f'}} {
		store := &fakeFilterStore{}
		app := App{FilterStore: store}
		state := loopState{
			size:     term.Size{Width: 120, Height: 35},
			selected: 1, pageSelections: map[PageID]int{PageNotes: 1},
			snapshot: monitor.Snapshot{Rows: []monitor.Row{
				{RepositoryID: "repo-a", PlanID: "other", Status: "planned"},
				{RepositoryID: "repo-b", PlanID: "target", Status: "planned"},
			}},
			noteSnapshot: note.Snapshot{Notes: []note.CatalogNote{
				{RepositoryID: "repo-a", ID: "other"}, {RepositoryID: "repo-b", ID: "target"},
			}},
		}
		for _, r := range "Ftjj " {
			if app.handleKey(ctx, &state, term.KeyEvent{Key: term.KeyRune, Rune: r}) {
				t.Fatalf("menu key %q quit", r)
			}
		}
		if state.filterMenu == nil || len(store.saves) != 1 || !store.saves[0].Enabled || !state.filter.IsEmpty() {
			t.Fatalf("toggle must save immediately, criteria wait for close: filter=%+v saves=%+v", state.filter, store.saves)
		}
		if app.handleKey(ctx, &state, closeKey) || state.filterMenu != nil {
			t.Fatal("menu did not close without quitting")
		}
		if len(store.saves) != 2 || !reflect.DeepEqual(store.saves[1], repositoryFilter("repo-b")) {
			t.Fatalf("close saves=%+v", store.saves)
		}
		if row, ok := state.selectedRow(); !ok || row.PlanID != "target" || state.selected != 0 || state.noteSelection() != 0 {
			t.Fatalf("selection not preserved: row=%+v plans=%d notes=%d", row, state.selected, state.noteSelection())
		}
		state.switchPage(-1)
		for _, r := range "ft" {
			app.handleKey(ctx, &state, term.KeyEvent{Key: term.KeyRune, Rune: r})
		}
		if state.filter.Enabled || !slices.Equal(state.filter.Repositories, []string{"repo-b"}) || len(store.saves) != 3 {
			t.Fatalf("disabled filter lost criteria or save: %+v %+v", state.filter, store.saves)
		}
		// Ordinary edits after an immediate save must not mutate the applied filter.
		state.filterMenu.selected = 2
		app.handleKey(ctx, &state, term.KeyEvent{Key: term.KeyRune, Rune: ' '})
		if !slices.Equal(state.filter.Repositories, []string{"repo-b"}) {
			t.Fatalf("menu aliases applied filter: %+v", state.filter)
		}
		app.handleKey(ctx, &state, term.KeyEvent{Key: term.KeyRune, Rune: 'c'})
		if !state.filter.IsEmpty() || state.filter.Enabled || len(store.saves) != 4 || !store.saves[3].IsEmpty() {
			t.Fatalf("clear did not save immediately: %+v %+v", state.filter, store.saves)
		}
	}
}

func TestFilterMenuLoopIsModalAndOverlaysDashboard(t *testing.T) {
	ctx := context.Background()
	for _, page := range []PageID{PagePlans, PageNotes, PageSettings, PageDebug, PageTrends} {
		t.Run(string(page), func(t *testing.T) {
			var output bytes.Buffer
			app := App{Output: &output}
			state := loopState{page: page, size: term.Size{Width: 120, Height: 40}}
			app.handleKey(ctx, &state, term.KeyEvent{Key: term.KeyRune, Rune: 'f'})
			if page == PageSettings || page == PageDebug || page == PageTrends {
				if state.filterMenu != nil {
					t.Fatal("filter menu opened outside lists")
				}
				return
			}
			if state.filterMenu == nil {
				t.Fatal("filter menu did not open")
			}
			for _, key := range []term.KeyEvent{
				{Key: term.KeyTab}, {Key: term.KeyRune, Rune: '?'},
				{Key: term.KeyRune, Rune: '/'}, {Key: term.KeyRune, Rune: 'M'},
				{Key: term.KeyRune, Rune: 'n'}, {Key: term.KeyCtrlG},
			} {
				if handled, _, err := app.handleNoteCreation(ctx, &state, key); handled || err != nil {
					t.Fatal("menu allowed note creation")
				}
				if handled, err := app.editSelectedNote(ctx, &state); handled || err != nil {
					t.Fatal("menu allowed note editing")
				}
				app.handleKey(ctx, &state, key)
			}
			if state.activePage() != page || state.showShortcuts || state.searchActive || state.confirm != nil || state.selected != 0 {
				t.Fatalf("menu leaked key: %+v", state)
			}
			if err := app.writeFrame(state); err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(output.String(), "tao │") || !strings.Contains(output.String(), "Filters") || !strings.Contains(output.String(), "all repos") {
				t.Fatalf("menu replaced dashboard: %s", output.String())
			}
			for _, key := range []term.KeyEvent{{Key: term.KeyRune, Rune: 'q'}, {Key: term.KeyRune, Rune: 'Q'}, {Key: term.KeyCtrlC}} {
				if !app.handleKey(ctx, &state, key) {
					t.Fatalf("menu swallowed quit %+v", key)
				}
			}
		})
	}
}

func TestFilterMenuSaveFailureKeepsMemoryAndShowsMessage(t *testing.T) {
	store := &fakeFilterStore{saveErr: errors.New("disk full")}
	var output bytes.Buffer
	app := App{FilterStore: store, Output: &output}
	state := loopState{filter: repositoryFilter("saved"), size: term.Size{Width: 100, Height: 30}}
	for _, r := range "ftf" {
		app.handleKey(context.Background(), &state, term.KeyEvent{Key: term.KeyRune, Rune: r})
	}
	if state.filter.Enabled || !slices.Equal(state.filter.Repositories, []string{"saved"}) || len(store.saves) != 2 {
		t.Fatalf("save failure lost in-memory state: %+v saves=%+v", state.filter, store.saves)
	}
	if err := app.writeFrame(state); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(output.String(), "Save filters: disk full") {
		t.Fatalf("missing save warning: %s", output.String())
	}
}

func TestMergeRepositoryRowRequiresSingleEnabledRepository(t *testing.T) {
	row := monitor.Row{Kind: monitor.RowKindPlan, RepositoryID: "repo-a", RepositoryName: "alpha", RepositoryRoot: "/alpha", PlanID: "plan", Status: "planned"}
	for _, tc := range []struct {
		name   string
		filter Filter
		wantID string
		wantOK bool
	}{
		{"none selected", Filter{}, "plan", true},
		{"disabled selected", Filter{Repositories: []string{"missing"}}, "plan", true},
		{"multi selected", Filter{Enabled: true, Repositories: []string{"repo-a", "repo-b"}}, "plan", true},
		{"single hidden", Filter{Enabled: true, Repositories: []string{"repo-a"}, Statuses: []string{"reviewed"}}, "repository batch", true},
		{"multi hidden", Filter{Enabled: true, Repositories: []string{"repo-a", "repo-b"}, Statuses: []string{"reviewed"}}, "", false},
		{"missing single", repositoryFilter("missing"), "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			state := loopState{snapshot: monitor.Snapshot{Rows: []monitor.Row{row}}, filter: tc.filter}
			got, ok := state.mergeRepositoryRow()
			if ok != tc.wantOK || got.PlanID != tc.wantID || ok && (got.RepositoryID != row.RepositoryID || got.RepositoryRoot != row.RepositoryRoot) {
				t.Fatalf("row=%+v ok=%t", got, ok)
			}
			state.replaceSnapshot(monitor.Snapshot{})
			if got, ok := state.mergeRepositoryRow(); ok {
				t.Fatalf("stale snapshot retained batch authority: %+v", got)
			}
		})
	}
}

func TestRunSortMenuConsumesForegroundKeys(t *testing.T) {
	terminal := &fakeTerminal{size: term.Size{Width: 120, Height: 30}, resizes: make(chan struct{})}
	ticker := &fakeTicker{channel: make(chan time.Time)}
	var output bytes.Buffer
	// On Backlog, n would start note creation outside the modal menu.
	err := (App{Input: strings.NewReader("\x1b[ZsnpxS\x07q"), Output: &output,
		Terminal: terminal, Ticker: ticker,
		Collector: &fakeCollector{snapshots: []monitor.Snapshot{{}}},
	}).Run(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(output.String(), "Direction: ascending") {
		t.Fatal("sort overlay missing")
	}
	if strings.Contains(output.String(), "Create note") {
		t.Fatal("menu leaked foreground key")
	}
}

func TestRunMovesSelectionAndRestoresTerminal(t *testing.T) {
	terminal := &fakeTerminal{size: term.Size{Width: 120, Height: 30}, resizes: make(chan struct{})}
	ticker := &fakeTicker{channel: make(chan time.Time)}
	collector := &fakeCollector{snapshots: []monitor.Snapshot{{Rows: []monitor.Row{
		{RepositoryName: "alpha", PlanID: "one", Status: "planned"},
		{RepositoryName: "beta", PlanID: "two", Status: "planned"},
	}}}}
	output := &recordingWriter{writes: make(chan string, 16)}

	err := (App{
		Input:     strings.NewReader("jq"),
		Output:    output,
		Terminal:  terminal,
		Ticker:    ticker,
		Collector: collector,
	}).Run(context.Background())
	if err != nil {
		t.Fatal(err)
	}

	var frames []string
	for len(output.writes) > 0 {
		// Run has returned and this buffered channel has no other consumer.
		value := <-output.writes
		if strings.HasPrefix(value, "\x1b[1;1H") {
			frames = append(frames, value)
		}
	}
	if len(frames) != 2 {
		t.Fatalf("frame writes = %d, want 2; frames=%q", len(frames), frames)
	}
	for _, frame := range frames {
		if !strings.Contains(frame, "one") || !strings.Contains(frame, "two") {
			t.Fatalf("complete frame write lost plan rows: %q", frames)
		}
	}
	entered, restored := terminal.state()
	if !entered || !restored {
		t.Fatalf("terminal state entered=%t restored=%t, want both true", entered, restored)
	}
	if !ticker.wasStopped() {
		t.Fatal("refresh ticker was not stopped")
	}
}

func TestRunCollectsNotesInitiallyAndOnRefresh(t *testing.T) {
	terminal := &fakeTerminal{size: term.Size{Width: 100, Height: 20}, resizes: make(chan struct{})}
	ticker := &fakeTicker{channel: make(chan time.Time, 1)}
	notes := &fakeNoteCollector{snapshots: []note.Snapshot{
		{Notes: []note.CatalogNote{{RepositoryID: "repo", RepositoryName: "repo", ID: "note-first", Text: "first"}}},
		{Notes: []note.CatalogNote{{RepositoryID: "repo", RepositoryName: "repo", ID: "note-refreshed", Text: "refreshed"}}},
	}}
	output := &recordingWriter{writes: make(chan string, 16)}
	reader, writer := io.Pipe()
	defer func() { _ = reader.Close() }()
	done := make(chan error, 1)
	go func() {
		done <- (App{
			Input: reader, Output: output, Terminal: terminal, Ticker: ticker,
			Collector: &fakeCollector{snapshots: []monitor.Snapshot{{}}}, Notes: notes,
		}).Run(context.Background())
	}()

	_ = waitForFrame(t, output.writes)
	if _, err := io.WriteString(writer, "\x1b[Z"); err != nil {
		t.Fatal(err)
	}
	initialNotes := waitForFrame(t, output.writes)
	if !strings.Contains(initialNotes, "first") || notes.callCount() != 1 {
		t.Fatalf("initial notes frame=%q calls=%d", initialNotes, notes.callCount())
	}
	ticker.channel <- time.Now()
	refreshed := waitForFrame(t, output.writes)
	if !strings.Contains(refreshed, "refreshed") || notes.callCount() != 2 {
		t.Fatalf("refreshed notes frame=%q calls=%d", refreshed, notes.callCount())
	}
	if _, err := io.WriteString(writer, "q"); err != nil {
		t.Fatal(err)
	}
	if err := receiveChanges(t, done); err != nil {
		t.Fatal(err)
	}
}

func TestRunRefreshesAndHandlesResize(t *testing.T) {
	terminal := &fakeTerminal{size: term.Size{Width: 80, Height: 24}, resizes: make(chan struct{}, 1)}
	ticker := &fakeTicker{channel: make(chan time.Time, 1)}
	collector := &fakeCollector{snapshots: []monitor.Snapshot{
		{Rows: []monitor.Row{{RepositoryName: "alpha", PlanID: "one", Status: "planned"}}},
		{Rows: []monitor.Row{{RepositoryName: "beta", PlanID: "two", Status: "in_progress"}}},
	}}
	output := &recordingWriter{writes: make(chan string, 32)}
	reader, writer := io.Pipe()
	defer func() { _ = reader.Close() }()

	done := make(chan error, 1)
	go func() {
		done <- (App{Input: reader, Output: output, Terminal: terminal, Ticker: ticker, Collector: collector}).Run(context.Background())
	}()

	initial := waitForFrame(t, output.writes)
	if !strings.Contains(initial, "alpha") {
		t.Fatalf("initial frame = %q, want alpha row", initial)
	}
	ticker.channel <- time.Now()
	refreshed := waitForFrame(t, output.writes)
	if !strings.Contains(refreshed, "beta") {
		t.Fatalf("refreshed frame = %q, want beta row", refreshed)
	}

	terminal.setSize(term.Size{Width: 10, Height: 6})
	terminal.resizes <- struct{}{}
	resized := waitForFrame(t, output.writes)
	lines := regexp.MustCompile(`\x1b\[\d+;1H`).Split(resized, -1)[1:]
	if len(lines) > 6 {
		t.Fatalf("resized frame has %d lines, want at most 6: %q", len(lines), resized)
	}
	for _, line := range lines {
		if cells.Width(line) > 10 {
			t.Fatalf("resized frame line %q exceeds new width", line)
		}
	}
	if !strings.Contains(resized, "RUN") || !strings.Contains(resized, "1 plan") {
		t.Fatalf("resized frame lost plan context: %q", resized)
	}

	if _, err := writer.Write([]byte("q")); err != nil {
		t.Fatal(err)
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(30 * time.Second):
		t.Fatal("event loop did not quit")
	}
}

func TestRefreshPreservesSelectedPlanBeforeAction(t *testing.T) {
	tests := []struct {
		name       string
		initial    monitor.Snapshot
		selected   int
		refreshed  monitor.Snapshot
		wantIndex  int
		wantRepoID string
		wantCWD    string
		wantPlanID string
	}{
		{
			name: "collector reordering",
			initial: monitor.Snapshot{Rows: []monitor.Row{
				{RepositoryID: "repo-a", RepositoryRoot: "/repos/alpha", PlanID: "shared", Status: "planned"},
				{RepositoryID: "repo-b", RepositoryRoot: "/repos/beta", PlanID: "shared", Status: "planned"},
			}},
			refreshed: monitor.Snapshot{Rows: []monitor.Row{
				{RepositoryID: "repo-b", RepositoryRoot: "/repos/beta", PlanID: "shared", Status: "planned"},
				{RepositoryID: "repo-a", RepositoryRoot: "/repos/alpha", PlanID: "shared", Status: "planned"},
			}},
			wantIndex:  1,
			wantRepoID: "repo-a",
			wantCWD:    "/repos/alpha",
			wantPlanID: "shared",
		},
		{
			name: "attention change preserves collector position",
			initial: monitor.Snapshot{Rows: []monitor.Row{
				{RepositoryID: "repo-target", RepositoryRoot: "/repos/target", PlanID: "target", Status: "planned"},
				{RepositoryID: "repo-other", RepositoryRoot: "/repos/other", PlanID: "other", Status: "planned", AttentionReasons: []monitor.AttentionReason{monitor.AttentionBlocked}},
			}},
			selected: 0,
			refreshed: monitor.Snapshot{Rows: []monitor.Row{
				{RepositoryID: "repo-target", RepositoryRoot: "/repos/target", PlanID: "target", Status: "planned", AttentionReasons: []monitor.AttentionReason{monitor.AttentionBlocked}},
				{RepositoryID: "repo-other", RepositoryRoot: "/repos/other", PlanID: "other", Status: "planned"},
			}},
			wantIndex:  0,
			wantRepoID: "repo-target",
			wantCWD:    "/repos/target",
			wantPlanID: "target",
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			var requests []CommandRequest
			actions, err := NewActions(ActionOptions{
				Executable: "tao",
				Launcher: func(_ context.Context, request CommandRequest) error {
					requests = append(requests, request)
					return nil
				},
			})
			if err != nil {
				t.Fatal(err)
			}
			state := loopState{snapshot: test.initial, selected: test.selected}

			state.replaceSnapshot(test.refreshed)
			row, ok := state.selectedRow()
			if !ok || state.selected != test.wantIndex || row.RepositoryID != test.wantRepoID || row.PlanID != test.wantPlanID {
				t.Fatalf("selection after refresh index=%d row=%+v ok=%t, want index=%d repo=%q plan=%q", state.selected, row, ok, test.wantIndex, test.wantRepoID, test.wantPlanID)
			}
			if quit := (App{Actions: actions}).handleKey(context.Background(), &state, term.KeyEvent{Key: term.KeyRune, Rune: 'r'}); quit {
				t.Fatal("run action unexpectedly quit")
			}
			if len(requests) != 1 {
				t.Fatalf("action requests = %+v, want one", requests)
			}
			request := requests[0]
			if request.CWD != test.wantCWD || len(request.Args) != 2 || request.Args[0] != "run" || request.Args[1] != test.wantPlanID {
				t.Fatalf("action request = %+v, want cwd=%q args=[run %s]", request, test.wantCWD, test.wantPlanID)
			}
		})
	}
}

func TestRunRestoresTerminalOnContextCancellation(t *testing.T) {
	terminal := &fakeTerminal{size: term.Size{Width: 80, Height: 24}, resizes: make(chan struct{})}
	ticker := &fakeTicker{channel: make(chan time.Time)}
	collector := &fakeCollector{snapshots: []monitor.Snapshot{{}}}
	output := &recordingWriter{writes: make(chan string, 16)}
	reader, writer := io.Pipe()
	defer func() { _ = reader.Close() }()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() {
		done <- (App{Input: reader, Output: output, Terminal: terminal, Ticker: ticker, Collector: collector}).Run(ctx)
	}()
	_ = waitForFrame(t, output.writes)
	cancel()

	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(30 * time.Second):
		t.Fatal("event loop did not exit after cancellation")
	}
	_ = writer.Close()
	entered, restored := terminal.state()
	if !entered || !restored {
		t.Fatalf("terminal state entered=%t restored=%t after cancellation", entered, restored)
	}
}

func TestRunRestoresTerminalBeforeResumingPanic(t *testing.T) {
	terminal := &fakeTerminal{size: term.Size{Width: 80, Height: 24}, resizes: make(chan struct{})}
	ticker := &fakeTicker{channel: make(chan time.Time)}
	output := &recordingWriter{writes: make(chan string, 16)}

	defer func() {
		if recovered := recover(); recovered != "collector panic" {
			t.Fatalf("recovered %v, want collector panic", recovered)
		}
		entered, restored := terminal.state()
		if !entered || !restored {
			t.Fatalf("terminal state entered=%t restored=%t after panic", entered, restored)
		}
		if !ticker.wasStopped() {
			t.Fatal("refresh ticker was not stopped after panic")
		}
	}()

	_ = (App{
		Input:     strings.NewReader(""),
		Output:    output,
		Terminal:  terminal,
		Ticker:    ticker,
		Collector: &fakeCollector{panic: true},
	}).Run(context.Background())
}

func TestLoopStateMovesAcrossSectionsAndKeepsHistorySeparate(t *testing.T) {
	state := loopState{
		snapshot: monitor.Snapshot{Rows: []monitor.Row{
			{PlanID: "running", Liveness: monitor.LivenessLive},
			{PlanID: "attention", AttentionReasons: []monitor.AttentionReason{monitor.AttentionBlocked}},
			{PlanID: "planned"},
			{PlanID: "completed", Status: plan.StatusCompleted},
			{PlanID: "abandoned", Status: plan.StatusAbandoned},
		}},
	}
	if quit := state.handleKey(term.KeyEvent{Key: term.KeyArrowDown}); quit || state.selected != 1 {
		t.Fatalf("down across section boundary quit=%t selected=%d, want false, 1", quit, state.selected)
	}
	state.selected = 2
	if quit := state.handleKey(term.KeyEvent{Key: term.KeyRune, Rune: 'h'}); quit {
		t.Fatal("disabled history key unexpectedly quit")
	}
	if rows := state.visibleRows(); len(rows) != 3 || state.selected != 2 {
		t.Fatalf("history key changed visible rows or selection: rows=%d selected=%d", len(rows), state.selected)
	}
}

func TestPlanAndNoteListsSupportVimStyleTopAndBottomJumps(t *testing.T) {
	tests := []struct {
		name  string
		state loopState
		last  int
	}{
		{
			name: "plans",
			state: loopState{snapshot: monitor.Snapshot{Rows: []monitor.Row{
				{PlanID: "one"}, {PlanID: "two"}, {PlanID: "three"},
			}}, selected: 1},
			last: 2,
		},
		{
			name: "notes",
			state: loopState{page: PageNotes, noteSnapshot: note.Snapshot{Notes: []note.CatalogNote{
				{ID: "one"}, {ID: "two"}, {ID: "three"},
			}}, selected: 1},
			last: 2,
		},
	}
	app := App{}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			state := test.state
			app.handleKey(context.Background(), &state, term.KeyEvent{Key: term.KeyRune, Rune: 'g'})
			if state.selected != 1 || !state.listTopPending {
				t.Fatalf("first g selection=%d pending=%t, want 1 and true", state.selected, state.listTopPending)
			}
			app.handleKey(context.Background(), &state, term.KeyEvent{Key: term.KeyRune, Rune: 'g'})
			if state.selected != 0 || state.listTopPending {
				t.Fatalf("gg selection=%d pending=%t, want top and false", state.selected, state.listTopPending)
			}
			app.handleKey(context.Background(), &state, term.KeyEvent{Key: term.KeyRune, Rune: 'G'})
			if state.selected != test.last {
				t.Fatalf("G selection=%d, want bottom %d", state.selected, test.last)
			}

			state.selected = 1
			app.handleKey(context.Background(), &state, term.KeyEvent{Key: term.KeyRune, Rune: 'g'})
			app.handleKey(context.Background(), &state, term.KeyEvent{Key: term.KeyRune, Rune: 'j'})
			if state.selected != 2 || state.listTopPending {
				t.Fatalf("interrupted g then j selection=%d pending=%t, want 2 and false", state.selected, state.listTopPending)
			}
			app.handleKey(context.Background(), &state, term.KeyEvent{Key: term.KeyRune, Rune: 'g'})
			if state.selected != 2 {
				t.Fatalf("new first g moved selection to %d", state.selected)
			}
		})
	}
}

func TestFilterComposesWithWarningsHistoryAndRefresh(t *testing.T) {
	state := loopState{
		snapshot: monitor.Snapshot{Rows: []monitor.Row{
			{Kind: monitor.RowKindRepositoryWarning, RepositoryID: "repo-a", RepositoryName: "alpha", Status: "invalid"},
			{Kind: monitor.RowKindPlan, RepositoryID: "repo-b", RepositoryName: "beta", PlanID: "other", Status: "planned"},
			{Kind: monitor.RowKindPlan, RepositoryID: "repo-a", RepositoryName: "alpha", PlanID: "target", Status: "planned"},
			{Kind: monitor.RowKindPlan, RepositoryID: "repo-a", RepositoryName: "alpha", PlanID: "done", Status: "completed"},
		}},
		selected: 2,
	}

	state.applyFilter(repositoryFilter("repo-a"))
	row, ok := state.selectedRow()
	if !ok || row.PlanID != "target" || state.selected != 1 {
		t.Fatalf("filtered selection index=%d row=%+v ok=%t", state.selected, row, ok)
	}
	rows := state.visibleRows()
	if len(rows) != 2 || rows[0].Kind != monitor.RowKindRepositoryWarning || rows[1].PlanID != "target" {
		t.Fatalf("focused rows = %+v, want repository warning and target only", rows)
	}

	state.replaceSnapshot(monitor.Snapshot{Rows: []monitor.Row{
		{Kind: monitor.RowKindPlan, RepositoryID: "repo-b", RepositoryName: "beta", PlanID: "other", Status: "planned"},
	}})
	if len(state.visibleRows()) != 0 || state.selected != 0 || !slices.Equal(state.filter.Repositories, []string{"repo-a"}) {
		t.Fatalf("empty filtered refresh rows=%+v selected=%d filter=%+v", state.visibleRows(), state.selected, state.filter)
	}

	state.applyFilter(Filter{})
	if len(state.visibleRows()) != 1 || state.visibleRows()[0].PlanID != "other" {
		t.Fatalf("restored all-repository rows=%+v", state.visibleRows())
	}
}

func TestFilterMenuOpensOnWarningRows(t *testing.T) {
	state := loopState{snapshot: monitor.Snapshot{Rows: []monitor.Row{{
		Kind: monitor.RowKindRepositoryWarning, RepositoryID: "repo-a", RepositoryName: "alpha", Status: "invalid",
	}}}}
	state.handleKey(term.KeyEvent{Key: term.KeyRune, Rune: 'f'})
	if state.filterMenu == nil || !state.filter.IsEmpty() || len(state.filterMenu.repositories) != 1 {
		t.Fatalf("warning row filter menu=%+v filter=%+v", state.filterMenu, state.filter)
	}
}

func TestTopLevelTabNavigationPreservesPlanSelectionAcrossRefresh(t *testing.T) {
	state := loopState{
		snapshot: monitor.Snapshot{Rows: []monitor.Row{
			{RepositoryID: "repo-a", PlanID: "first", Status: "planned"},
			{RepositoryID: "repo-b", PlanID: "target", Status: "planned"},
		}},
		selected: 1,
	}
	if state.activePage() != PagePlans {
		t.Fatalf("initial page = %q, want plans", state.activePage())
	}

	state.handleKey(term.KeyEvent{Key: term.KeyShiftTab})
	if state.activePage() != PageNotes || state.selected != 0 {
		t.Fatalf("Shift+Tab page=%q selection=%d, want notes selection 0", state.activePage(), state.selected)
	}
	state.replaceSnapshot(monitor.Snapshot{Rows: []monitor.Row{
		{RepositoryID: "repo-b", PlanID: "target", Status: "planned"},
		{RepositoryID: "repo-a", PlanID: "first", Status: "planned"},
	}})
	state.handleKey(term.KeyEvent{Key: term.KeyTab})
	row, ok := state.selectedRow()
	if state.activePage() != PagePlans || !ok || state.selected != 0 || row.PlanID != "target" {
		t.Fatalf("Tab page=%q selection=%d row=%+v ok=%t, want preserved target", state.activePage(), state.selected, row, ok)
	}
	for _, want := range []PageID{PageTrends, PageHistory, PageNotes, PagePlans} {
		state.handleKey(term.KeyEvent{Key: term.KeyArrowRight})
		if state.activePage() != want {
			t.Fatalf("right navigation page=%q, want %q", state.activePage(), want)
		}
	}
	state.handleKey(term.KeyEvent{Key: term.KeyShiftTab})
	if state.activePage() != PageNotes {
		t.Fatalf("Shift+Tab from plans page=%q, want notes", state.activePage())
	}
}

func TestNoteSelectionRefreshFocusDetailAndPlanActionIsolation(t *testing.T) {
	state := loopState{
		page: PageNotes,
		noteSnapshot: note.Snapshot{Notes: []note.CatalogNote{
			{RepositoryID: "repo-a", RepositoryName: "alpha", RepositoryRoot: "/alpha", ID: "first", Text: "first"},
			{RepositoryID: "repo-b", RepositoryName: "beta", RepositoryRoot: "/beta", ID: "target", Text: "old"},
		}},
		selected: 1,
	}
	state.replaceNoteSnapshot(note.Snapshot{Notes: []note.CatalogNote{
		{RepositoryID: "repo-b", RepositoryName: "beta", RepositoryRoot: "/beta", ID: "target", Text: "updated"},
		{RepositoryID: "repo-a", RepositoryName: "alpha", RepositoryRoot: "/alpha", ID: "first", Text: "first"},
	}})
	if item, ok := state.selectedNote(); !ok || state.selected != 0 || item.ID != "target" {
		t.Fatalf("refresh selection index=%d item=%+v ok=%t", state.selected, item, ok)
	}

	var requests []CommandRequest
	actions, err := NewActions(ActionOptions{Executable: "tao", Launcher: func(_ context.Context, request CommandRequest) error {
		requests = append(requests, request)
		return nil
	}})
	if err != nil {
		t.Fatal(err)
	}
	app := App{Actions: actions}
	for _, r := range []rune{'r', 'R', 'a', 'A', 'm', 'M', 'h', 'H'} {
		if app.handleKey(context.Background(), &state, term.KeyEvent{Key: term.KeyRune, Rune: r}) {
			t.Fatalf("plan action key %q quit Notes", r)
		}
	}
	if len(requests) != 0 || state.confirm != nil {
		t.Fatalf("plan keys requests=%+v confirm=%#v", requests, state.confirm)
	}

	state.applyFilter(repositoryFilter("repo-b"))
	if len(state.visibleNotes()) != 1 {
		t.Fatalf("filtered notes=%+v", state.visibleNotes())
	}
	app.handleKey(context.Background(), &state, term.KeyEvent{Key: term.KeyEnter})
	if state.noteDetail == nil || state.noteDetail.ID != "target" || state.noteDetail.Text != "updated" {
		t.Fatalf("opened note detail = %+v", state.noteDetail)
	}
	app.handleKey(context.Background(), &state, term.KeyEvent{Key: term.KeyBackspace})
	if state.noteDetail != nil || state.activePage() != PageNotes {
		t.Fatalf("Backspace did not return to Notes: detail=%+v page=%q", state.noteDetail, state.activePage())
	}
}

func TestRunDispatchesCtrlGToSelectedNoteEditor(t *testing.T) {
	terminal := &fakeTerminal{size: term.Size{Width: 80, Height: 20}, resizes: make(chan struct{})}
	ticker := &fakeTicker{channel: make(chan time.Time)}
	collector := &fakeCollector{snapshots: []monitor.Snapshot{{}}}
	item := note.CatalogNote{RepositoryID: "repo", ID: "note", Text: "text"}
	notes := &fakeNoteCollector{snapshots: []note.Snapshot{{Notes: []note.CatalogNote{item}}, {Notes: []note.CatalogNote{item}}}}
	var calls int
	err := (App{
		Input: strings.NewReader("\x1b[Z\x07q"), Output: io.Discard, Terminal: terminal, Ticker: ticker,
		Collector: collector, Notes: notes,
		NoteEditor: noteEditorFunc(func(_ context.Context, got note.CatalogNote) (bool, error) {
			calls++
			if got.ID != item.ID {
				t.Fatalf("edited note = %+v", got)
			}
			return true, nil
		}),
	}).Run(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if calls != 1 || notes.callCount() != 2 || terminal.enterCalls != 2 || terminal.restoreCalls != 2 {
		t.Fatalf("calls=%d note refreshes=%d terminal enter=%d restore=%d", calls, notes.callCount(), terminal.enterCalls, terminal.restoreCalls)
	}
}

func TestEditSelectedNoteSuspendsTerminalRefreshesAndPreservesSelection(t *testing.T) {
	old := note.CatalogNote{RepositoryID: "repo", ID: "note", Text: "old", Tags: []string{"tier1"}}
	updated := old
	updated.Text = "updated"
	updated.Tags = []string{"tier0", "edited"}
	collector := &fakeNoteCollector{snapshots: []note.Snapshot{{Notes: []note.CatalogNote{updated}}}}
	terminal := &fakeTerminal{}
	var edited note.CatalogNote
	app := App{
		Output:   io.Discard,
		Terminal: terminal,
		Notes:    collector,
		NoteEditor: noteEditorFunc(func(_ context.Context, item note.CatalogNote) (bool, error) {
			edited = item
			return true, nil
		}),
	}
	state := loopState{page: PageNotes, noteSnapshot: note.Snapshot{Notes: []note.CatalogNote{old}}}
	handled, err := app.editSelectedNote(context.Background(), &state)
	if err != nil || !handled {
		t.Fatalf("edit handled=%t err=%v", handled, err)
	}
	if edited.ID != old.ID || terminal.restoreCalls != 1 || terminal.enterCalls != 1 {
		t.Fatalf("edited=%+v terminal enter=%d restore=%d", edited, terminal.enterCalls, terminal.restoreCalls)
	}
	selected, ok := state.selectedNote()
	if !ok || selected.Text != "updated" || state.selected != 0 || collector.callCount() != 1 {
		t.Fatalf("refreshed selected=%+v ok=%t index=%d calls=%d", selected, ok, state.selected, collector.callCount())
	}
	if state.noteEditMessage != "Updated note note." {
		t.Fatalf("edit message = %q", state.noteEditMessage)
	}
}

func TestEditSelectedNoteResumesAfterEditorFailureAndShowsMessage(t *testing.T) {
	item := note.CatalogNote{RepositoryID: "repo", ID: "note", Text: "old"}
	terminal := &fakeTerminal{}
	app := App{
		Output:   io.Discard,
		Terminal: terminal,
		NoteEditor: noteEditorFunc(func(context.Context, note.CatalogNote) (bool, error) {
			return false, errors.New("nvim failed")
		}),
	}
	state := loopState{page: PageNotes, noteSnapshot: note.Snapshot{Notes: []note.CatalogNote{item}}}
	handled, err := app.editSelectedNote(context.Background(), &state)
	if err != nil || !handled {
		t.Fatalf("edit handled=%t err=%v", handled, err)
	}
	if terminal.restoreCalls != 1 || terminal.enterCalls != 1 || !strings.Contains(state.noteEditMessage, "nvim failed") {
		t.Fatalf("terminal enter=%d restore=%d message=%q", terminal.enterCalls, terminal.restoreCalls, state.noteEditMessage)
	}
}

func TestNoteCopyKeyCopiesSelectedIDFromListAndDetail(t *testing.T) {
	item := note.CatalogNote{RepositoryID: "repo", ID: "note-123", Text: "text"}
	clipboard := &fakeClipboard{}
	app := App{Clipboard: clipboard}
	state := loopState{page: PageNotes, noteSnapshot: note.Snapshot{Notes: []note.CatalogNote{item}}}

	app.handleKey(context.Background(), &state, term.KeyEvent{Key: term.KeyRune, Rune: 'c'})
	if !slices.Equal(clipboard.values, []string{"note-123"}) || state.noteEditMessage != "Copied note ID note-123." {
		t.Fatalf("list copy values=%v message=%q", clipboard.values, state.noteEditMessage)
	}
	state.noteDetail = &item
	app.handleKey(context.Background(), &state, term.KeyEvent{Key: term.KeyRune, Rune: 'c'})
	if !slices.Equal(clipboard.values, []string{"note-123", "note-123"}) {
		t.Fatalf("detail copy values=%v", clipboard.values)
	}

	clipboard.err = errors.New("clipboard unavailable")
	app.handleKey(context.Background(), &state, term.KeyEvent{Key: term.KeyRune, Rune: 'c'})
	if !strings.Contains(state.noteEditMessage, "clipboard unavailable") {
		t.Fatalf("copy failure message=%q", state.noteEditMessage)
	}
}

func TestNoteDeleteKeysConfirmOrActImmediately(t *testing.T) {
	item := note.CatalogNote{RepositoryID: "repo", ID: "note", Text: "text"}
	actions := &fakeNoteActions{}
	collector := &fakeNoteCollector{snapshots: []note.Snapshot{{}}}
	app := App{Notes: collector, NoteActions: actions}
	state := loopState{page: PageNotes, noteSnapshot: note.Snapshot{Notes: []note.CatalogNote{item}}}

	app.handleKey(context.Background(), &state, term.KeyEvent{Key: term.KeyRune, Rune: 'd'})
	if state.confirm == nil || len(actions.deleted) != 0 || !strings.Contains(state.confirmMessage(), "archives it") {
		t.Fatalf("lowercase delete confirm=%#v deleted=%v", state.confirm, actions.deleted)
	}
	app.handleKey(context.Background(), &state, term.KeyEvent{Key: term.KeyRune, Rune: 'n'})
	if state.confirm != nil || len(actions.deleted) != 0 {
		t.Fatalf("declined delete confirm=%#v deleted=%v", state.confirm, actions.deleted)
	}

	state.noteDetail = &item
	app.handleKey(context.Background(), &state, term.KeyEvent{Key: term.KeyRune, Rune: 'd'})
	var prompt bytes.Buffer
	promptApp := app
	promptApp.Output = &prompt
	if err := promptApp.writeFrame(state); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(prompt.String(), "archives it and removes it from Notes. [y/n]") {
		t.Fatalf("note detail delete prompt is not visible:\n%s", prompt.String())
	}
	app.handleKey(context.Background(), &state, term.KeyEvent{Key: term.KeyRune, Rune: 'n'})
	app.handleKey(context.Background(), &state, term.KeyEvent{Key: term.KeyRune, Rune: 'D'})
	if len(actions.deleted) != 1 || actions.deleted[0].ID != item.ID || state.confirm != nil || state.noteDetail != nil {
		t.Fatalf("immediate delete deleted=%v confirm=%#v detail=%#v", actions.deleted, state.confirm, state.noteDetail)
	}
	if !strings.Contains(state.noteEditMessage, "Deleted note") || collector.callCount() != 1 {
		t.Fatalf("delete message=%q refreshes=%d", state.noteEditMessage, collector.callCount())
	}
}

func TestNoteNumberKeysReplaceTierAndRefreshSelection(t *testing.T) {
	item := note.CatalogNote{RepositoryID: "repo", ID: "note", Text: "text", Tags: []string{"tier3", "backend"}}
	actions := &fakeNoteActions{changed: true}
	collector := &fakeNoteCollector{snapshots: []note.Snapshot{
		{Notes: []note.CatalogNote{item}}, {Notes: []note.CatalogNote{item}},
		{Notes: []note.CatalogNote{item}}, {Notes: []note.CatalogNote{item}},
	}}
	app := App{Notes: collector, NoteActions: actions}
	state := loopState{page: PageNotes, noteSnapshot: note.Snapshot{Notes: []note.CatalogNote{item}}}
	for tier := 0; tier <= 3; tier++ {
		app.handleKey(context.Background(), &state, term.KeyEvent{Key: term.KeyRune, Rune: rune('0' + tier)})
	}
	if !slices.Equal(actions.tiers, []int{0, 1, 2, 3}) {
		t.Fatalf("tier updates = %v", actions.tiers)
	}
	if collector.callCount() != 4 || state.selected != 0 || !strings.Contains(state.noteEditMessage, "tier3") {
		t.Fatalf("tier refreshes=%d selected=%d message=%q", collector.callCount(), state.selected, state.noteEditMessage)
	}
}

func TestAdjacentNoteDetails(t *testing.T) {
	first := note.CatalogNote{RepositoryID: "a", ID: "same", Text: "match\n" + strings.Repeat("body\n", 30), Tags: []string{"tier1"}}
	second := note.CatalogNote{RepositoryID: "b", ID: "same", Text: first.Text, Tags: []string{"tier2"}}
	hidden := note.CatalogNote{RepositoryID: "a", ID: "hidden", Text: "excluded", Tags: []string{"tier0"}}
	state := loopState{page: PageNotes, searchQuery: "match", noteSnapshot: note.Snapshot{Notes: []note.CatalogNote{second, hidden, first}}, noteDetail: &first, noteDetailOffset: 3, size: term.Size{Width: 80, Height: 12}}
	press := func(key term.Key) { (App{}).handleKey(context.Background(), &state, term.KeyEvent{Key: key}) }
	press(term.KeyArrowLeft)
	if state.noteDetailOffset != 3 {
		t.Fatal("boundary reset scroll")
	}
	press(term.KeyArrowRight)
	if noteIdentity(*state.noteDetail) != noteIdentity(second) || state.selected != 1 || state.noteDetailOffset != 0 {
		t.Fatalf("switch: %+v", state)
	}
	press(term.KeyArrowDown)
	press(term.KeyArrowRight)
	if state.noteDetailOffset != 1 {
		t.Fatal("right boundary changed scroll")
	}
	press(term.KeyArrowUp)
	if state.noteDetailOffset != 0 {
		t.Fatal("up did not scroll")
	}
	press(term.KeyArrowLeft)
	if noteIdentity(*state.noteDetail) != noteIdentity(first) || state.selected != 0 {
		t.Fatal("left did not return to first note")
	}
	press(term.KeyArrowRight)
	second.Tags = []string{"tier0"}
	state.replaceNoteSnapshot(note.Snapshot{Notes: []note.CatalogNote{first, second}})
	state.refreshNoteDetail()
	if state.selected != 0 || noteIdentity(*state.noteDetail) != noteIdentity(second) {
		t.Fatal("refresh lost identity")
	}
	press(term.KeyArrowRight)
	if noteIdentity(*state.noteDetail) != noteIdentity(first) || state.selected != 1 {
		t.Fatal("did not follow refreshed tier order")
	}
	press(term.KeyBackspace)
	if state.noteDetail != nil || state.selected != 1 {
		t.Fatal("back lost selection")
	}
	state.noteDetail = &first
	state.filter = repositoryFilter("a")
	state.noteDetailOffset = 2
	for _, key := range []term.Key{term.KeyArrowLeft, term.KeyArrowRight} {
		press(key)
	}
	if state.noteDetailOffset != 2 || noteIdentity(*state.noteDetail) != noteIdentity(first) {
		t.Fatal("singleton moved")
	}
	state.searchQuery = "no matches"
	press(term.KeyArrowRight)
	press(term.KeyArrowLeft)
	if state.noteDetailOffset != 2 {
		t.Fatal("empty visibility moved")
	}
	state.replaceNoteSnapshot(note.Snapshot{})
	state.refreshNoteDetail()
	if state.noteDetail != nil {
		t.Fatal("removed detail stayed open")
	}
}

func TestAdjacentSliceDetails(t *testing.T) {
	for _, count := range []int{0, 1, 2} {
		t.Run(fmt.Sprint(count), func(t *testing.T) {
			p := &plan.PlanDetail{}
			for i := 0; i < count; i++ {
				p.Slices.Slices = append(p.Slices.Slices, plan.Slice{ID: fmt.Sprint(i), Tasks: []string{strings.Repeat("task\n", 30)}})
				p.State.Plan.PendingSlices = append(p.State.Plan.PendingSlices, fmt.Sprint(i))
			}
			d := &detailState{plan: p, row: monitor.Row{PlanID: "one"}, selectedSliceID: "0", activeTab: detailTabSlices, sliceOpen: true, sliceOffset: 2, sliceLogs: map[string]string{"0": "first-log", "1": "second-log"}}
			cancelled := false
			d.cancel = func() { cancelled = true }
			state := loopState{detail: d, snapshot: monitor.Snapshot{Rows: []monitor.Row{{PlanID: "one"}, {PlanID: "two"}}}, size: term.Size{Width: 80, Height: 12}}
			otherPlan := &plan.PlanDetail{State: plan.State{Plan: plan.PlanState{PendingSlices: []string{"other"}}}, Slices: plan.SlicesFile{Slices: []plan.Slice{{ID: "other"}}}}
			app := App{Details: &fakeDetailRepository{detail: otherPlan}}
			press := func(key term.Key) { app.handleKey(context.Background(), &state, term.KeyEvent{Key: key}) }
			press(term.KeyArrowLeft)
			if d.sliceOffset != 2 {
				t.Fatal("left boundary reset scroll")
			}
			press(term.KeyArrowRight)
			if count == 2 {
				if d.selectedSliceID != "1" || d.sliceOffset != 0 {
					t.Fatal("did not switch slice")
				}
				var output bytes.Buffer
				app.Output = &output
				frameState := state
				frameState.size.Height = 0
				if err := app.writeFrame(frameState); err != nil {
					t.Fatal(err)
				}
				frame := output.String()
				if !strings.Contains(frame, "second-log") || strings.Contains(frame, "first-log") {
					t.Fatal("wrong log")
				}
				press(term.KeyArrowDown)
				press(term.KeyArrowRight)
				if d.sliceOffset != 1 {
					t.Fatal("right boundary reset scroll")
				}
				press(term.KeyArrowUp)
				if d.sliceOffset != 0 {
					t.Fatal("up did not scroll")
				}
				press(term.KeyArrowLeft)
				if d.selectedSliceID != "0" || d.sliceOffset != 0 {
					t.Fatal("left did not switch")
				}
			} else if d.sliceOffset != 2 {
				t.Fatal("empty/singleton moved")
			}
			if state.detail != d || d.plan != p || d.row.PlanID != "one" || cancelled || state.selected != 0 {
				t.Fatal("changed parent or follower")
			}
			press(term.KeyBackspace)
			if d.sliceOpen || d.selectedSliceID != "0" || d.activeTab != detailTabSlices {
				t.Fatal("back lost slice selection")
			}
			press(term.KeyTab)
			if d.activeTab == detailTabSlices {
				t.Fatal("plan Tab stopped working")
			}
		})
	}
}

func TestNoteDetailNavigationAndViewportClamping(t *testing.T) {
	item := note.CatalogNote{RepositoryID: "repo", ID: "note", Text: "one\ntwo\nthree\nfour\nfive"}
	state := loopState{
		noteDetail: &item,
		size:       term.Size{Width: 80, Height: 10},
	}
	app := App{}
	app.handleKey(context.Background(), &state, term.KeyEvent{Key: term.KeyRune, Rune: 'G'})
	if state.noteDetailOffset != 4 {
		t.Fatalf("end offset = %d, want 4", state.noteDetailOffset)
	}
	app.handleKey(context.Background(), &state, term.KeyEvent{Key: term.KeyArrowUp})
	app.handleKey(context.Background(), &state, term.KeyEvent{Key: term.KeyRune, Rune: 'j'})
	if state.noteDetailOffset != 4 {
		t.Fatalf("up/down offset = %d, want 4", state.noteDetailOffset)
	}

	state.size.Height = 12
	state.clampNoteDetailOffset()
	if state.noteDetailOffset != 2 {
		t.Fatalf("resized offset = %d, want 2", state.noteDetailOffset)
	}

	state.noteSnapshot = note.Snapshot{Notes: []note.CatalogNote{{RepositoryID: "repo", ID: "note", Text: "short"}}}
	state.refreshNoteDetail()
	if state.noteDetailOffset != 0 || state.noteDetail.Text != "short" {
		t.Fatalf("refreshed detail offset=%d note=%+v, want short note at top", state.noteDetailOffset, state.noteDetail)
	}
}

func TestNoteDetailClosesWhenRefreshedNoteDisappears(t *testing.T) {
	tests := []struct {
		name     string
		snapshot note.Snapshot
	}{
		{
			name: "archived",
			snapshot: note.Snapshot{Notes: []note.CatalogNote{
				{RepositoryID: "repo", ID: "other", Text: "still open"},
			}},
		},
		{name: "removed", snapshot: note.Snapshot{}},
		{
			name: "malformed record",
			snapshot: note.Snapshot{Warnings: []note.CatalogWarning{{
				Kind:         note.CatalogWarningRecord,
				RepositoryID: "repo",
				Path:         "note.json",
				Err:          errors.New("invalid note"),
			}}},
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			item := note.CatalogNote{RepositoryID: "repo", ID: "note", Text: "stale"}
			state := loopState{
				noteSnapshot:     test.snapshot,
				noteDetail:       &item,
				noteDetailOffset: 3,
			}

			state.refreshNoteDetail()

			if state.noteDetail != nil || state.noteDetailOffset != 0 {
				t.Fatalf("refreshed missing detail=%+v offset=%d, want closed detail at top", state.noteDetail, state.noteDetailOffset)
			}
		})
	}
}

func TestNotesTabKeepsSharedFocusAndRejectsPlanOnlyKeys(t *testing.T) {
	var requests []CommandRequest
	actions, err := NewActions(ActionOptions{
		Executable: "tao",
		Launcher: func(_ context.Context, request CommandRequest) error {
			requests = append(requests, request)
			return nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	state := loopState{
		snapshot: monitor.Snapshot{Rows: []monitor.Row{{
			Kind: monitor.RowKindPlan, RepositoryID: "repo-a", RepositoryName: "alpha", RepositoryRoot: "/alpha", PlanID: "plan", PlanDir: "/plans/plan", Status: "planned",
		}}},
	}
	app := App{Actions: actions}
	state.applyFilter(repositoryFilter("repo-a"))
	app.handleKey(context.Background(), &state, term.KeyEvent{Key: term.KeyShiftTab})
	if state.activePage() != PageNotes || !slices.Equal(state.filter.Repositories, []string{"repo-a"}) {
		t.Fatalf("notes page=%q filter=%+v, want shared repo-a filter", state.activePage(), state.filter)
	}

	for _, key := range []term.KeyEvent{
		{Key: term.KeyRune, Rune: 'r'},
		{Key: term.KeyRune, Rune: 'a'},
		{Key: term.KeyRune, Rune: 'm'},
		{Key: term.KeyRune, Rune: 'M'},
		{Key: term.KeyRune, Rune: 'h'},
		{Key: term.KeyEnter},
	} {
		if quit := app.handleKey(context.Background(), &state, key); quit {
			t.Fatalf("notes key %+v unexpectedly quit", key)
		}
	}
	if len(requests) != 0 || state.detail != nil {
		t.Fatalf("notes plan isolation requests=%+v detail=%#v", requests, state.detail)
	}

	for _, r := range "fcf" {
		app.handleKey(context.Background(), &state, term.KeyEvent{Key: term.KeyRune, Rune: r})
	}
	if !state.filter.IsEmpty() {
		t.Fatalf("shared filter was not cleared from Notes: %+v", state.filter)
	}
	if quit := app.handleKey(context.Background(), &state, term.KeyEvent{Key: term.KeyRune, Rune: 'q'}); !quit {
		t.Fatal("q did not quit from Notes")
	}
}

func TestPlanDetailTabsUseLifecycleDefaultsAndPreserveReloadSelection(t *testing.T) {
	detail := &plan.PlanDetail{State: plan.State{Plan: plan.PlanState{ID: "plan-a"}}}
	repository := &fakeDetailRepository{detail: detail, tail: "one\ntwo\nthree\nfour\n"}
	app := App{Details: repository}

	for _, test := range []struct {
		name string
		row  monitor.Row
		want detailTab
	}{
		{name: "planned overview", row: monitor.Row{PlanID: "plan-a", PlanDir: "/plan", Status: plan.StatusPlanned}, want: detailTabOverview},
		{name: "live overview", row: monitor.Row{PlanID: "plan-a", PlanDir: "/plan", Status: plan.StatusInProgress, Liveness: monitor.LivenessLive}, want: detailTabOverview},
	} {
		t.Run(test.name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			state := loopState{size: term.Size{Width: 60, Height: 8}}
			app.openDetail(ctx, &state, test.row)
			if state.detail == nil || state.detail.activeTab != test.want {
				t.Fatalf("opened detail tab = %#v, want %v", state.detail, test.want)
			}
			if test.row.Liveness == monitor.LivenessLive {
				app.handleKey(ctx, &state, term.KeyEvent{Key: term.KeyTab})
				app.handleKey(ctx, &state, term.KeyEvent{Key: term.KeyTab})
				wantOffset := state.detail.maxOffset(detailTabActivity, state.size)
				if state.detail.activeTab != detailTabActivity || state.detail.activityOffset != wantOffset || wantOffset == 0 {
					t.Fatalf("live Activity navigation = tab %v offset %d, want Activity at nonzero tail %d", state.detail.activeTab, state.detail.activityOffset, wantOffset)
				}
			}
			state.detail.activeTab = detailTabSlices
			state.detail.overviewOffset = 1
			app.reloadDetail(ctx, &state)
			if state.detail.activeTab != detailTabSlices || state.detail.overviewOffset != 1 {
				t.Fatalf("reload reset detail navigation: %#v", state.detail)
			}
			state.closeDetail()
		})
	}
}

func TestPlanDetailLocalNavigationBoundsEachTab(t *testing.T) {
	detail := &plan.PlanDetail{
		State: plan.State{
			Status: plan.StatusPlanned,
			Plan: plan.PlanState{PendingSlices: []string{"001-a", "002-b"}, Decision: &plan.Decision{
				Problem: strings.Repeat("problem ", 20), ExpectedBenefit: strings.Repeat("benefit ", 20),
			}},
		},
		Slices: plan.SlicesFile{Slices: []plan.Slice{{ID: "001-a"}, {ID: "002-b"}}},
	}
	state := loopState{detail: &detailState{plan: detail, selectedSliceID: "001-a", log: "one\ntwo\nthree\nfour\nfive\n"}, size: term.Size{Width: 30, Height: 8}}
	app := App{}

	app.handleKey(context.Background(), &state, term.KeyEvent{Key: term.KeyRune, Rune: 'G'})
	if state.detail.overviewOffset != state.detail.maxOffset(detailTabOverview, state.size) || state.detail.overviewOffset == 0 {
		t.Fatalf("Overview G offset = %d", state.detail.overviewOffset)
	}
	app.handleKey(context.Background(), &state, term.KeyEvent{Key: term.KeyTab})
	if state.detail.activeTab != detailTabSlices || state.activePage() != PagePlans {
		t.Fatalf("Tab leaked to root page: tab=%v page=%v", state.detail.activeTab, state.activePage())
	}
	app.handleKey(context.Background(), &state, term.KeyEvent{Key: term.KeyRune, Rune: 'G'})
	if state.detail.selectedSliceID != "002-b" {
		t.Fatalf("Slices G selected %q", state.detail.selectedSliceID)
	}
	app.handleKey(context.Background(), &state, term.KeyEvent{Key: term.KeyTab})
	app.handleKey(context.Background(), &state, term.KeyEvent{Key: term.KeyRune, Rune: 'G'})
	if state.detail.activeTab != detailTabActivity || state.detail.activityOffset != state.detail.maxOffset(detailTabActivity, state.size) {
		t.Fatalf("Activity navigation = tab %v offset %d", state.detail.activeTab, state.detail.activityOffset)
	}
	app.handleKey(context.Background(), &state, term.KeyEvent{Key: term.KeyRune, Rune: 'g'})
	if state.detail.activityOffset != 0 {
		t.Fatalf("Activity g offset = %d", state.detail.activityOffset)
	}
	app.handleKey(context.Background(), &state, term.KeyEvent{Key: term.KeyTab})
	if state.detail.activeTab != detailTabChanges {
		t.Fatalf("missing Changes tab: %v", state.detail.activeTab)
	}
	app.handleKey(context.Background(), &state, term.KeyEvent{Key: term.KeyTab})
	if state.detail.activeTab != detailTabOverview {
		t.Fatalf("Tab did not wrap to Overview: %v", state.detail.activeTab)
	}
	app.handleKey(context.Background(), &state, term.KeyEvent{Key: term.KeyShiftTab})
	if state.detail.activeTab != detailTabChanges {
		t.Fatalf("reverse wrap: %v", state.detail.activeTab)
	}
}

func TestPageKeysMoveLongDetailsByViewport(t *testing.T) {
	detail := &plan.PlanDetail{State: plan.State{Plan: plan.PlanState{
		Title: "Long", Decision: &plan.Decision{Problem: strings.Repeat("problem ", 40), ExpectedBenefit: strings.Repeat("benefit ", 40)},
	}}}
	state := loopState{detail: &detailState{plan: detail}, size: term.Size{Width: 30, Height: 10}}
	app := App{}
	app.handleKey(context.Background(), &state, term.KeyEvent{Key: term.KeyPageDown})
	if state.detail.overviewOffset <= 1 {
		t.Fatalf("PageDown overview offset = %d, want viewport movement", state.detail.overviewOffset)
	}
	app.handleKey(context.Background(), &state, term.KeyEvent{Key: term.KeyPageUp})
	if state.detail.overviewOffset != 0 {
		t.Fatalf("PageUp overview offset = %d, want top", state.detail.overviewOffset)
	}

	tasks := make([]string, 20)
	for index := range tasks {
		tasks[index] = fmt.Sprintf("task-%02d", index)
	}
	state.detail = &detailState{plan: &plan.PlanDetail{
		State:  plan.State{Plan: plan.PlanState{PendingSlices: []string{"slice"}}},
		Slices: plan.SlicesFile{Slices: []plan.Slice{{ID: "slice", Title: "Long slice", Tasks: tasks}}},
	}, selectedSliceID: "slice", sliceOpen: true}
	app.handleKey(context.Background(), &state, term.KeyEvent{Key: term.KeyPageDown})
	if state.detail.sliceOffset <= 1 {
		t.Fatalf("PageDown slice offset = %d, want viewport movement", state.detail.sliceOffset)
	}

	item := note.CatalogNote{ID: "note", Text: strings.Repeat("long note text ", 40)}
	state.detail = nil
	state.noteDetail = &item
	state.size.Height = 16
	app.handleKey(context.Background(), &state, term.KeyEvent{Key: term.KeyPageDown})
	if state.noteDetailOffset <= 1 {
		t.Fatalf("PageDown note offset = %d, want viewport movement", state.noteDetailOffset)
	}
}

func TestPlanDetailRunAfterNavigationAndRefresh(t *testing.T) {
	one := testActionRow()
	two := one
	two.PlanID, two.PlanDir, two.RepositoryID, two.RepositoryRoot = "plan-b", "/data/b", "repo-b", "/repos/b"
	rows := []monitor.Row{one, two}
	launcher := &recordingActionLauncher{}
	actions := newTestActions(t, launcher, nil, nil)
	repository := &fakeDetailRepository{detail: &plan.PlanDetail{}}
	app := App{Actions: actions, Details: repository}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	state := loopState{snapshot: monitor.Snapshot{Rows: rows}, size: term.Size{Width: 80, Height: 20}}
	app.openDetail(ctx, &state, one)
	defer state.closeDetail()
	state.detail.activeTab = detailTabActivity
	app.handleKey(ctx, &state, term.KeyEvent{Key: term.KeyArrowRight})
	app.handleKey(ctx, &state, term.KeyEvent{Key: term.KeyRune, Rune: 'r'})
	if len(launcher.calls) != 1 {
		t.Fatalf("calls = %+v", launcher.calls)
	}
	assertActionRequest(t, launcher.calls[0], two.RepositoryRoot, []string{"run", two.PlanID})
	rows[1].Status = plan.StatusBlocked
	state.refreshDetailRow()
	app.reloadDetail(ctx, &state)
	state.selected = 0 // Display identity remains authoritative even if list selection changes.
	app.handleKey(ctx, &state, term.KeyEvent{Key: term.KeyRune, Rune: 'R'})
	if len(launcher.calls) != 2 {
		t.Fatalf("calls = %+v", launcher.calls)
	}
	assertActionRequest(t, launcher.calls[1], two.RepositoryRoot, []string{"run", "--continue", two.PlanID})
	if state.detail.activeTab != detailTabActivity {
		t.Fatal("run changed active tab")
	}
	// Refresh retains collector order, so the first plan remains to the left.
	app.handleKey(ctx, &state, term.KeyEvent{Key: term.KeyArrowLeft})
	app.handleKey(ctx, &state, term.KeyEvent{Key: term.KeyRune, Rune: 'r'})
	if len(launcher.calls) != 3 {
		t.Fatalf("calls = %+v", launcher.calls)
	}
	assertActionRequest(t, launcher.calls[2], one.RepositoryRoot, []string{"run", one.PlanID})
}

func TestPlanDetailArrowKeysMoveBetweenPlansAndPreserveTab(t *testing.T) {
	rows := []monitor.Row{
		{RepositoryID: "repo", PlanID: "one", PlanDir: "/one", Status: plan.StatusPlanned},
		{RepositoryID: "repo", PlanID: "two", PlanDir: "/two", Status: plan.StatusPlanned},
	}
	repository := &fakeDetailRepository{detail: &plan.PlanDetail{State: plan.State{Plan: plan.PlanState{ID: "loaded"}}}}
	app := App{Details: repository}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	state := loopState{snapshot: monitor.Snapshot{Rows: rows}, size: term.Size{Width: 80, Height: 20}}
	app.openDetail(ctx, &state, rows[0])
	state.detail.activeTab = detailTabSlices

	app.handleKey(ctx, &state, term.KeyEvent{Key: term.KeyArrowRight})
	if state.detail == nil || state.detail.row.PlanID != "two" || state.selected != 1 || state.detail.activeTab != detailTabSlices {
		t.Fatalf("right navigation state = selected %d detail %#v", state.selected, state.detail)
	}
	app.handleKey(ctx, &state, term.KeyEvent{Key: term.KeyArrowLeft})
	if state.detail == nil || state.detail.row.PlanID != "one" || state.selected != 0 || state.detail.activeTab != detailTabSlices {
		t.Fatalf("left navigation state = selected %d detail %#v", state.selected, state.detail)
	}
	app.handleKey(ctx, &state, term.KeyEvent{Key: term.KeyArrowLeft})
	if state.detail == nil || state.detail.row.PlanID != "one" || state.selected != 0 {
		t.Fatalf("left boundary changed plan: selected %d detail %#v", state.selected, state.detail)
	}
	state.closeDetail()
}

func TestPlanDetailOverviewPromotesInspectionFindingsAndKeepsBottomReachable(t *testing.T) {
	detail := &plan.PlanDetail{State: plan.State{Status: plan.StatusPlanned, Plan: plan.PlanState{ID: "plan-a"}}}
	inspection := detailInspectionView{status: detailInspectionReady, findings: []DetailFinding{
		{Severity: "info", Message: "info: " + strings.Repeat("first wrapped finding ", 5)},
		{Severity: "warning", Message: strings.Repeat("second wrapped finding ", 5)},
		{Severity: "warning", Message: "last-finding"},
	}}
	state := loopState{
		detail: &detailState{plan: detail, activeTab: detailTabOverview, inspection: inspection},
		size:   term.Size{Width: 32, Height: 10},
	}

	all := strings.Join(renderOverviewPane(detail, monitor.Row{}, 32, 1_000, 0, inspection, theme.Default().Palette(theme.ProfileNone), false), "\n")
	if !strings.Contains(all, "! ATTENTION\n  • first wrapped") || !strings.Contains(all, "last-finding") || strings.Index(all, "! ATTENTION") > strings.Index(all, "CONTEXT") {
		t.Fatalf("inspection findings were not rendered as a compact warning block above Context:\n%s", all)
	}
	if strings.Contains(all, "\n\n! ATTENTION") {
		t.Fatalf("attention block was separated from summary metadata:\n%s", all)
	}
	if strings.Contains(all, "warning:") || strings.Contains(all, "info:") {
		t.Fatalf("attention findings retained redundant severity prefixes:\n%s", all)
	}
	for _, redundant := range []string{"PROGRESS", "SEQUENCE", "DISPOSITION"} {
		if strings.Contains(all, redundant) {
			t.Fatalf("overview retained redundant %s detail:\n%s", redundant, all)
		}
	}

	(App{}).handleKey(context.Background(), &state, term.KeyEvent{Key: term.KeyRune, Rune: 'G'})
	frame := RenderDetail(DetailModel{
		Plan:           detail,
		ActiveTab:      detailTabOverview,
		OverviewOffset: state.detail.overviewOffset,
		Inspection:     inspection,
		Width:          state.size.Width,
		Height:         state.size.Height,
	})
	if !strings.Contains(frame, "SCOPE") {
		t.Fatalf("Overview G did not reach final section at offset %d:\n%s", state.detail.overviewOffset, frame)
	}
}

func TestPlanDetailOverviewTogglesScopeExpansion(t *testing.T) {
	state := loopState{
		detail: &detailState{plan: &plan.PlanDetail{}, activeTab: detailTabOverview},
		size:   term.Size{Width: 80, Height: 24},
	}
	app := App{}
	if quit := app.handleKey(context.Background(), &state, term.KeyEvent{Key: term.KeyRune, Rune: 'e'}); quit || !state.detail.scopeExpanded {
		t.Fatalf("e scope toggle quit=%t expanded=%t, want false/true", quit, state.detail.scopeExpanded)
	}
	if quit := app.handleKey(context.Background(), &state, term.KeyEvent{Key: term.KeyRune, Rune: 'E'}); quit || state.detail.scopeExpanded {
		t.Fatalf("E scope toggle quit=%t expanded=%t, want false/false", quit, state.detail.scopeExpanded)
	}
	state.detail.activeTab = detailTabSlices
	app.handleKey(context.Background(), &state, term.KeyEvent{Key: term.KeyRune, Rune: 'e'})
	if state.detail.scopeExpanded {
		t.Fatal("scope toggle acted outside Overview")
	}
}

func TestNestedSliceDetailScrollPreservesSliceSelectionAndReturnsToSlices(t *testing.T) {
	tasks := make([]string, 20)
	for index := range tasks {
		tasks[index] = fmt.Sprintf("task-%02d", index+1)
	}
	detail := &plan.PlanDetail{
		State: plan.State{Plan: plan.PlanState{PendingSlices: []string{"001-work", "002-next"}}},
		Slices: plan.SlicesFile{Slices: []plan.Slice{
			{ID: "001-work", Title: "Work", Goal: "goal", Context: "context", Tasks: tasks},
			{ID: "002-next", Title: "Next"},
		}},
	}
	state := loopState{
		detail: &detailState{plan: detail, selectedSliceID: "001-work", activeTab: detailTabSlices, sliceOpen: true},
		size:   term.Size{Width: 40, Height: 12},
	}
	app := App{}
	app.handleKey(context.Background(), &state, term.KeyEvent{Key: term.KeyRune, Rune: 'G'})
	if state.detail.sliceOffset == 0 || state.detail.selectedSliceID != "001-work" {
		t.Fatalf("nested G offset=%d selected=%q", state.detail.sliceOffset, state.detail.selectedSliceID)
	}
	state.size.Height = 30
	state.detail.clampOffsets(state.size)
	if state.detail.sliceOffset != state.detail.sliceMaxOffset(state.size) {
		t.Fatalf("resized nested offset=%d max=%d", state.detail.sliceOffset, state.detail.sliceMaxOffset(state.size))
	}
	app.handleKey(context.Background(), &state, term.KeyEvent{Key: term.KeyBackspace})
	if state.detail.sliceOpen || state.detail.sliceOffset != 0 || state.detail.activeTab != detailTabSlices || state.detail.selectedSliceID != "001-work" {
		t.Fatalf("nested return changed Slices state: %#v", state.detail)
	}
}

func TestTabNavigationDoesNotEscapeConfirmationsOrDetails(t *testing.T) {
	state := loopState{}
	state.beginConfirm("Continue?", nil)
	(App{}).handleKey(context.Background(), &state, term.KeyEvent{Key: term.KeyTab})
	if state.activePage() != PagePlans || state.confirm == nil {
		t.Fatalf("Tab changed page or confirmation: page=%q confirm=%#v", state.activePage(), state.confirm)
	}

	state.confirm = nil
	state.detail = &detailState{}
	(App{}).handleKey(context.Background(), &state, term.KeyEvent{Key: term.KeyArrowRight})
	if state.activePage() != PagePlans || state.detail == nil {
		t.Fatalf("right changed page or detail: page=%q detail=%#v", state.activePage(), state.detail)
	}
}

func TestShortcutLegendToggleEscapeAndModalKeys(t *testing.T) {
	state := loopState{snapshot: monitor.Snapshot{Rows: []monitor.Row{{PlanID: "one"}, {PlanID: "two"}}}}
	app := App{}

	if quit := app.handleKey(context.Background(), &state, term.KeyEvent{Key: term.KeyRune, Rune: '?'}); quit || !state.showShortcuts {
		t.Fatalf("? toggle quit=%t show=%t, want open legend", quit, state.showShortcuts)
	}
	app.handleKey(context.Background(), &state, term.KeyEvent{Key: term.KeyArrowDown})
	if state.selected != 0 {
		t.Fatalf("modal shortcut legend allowed background selection to move to %d", state.selected)
	}
	if quit := app.handleKey(context.Background(), &state, term.KeyEvent{Key: term.KeyEsc}); quit || state.showShortcuts {
		t.Fatalf("Esc close quit=%t show=%t, want closed legend", quit, state.showShortcuts)
	}

	app.handleKey(context.Background(), &state, term.KeyEvent{Key: term.KeyRune, Rune: '?'})
	if quit := app.handleKey(context.Background(), &state, term.KeyEvent{Key: term.KeyBackspace}); quit || state.showShortcuts {
		t.Fatalf("Backspace close quit=%t show=%t, want closed legend", quit, state.showShortcuts)
	}

	app.handleKey(context.Background(), &state, term.KeyEvent{Key: term.KeyRune, Rune: '?'})
	if quit := app.handleKey(context.Background(), &state, term.KeyEvent{Key: term.KeyRune, Rune: '?'}); quit || state.showShortcuts {
		t.Fatalf("second ? quit=%t show=%t, want toggled closed", quit, state.showShortcuts)
	}
}

func TestRootQuitKeysAndWIPDefault(t *testing.T) {
	base := time.Date(2026, 8, 19, 12, 0, 0, 0, time.UTC)
	now := base
	state := loopState{
		snapshot: monitor.Snapshot{Rows: []monitor.Row{
			{PlanID: "active", Status: plan.StatusPlanned},
			{PlanID: "done", Status: plan.StatusCompleted},
			{PlanID: "abandoned", Status: plan.StatusAbandoned},
		}},
		now: func() time.Time { return now },
	}
	if rows := state.visibleRows(); len(rows) != 1 || rows[0].PlanID != "active" {
		t.Fatalf("initial visible rows = %+v, want unfinished plans only", rows)
	}
	if quit := state.handleKey(term.KeyEvent{Key: term.KeyBackspace}); quit {
		t.Fatal("root Backspace unexpectedly quit")
	}
	if quit := state.handleKey(term.KeyEvent{Key: term.KeyEsc}); quit {
		t.Fatal("first root Escape unexpectedly quit")
	}
	// These injected clock advances exercise the double-Escape window, not scheduling.
	now = base.Add(500 * time.Millisecond)
	if quit := state.handleKey(term.KeyEvent{Key: term.KeyEsc}); !quit {
		t.Fatal("second root Escape within one second did not quit")
	}

	state.lastRootEscape = time.Time{}
	now = base
	state.handleKey(term.KeyEvent{Key: term.KeyEsc})
	now = base.Add(time.Second + time.Nanosecond)
	if quit := state.handleKey(term.KeyEvent{Key: term.KeyEsc}); quit {
		t.Fatal("stale Escape sequence unexpectedly quit")
	}
	state.handleKey(term.KeyEvent{Key: term.KeyRune, Rune: 'j'})
	now = now.Add(100 * time.Millisecond)
	if quit := state.handleKey(term.KeyEvent{Key: term.KeyEsc}); quit {
		t.Fatal("interrupted Escape sequence unexpectedly quit")
	}
	if quit := state.handleKey(term.KeyEvent{Key: term.KeyRune, Rune: 'q'}); !quit {
		t.Fatal("q did not quit at root")
	}
}

func TestQQuitsGloballyButDeclinesConfirmation(t *testing.T) {
	state := loopState{detail: &detailState{}}
	if quit := (App{}).handleKey(context.Background(), &state, term.KeyEvent{Key: term.KeyRune, Rune: 'Q'}); !quit {
		t.Fatal("q did not quit from detail")
	}

	state = loopState{}
	called := false
	state.beginConfirm("Continue?", func(accepted bool) {
		called = true
		if accepted {
			t.Fatal("q accepted confirmation")
		}
	})
	if quit := (App{}).handleKey(context.Background(), &state, term.KeyEvent{Key: term.KeyRune, Rune: 'q'}); quit {
		t.Fatal("q quit instead of declining confirmation")
	}
	if !called || state.confirm != nil {
		t.Fatalf("q confirmation decline called=%t prompt=%#v", called, state.confirm)
	}
}

func TestOutputSupportsColorResolvesProfileFromEnvironmentAndTerminal(t *testing.T) {
	writer := terminalRecordingWriter{terminal: true}
	t.Setenv("TERM", "xterm-256color")
	t.Setenv("COLORTERM", "")
	t.Setenv("CLICOLOR", "")
	t.Setenv("CLICOLOR_FORCE", "")
	t.Setenv("NO_COLOR", "")
	if got := outputSupportsColor(writer); got != theme.ProfileANSI256 {
		t.Fatalf("terminal profile = %s, want %s", got, theme.ProfileANSI256)
	}
	t.Setenv("NO_COLOR", "1")
	if got := outputSupportsColor(writer); got != theme.ProfileNone {
		t.Fatalf("NO_COLOR profile = %s, want none", got)
	}
	t.Setenv("NO_COLOR", "")
	t.Setenv("TERM", "dumb")
	if got := outputSupportsColor(writer); got != theme.ProfileNone {
		t.Fatalf("dumb terminal profile = %s, want none", got)
	}
	t.Setenv("TERM", "xterm-256color")
	if got := outputSupportsColor(&recordingWriter{writes: make(chan string, 1)}); got != theme.ProfileNone {
		t.Fatalf("non-terminal profile = %s, want none", got)
	}
}

type terminalRecordingWriter struct {
	terminal bool
}

func (w terminalRecordingWriter) Write(value []byte) (int, error) { return len(value), nil }
func (w terminalRecordingWriter) IsTerminal() bool                { return w.terminal }

func TestConfirmPromptHandlesYesNoAndEscape(t *testing.T) {
	tests := []struct {
		name string
		key  term.KeyEvent
		want bool
	}{
		{name: "yes", key: term.KeyEvent{Key: term.KeyRune, Rune: 'y'}, want: true},
		{name: "uppercase no", key: term.KeyEvent{Key: term.KeyRune, Rune: 'N'}, want: false},
		{name: "escape cancels", key: term.KeyEvent{Key: term.KeyEsc}, want: false},
		{name: "backspace cancels", key: term.KeyEvent{Key: term.KeyBackspace}, want: false},
		{name: "q cancels", key: term.KeyEvent{Key: term.KeyRune, Rune: 'q'}, want: false},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			state := loopState{}
			called := false
			state.beginConfirm("Continue?", func(value bool) {
				called = true
				if value != test.want {
					t.Fatalf("response = %t, want %t", value, test.want)
				}
			})
			if quit := state.handleKey(test.key); quit {
				t.Fatal("confirm key unexpectedly quit the loop")
			}
			if !called || state.confirm != nil {
				t.Fatalf("confirm resolution called=%t prompt=%#v", called, state.confirm)
			}
		})
	}
}

func TestNotePlanningParksInputAndDiscoversSnapshotsOnExistingTick(t *testing.T) {
	terminal := &fakeTerminal{size: term.Size{Width: 100, Height: 24}}
	ticker := &fakeTicker{channel: make(chan time.Time, 1)}
	notes := &fakeNoteCollector{snapshots: []note.Snapshot{
		{Notes: []note.CatalogNote{{RepositoryID: "repo", ID: "selected", Text: "selected body"}, {RepositoryID: "repo", ID: "remaining", Text: "remaining body"}}},
		{Notes: []note.CatalogNote{{RepositoryID: "repo", ID: "remaining", Text: "remaining body"}}},
	}}
	plans := &fakeCollector{snapshots: []monitor.Snapshot{{}, {Rows: []monitor.Row{{RepositoryID: "repo", PlanID: "new-plan", PlanTitle: "Discovered plan", Status: plan.StatusPlanned}}}}}
	output := &recordingWriter{writes: make(chan string, 64)}
	reader, writer := io.Pipe()
	defer func() { _ = reader.Close(); _ = writer.Close() }()
	// Failure backstop only; frames and launcher signals order the test.
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	launched := make(chan struct{})
	done := make(chan error, 1)
	go func() {
		done <- (App{Input: reader, Output: output, Terminal: terminal, Ticker: ticker, Collector: plans, Notes: notes, NotePlanningLauncher: notePlanningFunc(func(context.Context, note.CatalogNote) error {
			close(launched)
			input := make([]byte, 5)
			if _, err := io.ReadFull(reader, input); err != nil {
				return err
			}
			if string(input) != "child" {
				return fmt.Errorf("child input stolen: %q", input)
			}
			terminal.setSize(term.Size{Width: 45, Height: 14})
			return nil
		})}).Run(ctx)
	}()
	_ = waitForFrame(t, output.writes)
	for _, key := range []string{"\x1b[Z", "\r"} {
		if _, err := io.WriteString(writer, key); err != nil {
			t.Fatal(err)
		}
		_ = waitForFrame(t, output.writes)
	}
	if _, err := io.WriteString(writer, "p"); err != nil {
		t.Fatal(err)
	}
	select {
	case <-launched:
	case <-ctx.Done():
		t.Fatal("child not launched")
	}
	if _, err := io.WriteString(writer, "child"); err != nil {
		t.Fatal(err)
	}
	returned := waitForFrame(t, output.writes)
	if !strings.Contains(returned, "NOTE DETAIL") || strings.Contains(returned, "failed") || strings.Count(returned, "\n")+1 > 14 || notes.callCount() != 1 {
		t.Fatalf("return frame=%q collects=%d", returned, notes.callCount())
	}
	ticker.channel <- time.Now()
	refreshed := waitForFrame(t, output.writes)
	if strings.Contains(refreshed, "NOTE DETAIL") || !strings.Contains(refreshed, "remaining body") || notes.callCount() != 2 {
		t.Fatalf("stale detail not safely closed: %q", refreshed)
	}
	if _, err := io.WriteString(writer, "\r"); err != nil {
		t.Fatal(err)
	}
	if frame := waitForFrame(t, output.writes); !strings.Contains(frame, "Note: remaining") {
		t.Fatalf("unsafe selection: %q", frame)
	}
	for _, key := range []string{"\x7f", "\t"} {
		if _, err := io.WriteString(writer, key); err != nil {
			t.Fatal(err)
		}
		frame := waitForFrame(t, output.writes)
		if key == "\t" && !strings.Contains(frame, "new-plan") {
			t.Fatalf("plan not discovered: %q", frame)
		}
	}
	if _, err := io.WriteString(writer, "q"); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-ctx.Done():
		t.Fatal("dashboard did not quit")
	}
}

type dispatchFrameWriter struct {
	frames int
	failAt int
	err    error
}

func (w *dispatchFrameWriter) Write(p []byte) (int, error) {
	if strings.HasPrefix(string(p), "\x1b[1;1H") {
		w.frames++
		if w.frames == w.failAt {
			return 0, w.err
		}
	}
	return len(p), nil
}

func TestRunDispatchRedrawFailure(t *testing.T) {
	for _, keys := range []string{"j", "s", "\x1b[Zn"} {
		t.Run(fmt.Sprintf("%q", keys), func(t *testing.T) {
			terminal := &fakeTerminal{size: term.Size{Width: 100, Height: 24}}
			failure := errors.New("redraw failed")
			output := &dispatchFrameWriter{failAt: len([]rune(keys)) + 1, err: failure}
			// Backtab is one decoded input, followed by foreground note creation.
			if strings.HasPrefix(keys, "\x1b[Z") {
				output.failAt = 3
			}
			err := (App{Input: strings.NewReader(keys + "q"), Output: output, Terminal: terminal,
				Ticker: &fakeTicker{channel: make(chan time.Time)}, Collector: &fakeCollector{snapshots: []monitor.Snapshot{{}}},
			}).Run(context.Background())
			if !errors.Is(err, failure) {
				t.Fatalf("error=%v", err)
			}
			if output.frames != output.failAt || terminal.restoreCalls != 1 {
				t.Fatalf("frames=%d restores=%d", output.frames, terminal.restoreCalls)
			}
		})
	}
}

func TestRunDispatchPageChangeRefreshesTrends(t *testing.T) {
	var output bytes.Buffer
	err := (App{Input: strings.NewReader("\tq"), Output: &output,
		Terminal: &fakeTerminal{size: term.Size{Width: 100, Height: 24}},
		Ticker:   &fakeTicker{channel: make(chan time.Time)}, Collector: &fakeCollector{snapshots: []monitor.Snapshot{{}}},
	}).Run(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(output.String(), "trends collector unavailable") {
		t.Fatal("page change did not refresh trends")
	}
}

func TestApplyLoopUpdateRedrawAndFailure(t *testing.T) {
	failure := errors.New("update frame failed")
	output := &dispatchFrameWriter{failAt: 2, err: failure}
	a := App{Output: output}
	s := loopState{size: term.Size{Width: 40, Height: 12}}
	for _, redraw := range []bool{false, true, false, true} {
		before := output.frames
		err := a.applyLoopUpdate(&s, func(s *loopState) bool { s.selected++; return redraw })
		want := before
		if redraw {
			want++
		}
		if output.frames != want {
			t.Fatalf("frames=%d want %d", output.frames, want)
		}
		if want == 2 {
			if !errors.Is(err, failure) {
				t.Fatalf("error=%v", err)
			}
		} else if err != nil {
			t.Fatal(err)
		}
	}
	if s.selected != 4 {
		t.Fatal("update was not applied exactly once")
	}
}

func TestRunQueuedTrendsTraffic(t *testing.T) {
	for _, shutdown := range []string{"quit", "cancel", "frame failure"} {
		t.Run(shutdown, func(t *testing.T) {
			c := &blockingTrendsCollector{started: make(chan struct{}, 1), release: make(chan struct{}), canceled: make(chan struct{})}
			input, keys := io.Pipe()
			defer func() { _ = input.Close(); _ = keys.Close() }()
			terminal := &fakeTerminal{size: term.Size{Width: 40, Height: 12}, resizes: make(chan struct{})}
			ticker := &fakeTicker{channel: make(chan time.Time)}
			output := &recordingWriter{writes: make(chan string, 64)}
			failure := errors.New("queued frame failed")
			writer := &updateFrameWriter{output: output, failure: failure}
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			done := make(chan error, 1)
			go func() {
				done <- (App{Input: input, Output: writer, Terminal: terminal, Ticker: ticker,
					Collector: &fakeCollector{snapshots: []monitor.Snapshot{{}}}, Trends: c}).Run(ctx)
			}()
			waitForFrame(t, output.writes)
			if _, err := keys.Write([]byte("\t")); err != nil {
				t.Fatal(err)
			}
			waitForFrame(t, output.writes)
			awaitTrends(t, c.started)
			// Frame acknowledgments synchronize acceptance before each new worker.
			for range 3 {
				c.release <- struct{}{}
				waitForFrame(t, output.writes)
				terminal.setSize(term.Size{Width: 42, Height: 14})
				terminal.resizes <- struct{}{}
				waitForFrame(t, output.writes)
				if _, err := keys.Write([]byte("c")); err != nil {
					t.Fatal(err)
				}
				waitForFrame(t, output.writes)
				ticker.channel <- time.Now()
				waitForFrame(t, output.writes)
				awaitTrends(t, c.started)
			}
			switch shutdown {
			case "quit":
				if _, err := keys.Write([]byte("q")); err != nil {
					t.Fatal(err)
				}
			case "cancel":
				cancel()
			case "frame failure":
				writer.fail.Store(true)
				c.release <- struct{}{}
			}
			select {
			case err := <-done:
				if shutdown == "frame failure" {
					if !errors.Is(err, failure) {
						t.Fatalf("error=%v", err)
					}
				} else if err != nil {
					t.Fatal(err)
				}
			case <-time.After(time.Second):
				t.Fatal("loop did not exit")
			}
			if shutdown != "frame failure" {
				awaitTrends(t, c.canceled)
			}
			if _, restored := terminal.state(); !restored || !ticker.wasStopped() {
				t.Fatal("terminal/ticker not restored")
			}
		})
	}
}

func TestInspectionFrameDecisions(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	output := &dispatchFrameWriter{}
	app := App{Output: output, Inspector: resultInspector{}}
	s := loopState{size: term.Size{Width: 40, Height: 12}, detail: &detailState{ctx: ctx, plan: &plan.PlanDetail{}}}
	app.startDetailInspection(&s)
	// Route the real feature closure through the central frame decision.
	var update loopUpdate
	select {
	case update = <-s.ensureUpdates():
	case <-time.After(time.Second):
		t.Fatal("missing inspection")
	}
	if err := app.applyLoopUpdate(&s, update); err != nil {
		t.Fatal(err)
	}
	if output.frames != 1 {
		t.Fatal("current inspection did not write one frame")
	}
	if err := app.applyLoopUpdate(&s, update); err != nil {
		t.Fatal(err)
	}
	s.detail = nil
	if err := app.applyLoopUpdate(&s, update); err != nil {
		t.Fatal(err)
	}
	if output.frames != 1 {
		t.Fatal("settled/obsolete inspection wrote a frame")
	}
}

func TestRunInspectionTraffic(t *testing.T) {
	for _, fail := range []bool{false, true} {
		t.Run(fmt.Sprint(fail), func(t *testing.T) {
			release := make(chan struct{})
			inspector := &recordingInspector{block: true, release: release, started: make(chan struct{}, 1), canceled: make(chan struct{}, 1)}
			input, keys := io.Pipe()
			defer func() { _ = input.Close(); _ = keys.Close() }()
			terminal := &fakeTerminal{size: term.Size{Width: 80, Height: 20}, resizes: make(chan struct{})}
			ticker := &fakeTicker{channel: make(chan time.Time)}
			output := &recordingWriter{writes: make(chan string, 64)}
			failure := errors.New("inspection frame failed")
			writer := &updateFrameWriter{output: output, failure: failure}
			done := make(chan error, 1)
			go func() {
				done <- (App{Input: input, Output: writer, Terminal: terminal, Ticker: ticker,
					Collector: &fakeCollector{snapshots: []monitor.Snapshot{{Rows: []monitor.Row{{PlanID: "a", PlanDir: "/plans/a"}}}}},
					Details:   &fakeDetailRepository{detail: &plan.PlanDetail{}}, Inspector: inspector}).Run(context.Background())
			}()
			waitForFrame(t, output.writes)
			if _, err := keys.Write([]byte("\r")); err != nil {
				t.Fatal(err)
			}
			waitForFrame(t, output.writes)
			awaitTrends(t, inspector.started)
			release <- struct{}{}
			waitForFrame(t, output.writes) // queued inspection result
			if _, err := keys.Write([]byte("\x7f")); err != nil {
				t.Fatal(err)
			}
			waitForFrame(t, output.writes)
			if _, err := keys.Write([]byte("\r")); err != nil {
				t.Fatal(err)
			}
			waitForFrame(t, output.writes)
			awaitTrends(t, inspector.started)
			terminal.resizes <- struct{}{}
			waitForFrame(t, output.writes)
			if fail {
				writer.fail.Store(true)
				terminal.resizes <- struct{}{}
			} else {
				if _, err := keys.Write([]byte("q")); err != nil {
					t.Fatal(err)
				}
			}
			select {
			case err := <-done:
				if fail && !errors.Is(err, failure) || !fail && err != nil {
					t.Fatalf("exit: %v", err)
				}
			case <-time.After(time.Second):
				t.Fatal("loop did not exit")
			}
			awaitTrends(t, inspector.canceled)
			if _, restored := terminal.state(); !restored || !ticker.wasStopped() {
				t.Fatal("terminal/ticker not restored")
			}
		})
	}
}

type updateFrameWriter struct {
	output  *recordingWriter
	failure error
	fail    atomic.Bool
}

func (w *updateFrameWriter) Write(p []byte) (int, error) {
	if w.fail.Load() && strings.HasPrefix(string(p), "\x1b[1;1H") {
		return 0, w.failure
	}
	return w.output.Write(p)
}

func waitForFrame(t *testing.T, writes <-chan string) string {
	t.Helper()
	timer := time.NewTimer(30 * time.Second) // Failure backstop, not a frame-rate assertion.
	defer timer.Stop()
	for {
		select {
		case value := <-writes:
			if strings.HasPrefix(value, "\x1b[1;1H") {
				return value
			}
		case <-timer.C:
			t.Fatal("timed out waiting for frame write")
		}
	}
}
