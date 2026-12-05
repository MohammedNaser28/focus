package todoist

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestListAndCloseTasks(t *testing.T) {
	var gotAuth string
	var closedID string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth = r.Header.Get("Authorization")
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/tasks/filter":
			if r.URL.Query().Get("query") != "today | overdue" {
				t.Fatalf("query = %q", r.URL.Query().Get("query"))
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"results":[{"id":"123","content":"Write code","project_id":"p1","priority":4,"due":{"date":"2026-12-05","string":"Today"}}],"next_cursor":null}`))
		case r.Method == http.MethodGet && r.URL.Path == "/projects":
			_, _ = w.Write([]byte(`{"results":[{"id":"p1","name":"focus"}],"next_cursor":null}`))
		case r.Method == http.MethodGet && r.URL.Path == "/sections":
			_, _ = w.Write([]byte(`{"results":[],"next_cursor":null}`))
		case r.Method == http.MethodPost && r.URL.Path == "/tasks/123/close":
			closedID = "123"
			w.WriteHeader(http.StatusNoContent)
		default:
			t.Fatalf("unexpected request: %s %s", r.Method, r.URL.Path)
		}
	}))
	defer srv.Close()

	c := New("tok_test")
	c.BaseURL = srv.URL
	c.HTTPClient = srv.Client()

	tasks, err := c.ListActiveTasks(context.Background(), "today | overdue", "")
	if err != nil {
		t.Fatalf("ListActiveTasks: %v", err)
	}
	if gotAuth != "Bearer tok_test" {
		t.Fatalf("auth header = %q", gotAuth)
	}
	if len(tasks) != 1 || tasks[0].ID != "123" || tasks[0].ProjectName != "focus" {
		t.Fatalf("tasks = %+v", tasks)
	}

	if err := c.CloseTask(context.Background(), "123"); err != nil {
		t.Fatalf("CloseTask: %v", err)
	}
	if closedID != "123" {
		t.Fatalf("closedID = %q", closedID)
	}
}

func TestBuildNavTargets_Flat(t *testing.T) {
	tasks := []Task{
		{ID: "t1", Content: "A", ProjectID: "p1", ProjectName: "P", ProjectOrder: 1, ChildOrder: 1},
		{ID: "t2", Content: "B", ProjectID: "p1", ProjectName: "P", ProjectOrder: 1, ChildOrder: 2},
	}
	targets := BuildNavTargets(tasks)
	if len(targets) != 2 {
		t.Fatalf("len=%d", len(targets))
	}
	if targets[0].Target.ID != "t1" || targets[1].Target.ID != "t2" {
		t.Fatalf("targets=%+v", targets)
	}
}

func TestBuildNavTargets_DeepTreeFirstLeaf(t *testing.T) {
	// Variant C: parent chain -> target is first incomplete leaf, not container.
	tasks := []Task{
		{ID: "p", Content: "Complete Backend", ProjectID: "p1", ProjectName: "Work", ProjectOrder: 1, ChildOrder: 1},
		{ID: "ph1", Content: "Phase 1", ProjectID: "p1", ProjectName: "Work", ParentID: "p", ChildOrder: 1},
		{ID: "v1", Content: "1. Roadmap", ProjectID: "p1", ProjectName: "Work", ParentID: "ph1", ChildOrder: 1},
		{ID: "v2", Content: "2. Next", ProjectID: "p1", ProjectName: "Work", ParentID: "ph1", ChildOrder: 2},
		{ID: "cp", Content: "Checkpoint", ProjectID: "p1", ProjectName: "Work", ParentID: "ph1", ChildOrder: 3},
	}
	targets := BuildNavTargets(tasks)
	if len(targets) != 1 {
		t.Fatalf("len=%d", len(targets))
	}
	if targets[0].Target.ID != "v1" {
		t.Fatalf("target=%s want v1", targets[0].Target.ID)
	}
	if targets[0].TopLevelID != "p" {
		t.Fatalf("top=%s", targets[0].TopLevelID)
	}
}

func TestBuildNavTargets_Orphan(t *testing.T) {
	// Variant F: parent missing from fetched set => treat as top-level.
	tasks := []Task{
		{ID: "c1", Content: "orphan subtask", ProjectID: "p1", ProjectName: "P", ParentID: "missing", ChildOrder: 1},
	}
	targets := BuildNavTargets(tasks)
	if len(targets) != 1 || targets[0].Target.ID != "c1" || targets[0].TopLevelID != "c1" {
		t.Fatalf("targets=%+v", targets)
	}
}

func TestBuildNavTargets_NoSectionSortsFirst(t *testing.T) {
	tasks := []Task{
		{ID: "a", Content: "in section", ProjectID: "p1", ProjectName: "P", ProjectOrder: 1, SectionID: "s1", SectionName: "S", SectionOrder: 1, ChildOrder: 1},
		{ID: "b", Content: "no section", ProjectID: "p1", ProjectName: "P", ProjectOrder: 1, ChildOrder: 1},
	}
	targets := BuildNavTargets(tasks)
	if len(targets) != 2 || targets[0].Target.ID != "b" || targets[1].Target.ID != "a" {
		t.Fatalf("order=%v %v", targets[0].Target.ID, targets[1].Target.ID)
	}
}

func TestListActiveTasks_Pagination(t *testing.T) {
	page := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/tasks":
			page++
			cur := r.URL.Query().Get("cursor")
			if cur == "" {
				_, _ = w.Write([]byte(`{"results":[{"id":"t1","content":"A","project_id":"p1"}],"next_cursor":"c2"}`))
				return
			}
			if cur == "c2" {
				_, _ = w.Write([]byte(`{"results":[{"id":"t2","content":"B","project_id":"p1"}],"next_cursor":"c3"}`))
				return
			}
			_, _ = w.Write([]byte(`{"results":[{"id":"t3","content":"C","project_id":"p1"}],"next_cursor":null}`))
		case "/projects":
			_, _ = w.Write([]byte(`{"results":[{"id":"p1","name":"P"}],"next_cursor":null}`))
		case "/sections":
			_, _ = w.Write([]byte(`{"results":[],"next_cursor":null}`))
		default:
			t.Fatalf("unexpected %s", r.URL.Path)
		}
	}))
	defer srv.Close()

	c := New("tok")
	c.BaseURL = srv.URL
	c.HTTPClient = srv.Client()
	tasks, err := c.ListActiveTasks(context.Background(), "", "")
	if err != nil {
		t.Fatalf("err: %v", err)
	}
	if len(tasks) != 3 {
		t.Fatalf("len=%d", len(tasks))
	}
}

func TestBuildNavTargets_FlatSectionOneGroup(t *testing.T) {
	tasks := []Task{}
	for i := 1; i <= 27; i++ {
		tasks = append(tasks, Task{ID: fmt.Sprintf("r%d", i), Content: fmt.Sprintf("%02d - Lesson", i), ProjectID: "edu", ProjectName: "Education", SectionID: "rust", SectionName: "Rust", ProjectOrder: 1, SectionOrder: 2, ChildOrder: i})
	}
	targets := BuildNavTargets(tasks)
	if len(targets) != 1 {
		t.Fatalf("len=%d want 1", len(targets))
	}
	if targets[0].Target.ID != "r1" {
		t.Fatalf("target=%s want r1", targets[0].Target.ID)
	}
	if targets[0].ProgressHint != "1 of 27 open" {
		t.Fatalf("hint=%q", targets[0].ProgressHint)
	}
}

func TestBuildNavTargets_FlatSectionNextGoesToNextSection(t *testing.T) {
	tasks := []Task{
		{ID: "r1", Content: "02 - Guessing", ProjectID: "edu", ProjectName: "Education", SectionID: "rust", SectionName: "Rust", ProjectOrder: 1, SectionOrder: 2, ChildOrder: 1},
		{ID: "r2", Content: "03 - Common", ProjectID: "edu", ProjectName: "Education", SectionID: "rust", SectionName: "Rust", ProjectOrder: 1, SectionOrder: 2, ChildOrder: 2},
		{ID: "o1", Content: "Read OSTEP", ProjectID: "edu", ProjectName: "Education", SectionID: "os", SectionName: "OS", ProjectOrder: 1, SectionOrder: 1, ChildOrder: 1},
		{ID: "o1s1", Content: "ch1", ProjectID: "edu", ProjectName: "Education", SectionID: "os", SectionName: "OS", ParentID: "o1", ChildOrder: 1},
	}
	targets := BuildNavTargets(tasks)
	if len(targets) != 2 {
		t.Fatalf("len=%d", len(targets))
	}
	// OS section order 1 comes before Rust section order 2
	if targets[0].Target.ID != "o1s1" {
		t.Fatalf("first=%s", targets[0].Target.ID)
	}
	if targets[1].Target.ID != "r1" {
		t.Fatalf("second=%s", targets[1].Target.ID)
	}
}

func TestBuildNavTargets_FlatSectionCompleteMovesWithinSection(t *testing.T) {
	tasks := []Task{
		{ID: "r1", Content: "02", ProjectID: "edu", ProjectName: "Education", SectionID: "rust", SectionName: "Rust", ProjectOrder: 1, SectionOrder: 2, ChildOrder: 1},
		{ID: "r2", Content: "03", ProjectID: "edu", ProjectName: "Education", SectionID: "rust", SectionName: "Rust", ProjectOrder: 1, SectionOrder: 2, ChildOrder: 2},
		{ID: "f1", Content: "OS", ProjectID: "edu", ProjectName: "Education", SectionID: "fcis", SectionName: "FCIS", ProjectOrder: 1, SectionOrder: 3, ChildOrder: 1},
	}
	targets := BuildNavTargets(tasks)
	if targets[0].Target.ID != "r1" {
		t.Fatalf("first=%s", targets[0].Target.ID)
	}
	// simulate completing r1 (removed from fetched active list)
	tasks2 := []Task{tasks[1], tasks[2]}
	targets2 := BuildNavTargets(tasks2)
	if len(targets2) != 2 {
		t.Fatalf("len=%d", len(targets2))
	}
	if targets2[0].Target.ID != "r2" {
		t.Fatalf("after complete got %s want r2", targets2[0].Target.ID)
	}
	if targets2[0].GroupID != targets[0].GroupID {
		t.Fatalf("group changed: %s vs %s", targets2[0].GroupID, targets[0].GroupID)
	}
}

func TestBuildNavTargets_MixedSection(t *testing.T) {
	tasks := []Task{
		{ID: "a", Content: "plain", ProjectID: "p1", ProjectName: "P", SectionID: "s1", SectionName: "S", ProjectOrder: 1, SectionOrder: 1, ChildOrder: 1},
		{ID: "b", Content: "tree", ProjectID: "p1", ProjectName: "P", SectionID: "s1", SectionName: "S", ProjectOrder: 1, SectionOrder: 1, ChildOrder: 2},
		{ID: "b1", Content: "leaf", ProjectID: "p1", ProjectName: "P", SectionID: "s1", SectionName: "S", ParentID: "b", ChildOrder: 1},
	}
	targets := BuildNavTargets(tasks)
	if len(targets) != 2 {
		t.Fatalf("len=%d want 2 (mixed => per top-level)", len(targets))
	}
	if targets[0].Target.ID != "a" || targets[1].Target.ID != "b1" {
		t.Fatalf("got %s %s", targets[0].Target.ID, targets[1].Target.ID)
	}
}

func TestBuildNavTargets_NoSectionOneGroupEach(t *testing.T) {
	tasks := []Task{
		{ID: "p1", Content: "Personal 1", ProjectID: "personal", ProjectName: "Personal", ProjectOrder: 1, ChildOrder: 1},
		{ID: "p2", Content: "Personal 2", ProjectID: "personal", ProjectName: "Personal", ProjectOrder: 1, ChildOrder: 2},
	}
	targets := BuildNavTargets(tasks)
	if len(targets) != 2 {
		t.Fatalf("len=%d want 2", len(targets))
	}
	if targets[0].Target.ID != "p1" || targets[1].Target.ID != "p2" {
		t.Fatalf("targets=%+v", targets)
	}
}

func TestBuildNavTargets_FullyCompletedFlatSectionDisappears(t *testing.T) {
	tasks := []Task{
		{ID: "r1", Content: "02", ProjectID: "edu", ProjectName: "Education", SectionID: "rust", SectionName: "Rust", ProjectOrder: 1, SectionOrder: 1, ChildOrder: 1},
		{ID: "x1", Content: "other", ProjectID: "edu", ProjectName: "Education", SectionID: "os", SectionName: "OS", ProjectOrder: 1, SectionOrder: 2, ChildOrder: 1},
	}
	targets := BuildNavTargets(tasks)
	if len(targets) != 2 {
		t.Fatalf("len=%d", len(targets))
	}
	// r1 completed -> removed
	tasks2 := []Task{tasks[1]}
	targets2 := BuildNavTargets(tasks2)
	if len(targets2) != 1 || targets2[0].Target.ID != "x1" {
		t.Fatalf("targets=%+v", targets2)
	}
}
